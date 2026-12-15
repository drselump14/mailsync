package hooks

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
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
	r := New(config.Notmuch{Enabled: true, Cmd: cmd, TagBatch: batch, After: []string{"echo nm-after:$MAILSYNC_NEW >> " + logf}}, config.Postsync{Notifier: "none", Commands: []string{"echo after:$MAILSYNC_ACCOUNTS:$MAILSYNC_NEW >> " + logf}}, "", slog.New(slog.DiscardHandler))
	if err := r.Run(context.Background(), []Change{{Account: "b", New: 2}, {Account: "a", New: 1}, {Account: "b"}}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"new --quiet|a,b|3",
		"tag --batch --input=" + batch + "|a,b|3",
		"nm-after:3",
		"after:a,b:3",
	}
	if got := calls(t, logf); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

var off = config.Postsync{Notifier: "none"}

func TestDebounceCoalesces(t *testing.T) {
	cmd, logf := fake(t, "/mail")
	r := New(config.Notmuch{Enabled: true, Cmd: cmd, Debounce: config.Duration{Duration: 200 * time.Millisecond}}, off, "", slog.New(slog.DiscardHandler))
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
	off := New(config.Notmuch{Cmd: cmd}, config.Postsync{Notifier: "none"}, "", slog.New(slog.DiscardHandler))
	off.Notify(Change{Account: "a", New: 1})
	if err := off.Run(context.Background(), []Change{{Account: "a", New: 1}}); err != nil || calls(t, logf) != nil {
		t.Fatalf("disabled runner ran: %v %v", err, calls(t, logf))
	}
	r := New(config.Notmuch{Enabled: true, Cmd: cmd, TagBatch: "/nope/tags"}, config.Postsync{Notifier: "/nope/notifier"}, "", slog.New(slog.DiscardHandler))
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
		Sound: "default", NotifyClick: "open -a kitty"}, "", slog.New(slog.DiscardHandler))
	err := r.Run(context.Background(), []Change{
		{Account: "work", New: 1, Unseen: 1, Msgs: []syncer.NewMsg{{Folder: "INBOX", From: "Alice", Subject: "-dash subject", Preview: "Hi Bob, the report…"}}},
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
		"-title|Alice · work|-message|Hi Bob, the report…|-subtitle|\\-dash subject|-group|mailsync-work|-sound|default|-execute|open -a kitty|",
	}
	joined := strings.Join(got, "\n") // -message keeps its real newlines
	if joined != strings.Join(want, "\n") {
		t.Fatalf("notifier calls:\n%s\nwant:\n%s", joined, strings.Join(want, "\n"))
	}
}

func TestNotifyDisabled(t *testing.T) {
	tn, logf := fakeNotifier(t)
	no := false
	r := New(config.Notmuch{}, config.Postsync{Notify: &no, Notifier: tn}, "", slog.New(slog.DiscardHandler))
	if r.Enabled() {
		t.Fatal("nothing configured: runner should be disabled")
	}
	r.Run(context.Background(), []Change{{Account: "a", New: 1, Unseen: 1, Msgs: []syncer.NewMsg{{From: "x", Subject: "y"}}}})
	if calls(t, logf) != nil {
		t.Fatal("notified while disabled")
	}
}

func TestNotifyDedupeAndAge(t *testing.T) {
	tn, logf := fakeNotifier(t)
	yes := true
	state := t.TempDir()
	r := New(config.Notmuch{}, config.Postsync{Notify: &yes, Notifier: tn, Sound: "none",
		NotifyMaxAge: &config.Duration{Duration: 24 * time.Hour}}, state, slog.New(slog.DiscardHandler))
	ctx := context.Background()
	fresh := time.Now().Add(-time.Hour)
	msg := func(id, subj string, at time.Time) syncer.NewMsg {
		return syncer.NewMsg{Folder: "INBOX", From: "A", Subject: subj, MessageID: id, Date: at}
	}
	run := func(cs ...Change) {
		if err := r.Run(ctx, cs); err != nil {
			t.Fatal(err)
		}
	}
	one := func(acct string, ms ...syncer.NewMsg) Change {
		return Change{Account: acct, New: len(ms), Unseen: len(ms), Msgs: ms}
	}

	run(one("work", msg("<1@x>", "first", fresh)))
	// Archived and restored: same Message-ID downloaded again under a new UID.
	run(one("work", msg("<1@x>", "first", fresh)))
	// Same mail reaching a second account.
	run(one("home", msg("<1@x>", "first", fresh)))
	// Old mail moved back into INBOX: never notified, but too old.
	run(one("work", msg("<old@x>", "ancient", time.Now().Add(-72*time.Hour))))
	// Mixed batch: one dup + one new -> notification for 1.
	run(one("work", msg("<1@x>", "first", fresh), msg("<2@x>", "second", fresh)))
	got := calls(t, logf)
	if len(got) != 2 || !strings.Contains(got[0], "|first|") || !strings.Contains(got[1], "|second|") {
		t.Fatalf("notifications:\n%s", strings.Join(got, "\n"))
	}
	// Persisted across restarts (new runner, same state dir).
	r2 := New(config.Notmuch{}, config.Postsync{Notify: &yes, Notifier: tn, Sound: "none"}, state, slog.New(slog.DiscardHandler))
	if err := r2.Run(ctx, []Change{one("work", msg("<2@x>", "second", fresh))}); err != nil {
		t.Fatal(err)
	}
	if n := len(calls(t, logf)); n != 2 {
		t.Fatalf("re-notified after restart: %d calls", n)
	}
	// notify_max_age = 0 disables the age filter.
	r3 := New(config.Notmuch{}, config.Postsync{Notify: &yes, Notifier: tn, Sound: "none",
		NotifyMaxAge: &config.Duration{}}, "", slog.New(slog.DiscardHandler))
	r3.Run(ctx, []Change{one("work", msg("<old2@x>", "old-but-allowed", time.Now().Add(-72*time.Hour)))})
	if got := calls(t, logf); len(got) != 3 || !strings.Contains(got[2], "old-but-allowed") {
		t.Fatalf("max age 0: %v", got)
	}
}

