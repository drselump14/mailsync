package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/rules"
	"github.com/drselump14/mailsync/internal/syncer"
)

func TestRulesPipeline(t *testing.T) {
	tn, logf := fakeNotifier(t)
	dir := t.TempDir()
	inbox := filepath.Join(dir, "INBOX")
	for _, s := range []string{"cur", "new", "tmp"} {
		os.MkdirAll(filepath.Join(inbox, s), 0o700)
	}
	newsFile := filepath.Join(inbox, "new", "1_1.x,U=7:2,")
	os.WriteFile(newsFile, []byte("Subject: deals\r\n\r\nbody\r\n"), 0o600)
	pluginOut := filepath.Join(dir, "plugin.json")

	yes, no := true, false
	cfg := &config.Config{OnNewMail: []config.Rule{
		{Name: "otp", Match: config.RuleMatch{OTP: &yes}, Run: "cat > " + pluginOut, Notify: &no},
		{Name: "news", Match: config.RuleMatch{From: "@news\\.example"}, Notify: &no, Actions: []string{"read"}},
		{Name: "boss", Match: config.RuleMatch{From: "boss@"}, Sound: "Sosumi"},
	}}
	cfg.General.Socket = filepath.Join(dir, "none.sock")
	var logBuf bytes.Buffer
	r := New(config.Notmuch{}, config.Postsync{Notify: &yes, Notifier: tn, Sound: "none"}, t.TempDir(),
		slog.New(slog.NewTextHandler(&logBuf, nil)))
	if err := r.SetRules(cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	code := syncer.NewMsg{Folder: "INBOX", From: "Bank", Subject: "Your code", MessageID: "<o@x>", Date: now, OTP: "482913"}
	news := syncer.NewMsg{Folder: "INBOX", From: "News", Addr: "hi@news.example", Subject: "deals", MessageID: "<n@x>", Date: now, Path: newsFile}
	boss := syncer.NewMsg{Folder: "INBOX", From: "Boss", Addr: "boss@corp.example", Subject: "call me", MessageID: "<b@x>", Date: now}
	run := func(ms ...syncer.NewMsg) {
		t.Helper()
		if err := r.Run(context.Background(), []Change{{Account: "work", New: len(ms), Unseen: len(ms), Msgs: ms}}); err != nil {
			t.Fatal(err)
		}
	}
	run(code, news, boss)

	var got rules.Msg
	b, _ := os.ReadFile(pluginOut)
	if err := json.Unmarshal(b, &got); err != nil || got.OTP != "482913" || got.Rule != "otp" || got.Account != "work" {
		t.Fatalf("plugin got %s (%v)", b, err)
	}
	if _, err := os.Stat(filepath.Join(inbox, "cur", "1_1.x,U=7:2,S")); err != nil {
		t.Fatalf("news not marked read: %v", err)
	}
	notes := calls(t, logf)
	if len(notes) != 1 || !strings.Contains(notes[0], "Boss · work") || !strings.Contains(notes[0], "-sound|Sosumi") {
		t.Fatalf("notifications: %v", notes)
	}
	if strings.Contains(logBuf.String(), "482913") {
		t.Fatal("code leaked into the log")
	}

	// Re-downloaded: rules don't run again, suppressed mail stays quiet.
	os.Remove(pluginOut)
	run(code, news)
	if _, err := os.Stat(pluginOut); err == nil {
		t.Fatal("plugin ran twice")
	}
	if n := len(calls(t, logf)); n != 1 {
		t.Fatalf("notified again: %d", n)
	}
}

func TestLocateMovedFile(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "new"), 0o700)
	os.MkdirAll(filepath.Join(dir, "cur"), 0o700)
	moved := filepath.Join(dir, "cur", "1_2.h,U=3:2,FS")
	os.WriteFile(moved, nil, 0o600)
	if got := locate(filepath.Join(dir, "new", "1_2.h,U=3:2,")); got != moved {
		t.Fatalf("locate = %q", got)
	}
}
