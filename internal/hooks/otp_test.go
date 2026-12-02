package hooks

import (
	"bytes"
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

func TestOTPActions(t *testing.T) {
	tn, logf := fakeNotifier(t)
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip")
	fake := filepath.Join(dir, "pbcopy")
	os.WriteFile(fake, []byte("#!/bin/sh\ncat > "+clip+"\n"), 0o755)
	old := clipboardCmd
	clipboardCmd = fake
	defer func() { clipboardCmd = old }()
	cmdOut := filepath.Join(dir, "cmd")

	var logBuf bytes.Buffer
	yes := true
	r := New(config.Notmuch{}, config.Postsync{Notify: &yes, Notifier: tn, Sound: "none",
		OTP: config.OTP{Enabled: true, Command: `echo "$MAILSYNC_OTP|$MAILSYNC_OTP_FROM|$MAILSYNC_ACCOUNT" >> ` + cmdOut}},
		t.TempDir(), slog.New(slog.NewTextHandler(&logBuf, nil)))
	now := time.Now()
	otpMsg := syncer.NewMsg{Folder: "INBOX", From: "Bank", Subject: "Your code", MessageID: "<o@x>", Date: now, OTP: "482913"}
	plain := syncer.NewMsg{Folder: "INBOX", From: "Alice", Subject: "lunch", MessageID: "<p@x>", Date: now}
	stale := syncer.NewMsg{Folder: "INBOX", From: "Old", Subject: "old code", MessageID: "<s@x>", Date: now.Add(-time.Hour), OTP: "111111"}
	change := Change{Account: "work", New: 3, Unseen: 3, Msgs: []syncer.NewMsg{otpMsg, plain, stale}}
	if err := r.Run(context.Background(), []Change{change}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(clip); string(b) != "482913" {
		t.Fatalf("clipboard = %q", b)
	}
	if b, _ := os.ReadFile(cmdOut); string(b) != "482913|Bank|work\n" {
		t.Fatalf("command got %q", b)
	}
	all := strings.Join(calls(t, logf), "\n")
	notes := strings.Split(all, "|\n-title|")
	if len(notes) != 2 || !strings.Contains(notes[0], "Code 482913 · work") {
		t.Fatalf("notifications:\n%s", all)
	}
	// The plain new-mail note no longer lists the OTP mail; stale code mail
	// is treated as plain mail.
	if !strings.HasPrefix(notes[1], "work: 2 new") || strings.Contains(notes[1], "Your code") || !strings.Contains(notes[1], "old code") {
		t.Fatalf("new-mail note: %s", notes[1])
	}
	if strings.Contains(logBuf.String(), "482913") {
		t.Fatal("code leaked into the log")
	}

	// Same message again (re-download): no second action.
	os.Remove(clip)
	if err := r.Run(context.Background(), []Change{{Account: "work", New: 1, Unseen: 1, Msgs: []syncer.NewMsg{otpMsg}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(clip); err == nil {
		t.Fatal("copied twice")
	}
	if again := strings.Join(calls(t, logf), "\n"); again != all {
		t.Fatalf("notified again:\n%s", again)
	}
}

func TestOTPDisabledByDefault(t *testing.T) {
	r := New(config.Notmuch{}, config.Postsync{Notifier: "none"}, "", slog.New(slog.DiscardHandler))
	if r.Enabled() {
		t.Fatal("OTP must be opt-in")
	}
}