func TestSeenPrune(t *testing.T) {
	p := filepath.Join(t.TempDir(), "notified.json")
	os.WriteFile(p, []byte(`{"<old@x>":`+strconv.FormatInt(time.Now().Add(-100*24*time.Hour).Unix(), 10)+`,"<new@x>":`+strconv.FormatInt(time.Now().Unix(), 10)+`}`), 0o600)
	s := loadSeen(p)
	if s.has("<old@x>") || !s.has("<new@x>") {
		t.Fatalf("prune: %v", s.m)
	}
}

// With the default notifier, mailsync's own app (notifier/build.sh) is used
// when it is there.
func TestOwnNotifier(t *testing.T) {
	tn, logf := fakeNotifier(t)
	state := t.TempDir()
	own := filepath.Join(state, OwnNotifier)
	os.MkdirAll(filepath.Dir(own), 0o755)
	os.WriteFile(own, []byte("#!/bin/sh\necho own: \"$@\" >> "+logf+"\n"), 0o755)
	r := New(config.Notmuch{}, config.Postsync{Notifier: "terminal-notifier", Sound: "none"}, state, slog.New(slog.DiscardHandler))
	r.ownApps = []string{filepath.Join(t.TempDir(), "missing"), own}
	if err := r.Note(context.Background(), Note{Title: "t", Message: "m"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(logf); !strings.HasPrefix(string(b), "own:") {
		t.Fatalf("own notifier not used: %q", b)
	}
	if r := New(config.Notmuch{}, config.Postsync{Notifier: tn}, state, slog.New(slog.DiscardHandler)); r.notifier() != tn {
		t.Fatal("a notifier set in the config is not used")
	}
}

// One-time codes go to the codes app, and to the normal one when that fails
// or is not there.
func TestStickyNotifier(t *testing.T) {
	_, logf := fakeNotifier(t)
	dir := t.TempDir()
	app := func(name, tail string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("#!/bin/sh\necho "+name+" >> "+logf+"\n"+tail+"\n"), 0o755)
		return p
	}
	own, codes, denied := app("own", ""), app("codes", ""), app("denied", "exit 1")
	waiting := app("waiting", "exec sleep 30")
	for _, tc := range []struct {
		name, codes string
		sticky      bool
		want        string
	}{
		{"sticky", codes, true, "codes"},
		{"normal mail", codes, false, "own"},
		{"denied", denied, true, "denied own"},
		{"waiting for permission", waiting, true, "waiting own"},
		{"missing", filepath.Join(dir, "none"), true, "own"},
	} {
		os.Remove(logf)
		r := New(config.Notmuch{}, config.Postsync{Notifier: "terminal-notifier", Sound: "none"}, dir, slog.New(slog.DiscardHandler))
		r.ownApps, r.codeApps = []string{own}, []string{tc.codes}
		r.stickyWait = time.Second
		if err := r.Note(context.Background(), Note{Title: "t", Message: "m", Sticky: tc.sticky}); err != nil {
			t.Fatal(tc.name, err)
		}
		b, _ := os.ReadFile(logf)
		if got := strings.Join(strings.Fields(string(b)), " "); got != tc.want {
			t.Errorf("%s: used %q, want %q", tc.name, got, tc.want)
		}
	}
}
