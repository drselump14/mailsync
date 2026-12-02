package hooks

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/syncer"
)

// fake writes a fake notmuch that logs "args|ACCOUNTS|NEW" lines.
func fake(t *testing.T, root string) (cmd, logf string) {
	dir := t.TempDir()
	logf = filepath.Join(dir, "calls.log")
	cmd = filepath.Join(dir, "notmuch")
	script := `#!/bin/sh
echo "$*|$MAILSYNC_ACCOUNTS|$MAILSYNC_NEW" >> ` + logf + `
if [ "$1" = config ]; then echo ` + root + `; fi
`
	if err := os.WriteFile(cmd, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return cmd, logf
}

func calls(t *testing.T, logf string) []string {
	b, _ := os.ReadFile(logf)
	s := strings.TrimSpace(string(b))
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func TestRunPipeline(t *testing.T) {
	cmd, logf := fake(t, "/mail")
	batch := filepath.Join(t.TempDir(), "tags")
	os.WriteFile(batch, []byte("+x -- tag:new\n"), 0o600)
	r := New(config.Notmuch{Enabled: true, Cmd: cmd, TagBatch: batch},
		config.Postsync{Notifier: "none", Commands: []string{"echo after:$MAILSYNC_ACCOUNTS:$MAILSYNC_NEW >> " + logf}}, slog.New(slog.DiscardHandler))
	if err := r.Run(context.Background(), []Change{{Account: "b", New: 2}, {Account: "a", New: 1}, {Account: "b"}}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"new --quiet|a,b|3",
		"tag --batch --input=" + batch + "|a,b|3",
		"after:a,b:3",
	}
	if got := calls(t, logf); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

var off = config.Postsync{Notifier: "none"}

func TestDebounceCoalesces(t *testing.T) {
	cmd, logf := fake(t, "/mail")
	r := New(config.Notmuch{Enabled: true, Cmd: cmd, Debounce: config.Duration{Duration: 200 * time.Millisecond}}, off, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Start(ctx)
	r.Notify(Change{Account: "a", New: 1})
	r.Notify(Change{Account: "b", New: 2})
	time.Sleep(50 * time.Millisecond)
	r.Notify(Change{Account: "a", New: 3})
	time.Sleep(600 * time.Millisecond)
	got := calls(t, logf)
	if len(got) != 1 || got[0] != "new --quiet|a,b|6" {
		t.Fatalf("calls = %v", got)
	}
	r.Notify(Change{Account: "c"})
	time.Sleep(600 * time.Millisecond)
	if got := calls(t, logf); len(got) != 2 || got[1] != "new --quiet|c|0" {
		t.Fatalf("second round = %v", got)
	}
}

func TestDisabledAndCheck(t *testing.T) {
	cmd, logf := fake(t, "/mail")
	off := New(config.Notmuch{Cmd: cmd}, config.Postsync{Notifier: "none"}, slog.New(slog.DiscardHandler))
	off.Notify(Change{Account: "a", New: 1})
	if err := off.Run(context.Background(), []Change{{Account: "a", New: 1}}); err != nil || calls(t, logf) != nil {
		t.Fatalf("disabled runner ran: %v %v", err, calls(t, logf))
	}
	r := New(config.Notmuch{Enabled: true, Cmd: cmd, TagBatch: "/nope/tags"}, config.Postsync{Notifier: "/nope/notifier"}, slog.New(slog.DiscardHandler))
	w := r.Check(context.Background(), map[string]string{"in": "/mail/acct", "out": "/elsewhere/acct"})
	joined := strings.Join(w, "\n")
	if len(w) != 3 || !strings.Contains(joined, "tag_batch") || !strings.Contains(joined, "account out") || !strings.Contains(joined, "notifier") {
		t.Fatalf("warnings = %v", w)
	}
}

// fakeNotifier records terminal-notifier-style args, one call per line.
func fakeNotifier(t *testing.T) (cmd, logf string) {
	dir := t.TempDir()
	logf = filepath.Join(dir, "notify.log")
	cmd = filepath.Join(dir, "tn")
	os.WriteFile(cmd, []byte("#!/bin/sh\nprintf '%s|' \"$@\" >> "+logf+"\necho >> "+logf+"\n"), 0o755)
	return cmd, logf
}

func TestNewMailNotification(t *testing.T) {
	tn, logf := fakeNotifier(t)
	yes := true
	r := New(config.Notmuch{}, config.Postsync{Notify: &yes, Notifier: tn, NotifyFolders: []string{"INBOX"},
		Sound: "default", NotifyClick: "open -a kitty"}, slog.New(slog.DiscardHandler))
	err := r.Run(context.Background(), []Change{
		{Account: "work", New: 1, Unseen: 1, Msgs: []syncer.NewMsg{{Folder: "INBOX", From: "Alice", Subject: "-dash subject"}}},
		{Account: "home", New: 5, Unseen: 5, Msgs: []syncer.NewMsg{
			{From: "A", Subject: "s1"}, {From: "B", Subject: "s2"}, {From: "", Subject: "s3"}, {From: "D", Subject: "s4"}}},
		{Account: "quiet", New: 3, Unseen: 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := calls(t, logf)
	want := []string{
		"-title|home: 5 new|-message|A — s1\nB — s2\n(none) — s3\n+2 more|-group|mailsync-home|-sound|default|-execute|open -a kitty|",
		"-title|work|-message|\\-dash subject|-subtitle|Alice|-group|mailsync-work|-sound|default|-execute|open -a kitty|",
	}
	joined := strings.Join(got, "\n") // -message keeps its real newlines
	if joined != strings.Join(want, "\n") {
		t.Fatalf("notifier calls:\n%s\nwant:\n%s", joined, strings.Join(want, "\n"))
	}
}

func TestNotifyDisabled(t *testing.T) {
	tn, logf := fakeNotifier(t)
	no := false
	r := New(config.Notmuch{}, config.Postsync{Notify: &no, Notifier: tn}, slog.New(slog.DiscardHandler))
	if r.Enabled() {
		t.Fatal("nothing configured: runner should be disabled")
	}
	r.Run(context.Background(), []Change{{Account: "a", New: 1, Unseen: 1, Msgs: []syncer.NewMsg{{From: "x", Subject: "y"}}}})
	if calls(t, logf) != nil {
		t.Fatal("notified while disabled")
	}
}
