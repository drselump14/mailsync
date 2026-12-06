package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/newsletter"
)

func writeRaw(t *testing.T, dir, sub, name, raw string) {
	t.Helper()
	for _, d := range []string{"new", "cur", "tmp"} {
		os.MkdirAll(filepath.Join(dir, d), 0o700)
	}
	if err := os.WriteFile(filepath.Join(dir, sub, name), []byte(strings.ReplaceAll(raw, "\n", "\r\n")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMailUI(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <news@x>\nFrom: Shop <news@shop.jp>\nSubject: Sale\nDate: Wed, 02 Dec 2026 10:00:00 +0900\nList-Unsubscribe: <https://shop.jp/u>\n\nbig sale\n")
	writeRaw(t, in, "new", "2,U=2", "Message-ID: <boss@x>\nFrom: Tanaka <tanaka@corp.jp>\nSubject: 会議の件\nDate: Tue, 01 Dec 2026 10:00:00 +0900\n\nPlease review the plan.\n\x1b[31mred\n")

	m := newMailModel(cfg)
	var synced []string
	m.syncFn = func(a, f string) { synced = append(synced, a+"/"+f) }
	m.width, m.height = 140, 20
	m.reload()
	if len(m.items) != 2 || m.items[0].ID != "boss@x" || m.items[0].cat != newsletter.Important || m.items[1].cat != newsletter.Bulk {
		t.Fatalf("order/categories: %+v", m.items)
	}
	v := m.View()
	for _, want := range []string{"1 important", "Please review the plan.", "From:", "Tanaka <tanaka@corp.jp>"} {
		if !strings.Contains(v, want) {
			t.Fatalf("view lacks %q:\n%s", want, v)
		}
	}
	if strings.Contains(v, "\x1b[31mred") {
		t.Fatal("escape sequence from the message reached the terminal")
	}

	// A: unread bulk mail read, important untouched.
	_, cmd := m.key("A")
	cmd()
	if !strings.HasSuffix(m.all[1].Path, ":2,S") || m.all[0].Unread != true {
		t.Fatalf("after A (%s): %+v", m.flash, m.all)
	}
	if len(synced) != 1 || synced[0] != "w/INBOX" {
		t.Fatalf("synced %v", synced)
	}

	// m toggles read on the selected (important) message.
	m.key("m")
	if m.items[0].Unread || !strings.HasSuffix(m.items[0].Path, ":2,S") {
		t.Fatalf("after m: %+v", m.items[0])
	}
	if _, err := os.Stat(m.items[0].Path); err != nil {
		t.Fatal(err)
	}
	m.key("m")
	if !m.items[0].Unread {
		t.Fatal("m again should mark unread")
	}

	// u: unread only hides the read bulk mail.
	m.key("u")
	if len(m.items) != 1 {
		t.Fatalf("unread only: %d items", len(m.items))
	}
	m.key("u")

	// b on the important sender makes it bulk; b again: automatic.
	m.key("b")
	if m.all[1].ID != "boss@x" || m.all[1].cat != newsletter.Bulk {
		t.Fatalf("after b: %+v", m.all)
	}
	s, _ := newsletter.LoadSenders(sendersFile(cfg))
	if s["tanaka@corp.jp"] != newsletter.Bulk {
		t.Fatalf("senders %v", s)
	}
	m.cur = 1
	m.key("b")
	if m.all[0].ID != "boss@x" || m.all[0].cat != newsletter.Important {
		t.Fatalf("after b again: %+v", m.all)
	}

	// The selection follows its message across reloads.
	m.cur = 1
	m.reload()
	if m.selected().ID != "news@x" {
		t.Fatalf("selected %s", m.selected().ID)
	}
}
