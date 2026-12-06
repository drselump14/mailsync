package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/msginfo"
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
	t.Setenv("MAILSYNC_NO_IMAGES", "1")
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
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

func TestMailUIAttachments(t *testing.T) {
	t.Setenv("MAILSYNC_NO_IMAGES", "1")
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "cur", "1,U=1:2,S", "Message-ID: <q@x>\nFrom: Sales <sales@corp.jp>\nSubject: Quote\nMIME-Version: 1.0\nContent-Type: multipart/mixed; boundary=B\n\n"+
		"--B\nContent-Type: text/html; charset=utf-8\n\n<html><body><h1>Quote</h1><p>Please find the quote attached.</p></body></html>\n"+
		"--B\nContent-Type: application/pdf\nContent-Disposition: attachment; filename=\"../../quote.pdf\"\nContent-Transfer-Encoding: base64\n\nJVBERi0x\n--B--\n")
	m := newMailModel(cfg)
	m.syncFn = func(string, string) {}
	var opened []string
	m.openFn = func(p string) error { opened = append(opened, p); return nil }
	m.saveDir = t.TempDir()
	m.width, m.height = 120, 20
	m.reload()
	if v := m.View(); !strings.Contains(v, "Please find the quote attached.") || !strings.Contains(v, "quote.pdf") {
		t.Fatalf("preview:\n%s", v)
	}
	m.key("v")
	if !m.attMode || len(m.atts) != 1 {
		t.Fatalf("attachments: %v %+v", m.attMode, m.atts)
	}
	if v := m.View(); !strings.Contains(v, "1 attachment") || !strings.Contains(v, "application/pdf") {
		t.Fatalf("attachment list:\n%s", v)
	}
	m.attKey("enter")
	if len(opened) != 1 || filepath.Base(opened[0]) != "quote.pdf" {
		t.Fatalf("opened %v (%s)", opened, m.flash)
	}
	if b, _ := os.ReadFile(opened[0]); string(b) != "%PDF-1" {
		t.Fatalf("content %q", b)
	}
	m.attKey("s")
	m.attKey("s")
	for _, n := range []string{"quote.pdf", "quote-2.pdf"} {
		if _, err := os.Stat(filepath.Join(m.saveDir, n)); err != nil {
			t.Fatalf("save: %v (%s)", err, m.flash)
		}
	}
	m.attKey("q")
	if m.attMode {
		t.Fatal("q should leave the attachment list")
	}
	m.key("o")
	if len(opened) != 2 || !strings.HasSuffix(opened[1], ".html") {
		t.Fatalf("html open %v (%s)", opened, m.flash)
	}
}

func TestInlineCIDs(t *testing.T) {
	h := inlineCIDs(`<img src="cid:logo@x">`, []msginfo.Attachment{{CID: "logo@x", Type: "image/png", Data: []byte("PNG")}})
	if h != `<img src="data:image/png;base64,UE5H">` {
		t.Fatalf("got %s", h)
	}
}

func TestMailUIFolderPicker(t *testing.T) {
	t.Setenv("MAILSYNC_NO_IMAGES", "1")
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")}}
	m := newMailModel(cfg)
	m.width, m.height = 100, 30
	m.side = []sideEntry{{label: "Inbox"}, {label: "Sent", query: "folder:sent", total: 9},
		{label: "work", query: "account:work", header: true},
		{label: "Projects", indent: 1, query: "account:work folder:Projects", total: 5, unread: 2}}
	m.key("C")
	if !m.pick {
		t.Fatal("C should open the picker")
	}
	// Unread first: work/Projects, then the rest in sidebar order.
	if got := m.pickMatches(); len(got) != 4 || m.pickName(got[0]) != "work/Projects" {
		t.Fatalf("order %v", got)
	}
	if v := m.View(); !strings.Contains(v, "change folder") || !strings.Contains(v, "work/Projects [2]") {
		t.Fatalf("view:\n%s", v)
	}
	// Normal mode: letters move, not type; / starts filtering.
	m.pickKey(key("j"))
	if m.pickSel != 1 || len(m.pickInput) != 0 {
		t.Fatalf("j: sel %d input %q", m.pickSel, string(m.pickInput))
	}
	m.pickKey(key("/"))
	for _, r := range "sen" {
		m.pickKey(key(string(r)))
	}
	if got := m.pickMatches(); len(got) != 1 || m.side[got[0]].label != "Sent" {
		t.Fatalf("filter: %v", got)
	}
	m.pickKey(tea.KeyMsg{Type: tea.KeyEsc}) // back to the list, filter kept
	if m.pickTyping || string(m.pickInput) != "sen" {
		t.Fatal("esc while typing should keep the filter")
	}
	m.pickKey(key("l"))
	if m.pick || m.query != "folder:sent" || m.queryTitle != "Sent" {
		t.Fatalf("open: pick %v query %q title %q", m.pick, m.query, m.queryTitle)
	}
}

func TestMarkAllRead(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "archive")
	writeRaw(t, dir, "new", "1,U=1", "Message-ID: <a@x>\nSubject: a\n\nx\n")
	writeRaw(t, dir, "cur", "2,U=2:2,F", "Message-ID: <b@x>\nSubject: b\n\nx\n")
	b := &bulkRead{title: "archive", accts: map[string]bool{"w": true},
		paths: []string{filepath.Join(dir, "new", "1,U=1"), filepath.Join(dir, "cur", "2,U=2:2,F"), filepath.Join(dir, "cur", "gone:2,")}}
	done := markAllRead(b)().(mailBulkDone)
	if done.n != 2 || done.err == nil || !done.accts["w"] {
		t.Fatalf("%+v", done)
	}
	for _, p := range []string{"cur/1,U=1:2,S", "cur/2,U=2:2,FS"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
}
