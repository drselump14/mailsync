package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/drselump14/mailsync/internal/actlog"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/inbox"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/msginfo"
	"github.com/drselump14/mailsync/internal/newsletter"
	"github.com/drselump14/mailsync/internal/spam"
	"github.com/drselump14/mailsync/internal/summary"
	"github.com/drselump14/mailsync/internal/testimap"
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
	if v := m.View(); strings.Contains(v, "Please review the plan.") || !strings.Contains(v, "会議の件") {
		t.Fatalf("the list shows no message until enter:\n%s", v)
	}
	if _, cmd := m.key("enter"); !m.reading || cmd == nil {
		t.Fatal("enter opens the mail (and marks it read)")
	}
	v := m.View()
	if !strings.Contains(v, "会議の件") || !strings.Contains(v, "│") {
		t.Fatalf("an open mail is shown right of the list:\n%s", v)
	}
	m.key("q")
	if m.reading {
		t.Fatal("q goes back to the list")
	}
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
	m.key("enter")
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

func TestMailUICompose(t *testing.T) {
	t.Setenv("MAILSYNC_NO_IMAGES", "1")
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Mail: config.Mail{Name: "Me Myself"},
		Accounts: []config.Account{
			{Name: "w", User: "me@work.jp", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."},
			{Name: "p", User: "me@home.jp", SendCmd: "fake-p", Maildir: filepath.Join(root, "p"), OfflineimapAccount: "p", Sep: "."},
		}}
	// sent to the home address, found in the work account (a forward)
	writeRaw(t, filepath.Join(root, "w", "INBOX"), "cur", "1,U=1:2,S", "Message-ID: <q@x>\nFrom: Tanaka <tanaka@corp.jp>\nTo: me@home.jp, sato@corp.jp\nSubject: Plan\nDate: Tue, 01 Dec 2026 10:00:00 +0900\n\nPlease review.\n")

	m := newMailModel(cfg)
	m.width, m.height = 140, 20
	var synced []string
	m.syncFn = func(a, f string) { synced = append(synced, a+"/"+f) }
	var editLine int
	edit := func(f func(string) string) { // the user's editing
		m.editFn = func(path string, line int) tea.Cmd {
			editLine = line
			b, _ := os.ReadFile(path)
			os.WriteFile(path, []byte(f(string(b))), 0o600)
			return func() tea.Msg { return mailEdited{} }
		}
	}
	var sentCmd string
	var sentTo []string
	var sentMsg []byte
	m.sendFn = func(cmd string, rcpt []string, msg []byte) error {
		sentCmd, sentTo, sentMsg = cmd, rcpt, msg
		return nil
	}
	m.reload()
	run := func(cmd tea.Cmd) {
		for cmd != nil {
			_, cmd = m.Update(cmd())
		}
	}

	press := func(keys ...string) { // "enter", "esc", "tab" or text
		for _, k := range keys {
			var msg tea.KeyMsg
			switch k {
			case "enter":
				msg = tea.KeyMsg{Type: tea.KeyEnter}
			case "esc":
				msg = tea.KeyMsg{Type: tea.KeyEsc}
			case "tab":
				msg = tea.KeyMsg{Type: tea.KeyTab}
			case " ":
				msg = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")}
			case "bs":
				msg = tea.KeyMsg{Type: tea.KeyBackspace}
			default:
				msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
			}
			_, cmd := m.Update(msg)
			run(cmd)
		}
	}

	// n asks To, Cc, Bcc, Subject in turn; no To: nothing more.
	press("n")
	if f, _ := m.composeFoot(); f != "To: █" {
		t.Fatalf("prompt %q", f)
	}
	press("enter")
	if m.comp != nil || m.flash != "No recipients specified." {
		t.Fatalf("no To: %v %q", m.comp, m.flash)
	}
	press("n", "a@b.jp", "esc")
	if m.comp != nil || m.flash != "cancelled" {
		t.Fatal("esc")
	}
	var seen string
	edit(func(s string) string { seen = s; return s })
	press("n", "a@b.jp", "enter", "c@d.jp", "enter")
	if f, _ := m.composeFoot(); f != "Bcc: █" {
		t.Fatalf("prompt %q", f)
	}
	press("enter", "Hello", " ", "there", "bs", "e", "enter")
	if !strings.Contains(seen, "To: a@b.jp\nCc: c@d.jp\nBcc: \nSubject: Hello there\n") {
		t.Fatalf("draft:\n%s", seen)
	}
	if m.comp != nil || m.flash != "Aborted unmodified message." || editLine != 8 {
		t.Fatalf("unmodified new mail: %+v %q line %d", m.comp, m.flash, editLine)
	}

	// R: reply to all from the address it was sent to; enter keeps each
	// prefilled header.
	edit(func(s string) string { return "Thanks!\n" + s }) // text above the headers
	press("R")
	if m.comp == nil {
		t.Fatal(m.flash)
	}
	if f, _ := m.composeFoot(); f != `To: "Tanaka" <tanaka@corp.jp>█` {
		t.Fatalf("prompt %q", f)
	}
	d := m.comp.base
	press("enter", "enter", "enter", "enter")
	if d.From != "Me Myself <me@home.jp>" || d.To != `"Tanaka" <tanaka@corp.jp>` || d.Cc != "<sato@corp.jp>" || d.Subject != "Re: Plan" || editLine != d.BodyLine() {
		t.Fatalf("reply draft: %+v line %d", d, editLine)
	}
	if m.comp == nil || m.comp.err == "" {
		t.Fatalf("bad draft accepted: %+v", m.comp)
	}
	edit(func(s string) string {
		s = strings.TrimPrefix(s, "Thanks!\n")
		return strings.Replace(s, "\n\n", "\n\nLooks good.\n", 1)
	})
	press("e")
	if m.comp.err != "" || !strings.Contains(m.View(), "Looks good.") || !strings.Contains(m.View(), "y:Send") {
		t.Fatalf("review: %q\n%s", m.comp.err, m.View())
	}
	press("y")
	if m.comp != nil || sentCmd != "fake-p" || strings.Join(sentTo, ",") != "tanaka@corp.jp,sato@corp.jp" {
		t.Fatalf("send: %v %q %v %q", m.comp, sentCmd, sentTo, m.flash)
	}
	if !strings.Contains(string(sentMsg), "In-Reply-To: <q@x>") || !strings.Contains(string(sentMsg), "Looks good.") {
		t.Fatalf("message:\n%s", sentMsg)
	}
	if !strings.HasSuffix(m.all[0].Path, ":2,RS") || len(synced) != 1 || synced[0] != "w/" {
		t.Fatalf("replied flag: %s, synced %v", m.all[0].Path, synced)
	}
	if fs, _ := os.ReadDir(stateFile(cfg, "drafts")); len(fs) != 0 {
		t.Fatalf("draft left: %v", fs)
	}

	// A failed send keeps the draft; d discards it.
	m.sendFn = func(string, []string, []byte) error { return os.ErrPermission }
	edit(func(string) string { return "From: me@work.jp\nTo: a@b.jp\nSubject: x\n\nhi\n" })
	press("n", "a@b.jp", "enter", "enter", "enter", "x", "enter", "y")
	if m.comp == nil || !strings.Contains(m.comp.err, "not sent") {
		t.Fatalf("failed send: %+v", m.comp)
	}
	press("d")
	if fs, _ := os.ReadDir(stateFile(cfg, "drafts")); m.comp != nil || len(fs) != 0 {
		t.Fatalf("discard: %v %v", m.comp, fs)
	}
}

func TestSendmail(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	if err := sendmail("f() { printf '%s\\n' \"$@\" > "+out+"; cat >> "+out+"; }; f", []string{"a@b.jp", "-x@c.jp"}, []byte("MSG")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(out); string(b) != "--\na@b.jp\n-x@c.jp\nMSG" {
		t.Fatalf("%q", b)
	}
	if err := sendmail("echo boom >&2; false", nil, nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatal(err)
	}
}

func TestComposeAddressCompletion(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", User: "me@work.jp", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	m := newMailModel(cfg)
	m.startCompose("n")
	m.comp.in = []rune("a@b.jp, tana")
	_, cmd := m.promptKey(tea.KeyMsg{Type: tea.KeyTab})
	if cmd == nil || !strings.Contains(m.comp.err, "looking up tana") {
		t.Fatalf("no lookup: %q", m.comp.err)
	}
	m.gotAddrs(mailAddrs{token: "tana", matches: []index.Address{{Name: "Tanaka, Ken", Email: "ken@corp.jp"}, {Email: "tanabe@x.jp"}}})
	if got := string(m.comp.in); got != `a@b.jp, "Tanaka, Ken" <ken@corp.jp>` {
		t.Fatalf("completed %q", got)
	}
	m.promptKey(tea.KeyMsg{Type: tea.KeyTab})
	if got := string(m.comp.in); got != "a@b.jp, tanabe@x.jp" {
		t.Fatalf("next match %q", got)
	}
	m.promptKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(",")})
	if m.comp.matches != nil || string(m.comp.in) != "a@b.jp, tanabe@x.jp," {
		t.Fatal("typing ends the completion")
	}
	m.gotAddrs(mailAddrs{token: "old", matches: []index.Address{{Email: "z@z.jp"}}})
	if strings.Contains(string(m.comp.in), "z@z.jp") {
		t.Fatal("stale lookup applied")
	}
}

func TestOpenMarksRead(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: a@x.jp\nSubject: A\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n\nA\n")
	writeRaw(t, in, "new", "2,U=2", "Message-ID: <b@x>\nFrom: b@x.jp\nSubject: B\nDate: Tue, 01 Dec 2026 10:00:00 +0900\n\nB\n")
	m := newMailModel(cfg)
	m.syncFn = func(string, string) {}
	m.reload()
	run := func(_ tea.Model, cmd tea.Cmd) {
		for cmd != nil {
			_, cmd = m.Update(cmd())
		}
	}
	run(m.key("j"))
	run(m.key("k"))
	if !m.all[0].Unread || !m.all[1].Unread {
		t.Fatal("moving through the list marked mail read")
	}
	run(m.key("enter"))
	if m.items[0].Unread || !m.items[1].Unread {
		t.Fatal("opening did not mark it read")
	}
	run(m.key("j")) // next mail, still open
	if !m.reading || m.items[1].Unread {
		t.Fatal("j in an open mail opens the next one")
	}
}

func TestMailUISummary(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"local-4b"}]}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, string(b))
		reply := "Action: archive\nSummary: Asks you to lunch."
		switch {
		case strings.Contains(string(b), "brief a busy reader"):
			reply = "Two mails came in.\nNeeds you:\n- review the plan"
		case strings.Contains(string(b), "Please review by Friday."):
			reply = "Action: todo\nSummary: Asks you to review the plan by Friday."
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": reply}}}})
	}))
	defer srv.Close()
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Summary:  config.Summary{Endpoint: srv.URL + "/v1"},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: ".", ArchiveFolder: "Archive", PushDeletes: true, PushNew: true}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: Tanaka <t@corp.jp>\nSubject: Plan\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n\nPlease review by Friday.\n")
	writeRaw(t, in, "new", "2,U=2", "Message-ID: <b@x>\nFrom: Sato <s@corp.jp>\nSubject: Lunch\nDate: Tue, 01 Dec 2026 10:00:00 +0900\n\nLunch?\n")
	writeRaw(t, in, "cur", "3,U=3:2,S", "Message-ID: <c@x>\nFrom: Old <o@corp.jp>\nSubject: Read\nDate: Mon, 30 Nov 2026 10:00:00 +0900\n\nold\n")
	m := newMailModel(cfg)
	m.width, m.height = 140, 30
	m.reload()
	run := func(_ tea.Model, cmd tea.Cmd) {
		for cmd != nil {
			_, cmd = m.Update(cmd())
		}
	}
	run(m.key("S"))
	if m.sum == nil || len(m.sum.rows) != 2 || !m.sum.done || len(calls) != 3 {
		t.Fatalf("summary: %+v, %d calls", m.sum, len(calls))
	}
	if m.selected().Subject != "Plan" || m.listWidth() >= 140 {
		t.Fatalf("selected %q, list %d wide (the summary is on the right)", m.selected().Subject, m.listWidth())
	}
	v := m.View()
	for _, want := range []string{"Summary · 2 unread · local-4b", "Please review by Friday.", "Tanaka: Plan", "Asks you to review the plan by Friday.", "suggested: TODO", "todo ", "arch "} {
		if !strings.Contains(v, want) {
			t.Fatalf("view lacks %q:\n%s", want, v)
		}
	}
	if n := strings.Count(v, "\n") + 1; n != 30 {
		t.Fatalf("view is %d lines, want 30:\n%s", n, v)
	}
	if m.items[0].Unread != true {
		t.Fatal("the preview marked the mail read")
	}
	run(m.key("O")) // the overview in place of the preview
	if v := m.View(); !strings.Contains(v, "Needs you:") || strings.Contains(v, "Please review by Friday.") {
		t.Fatalf("overview:\n%s", v)
	}
	run(m.key("O"))
	if strings.Contains(v, "Old: Read") || !strings.Contains(calls[0], "Please review by Friday.") {
		t.Fatal("read mail summed up, or the text not sent")
	}
	if m.items[0].Unread != true {
		t.Fatal("summing up marked mail read")
	}

	// y accepts todo: flagged and read, on to the next mail.
	run(m.key("y"))
	plan := m.items[0]
	if !strings.Contains(plan.Path, ":2,FS") || plan.Unread || m.sum.rows[0].acted != "todo" {
		t.Fatalf("todo: %s unread=%v acted=%q", plan.Path, plan.Unread, m.sum.rows[0].acted)
	}
	if m.selected().Subject != "Lunch" {
		t.Fatalf("after todo: on %q", m.selected().Subject)
	}
	// y accepts archive: the mail leaves the Inbox.
	run(m.key("y"))
	for _, it := range m.all {
		if it.Subject == "Lunch" {
			t.Fatalf("not archived: %q", m.flash)
		}
	}
	if !strings.Contains(m.flash, "every mail of the summary dealt with") {
		t.Fatalf("flash: %q", m.flash)
	}
	// Both were kept for learning: what was suggested, what was done, how.
	ev, err := actlog.Load(filepath.Join(root, "actions.jsonl"))
	if err != nil || len(ev) != 2 {
		t.Fatalf("history: %+v %v", ev, err)
	}
	if e := ev[0]; e.Action != "todo" || e.Suggested != "todo" || !e.ByModel || !e.Accepted || e.Source != "summary" ||
		e.From != "t@corp.jp" || e.Domain != "corp.jp" || e.MessageID != "a@x" || !e.Unread || e.Summary == "" {
		t.Fatalf("todo event: %+v", e)
	}
	if e := ev[1]; e.Action != "archive" || e.Suggested != "archive" || !e.Accepted {
		t.Fatalf("archive event: %+v", e)
	}

	run(m.key("S")) // close
	if m.sum != nil {
		t.Fatal("S again closes")
	}

	// Nothing unread: S sums up the mail shown instead.
	run(m.key("S"))
	if m.sum == nil || !m.sum.all || len(m.sum.rows) != 2 || !strings.Contains(m.View(), "Summary · 2 mails (none unread)") {
		t.Fatalf("none unread: %+v", m.sum)
	}
	run(m.key("S"))

	// The daemon summed up a mail already: S takes it from the cache.
	writeRaw(t, in, "new", "4,U=4", "Message-ID: <d@x>\nFrom: Ito <i@corp.jp>\nSubject: Report\nDate: Thu, 03 Dec 2026 10:00:00 +0900\n\nReport attached.\n")
	summary.OpenCache(summary.CachePath(cfg)).Put("local-4b", "d@x", summary.Line{Action: summary.Open, Text: "Sends the monthly report."})
	m.reload()
	n := len(calls)
	run(m.key("S"))
	if len(calls) != n || !m.sum.done || m.sum.rows[0].line.Text != "Sends the monthly report." {
		t.Fatalf("cache: %d new calls, %+v", len(calls)-n, m.sum.rows)
	}
	run(m.key("enter")) // open: the pane gives way to the mail
	if !m.reading || m.sumOn() {
		t.Fatal("enter opens the mail")
	}
	run(m.key("q"))
	if !m.sumOn() {
		t.Fatal("q on the mail goes back to the summary")
	}

	// Server down: one clear message.
	srv.Close()
	writeRaw(t, in, "new", "5,U=5", "Message-ID: <e@x>\nFrom: Kato <k@corp.jp>\nSubject: Hi\nDate: Fri, 04 Dec 2026 10:00:00 +0900\n\nHi.\n")
	m2 := newMailModel(cfg)
	m2.reload()
	m2.summer = summary.New(cfg.Summary, filepath.Join(root, "empty.json"))
	_, cmd := m2.key("S")
	for cmd != nil {
		_, cmd = m2.Update(cmd())
	}
	if !strings.Contains(m2.sum.err, "osaurus serve") {
		t.Fatalf("down: %q", m2.sum.err)
	}
}

func TestMailUISummaryAuto(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "Action: archive\nSummary: A note."}}}})
	}))
	defer srv.Close()
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Summary:  config.Summary{Endpoint: srv.URL + "/v1", Model: "m"},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@x>\nSubject: One\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n\none\n")
	m := newMailModel(cfg)
	m.width, m.height = 120, 30
	m.sumWant = true
	m.reload()
	run := func(_ tea.Model, cmd tea.Cmd) {
		for cmd != nil {
			_, cmd = m.Update(cmd())
		}
	}
	run(m, m.sumAuto())
	if !m.sumOn() || len(m.sum.rows) != 1 || !m.sum.done {
		t.Fatalf("not shown on its own: %+v", m.sum)
	}
	if m.sumAuto() != nil {
		t.Fatal("nothing new: nothing to do")
	}
	m.sum.rows[0].acted = "todo"

	// New mail: added, what was done kept.
	writeRaw(t, in, "new", "2,U=2", "Message-ID: <b@x>\nFrom: B <b@x>\nSubject: Two\nDate: Thu, 03 Dec 2026 10:00:00 +0900\n\ntwo\n")
	m.reload()
	run(m, m.sumAuto())
	if len(m.sum.rows) != 2 || !m.sum.done {
		t.Fatalf("new mail not added: %+v", m.sum.rows)
	}
	if _, r := m.sumRowOf(&mailItem{Message: inbox.Message{ID: "a@x", Account: "w"}}); r == nil || r.acted != "todo" {
		t.Fatal("what was done is lost")
	}

	// q hides it, and it stays hidden through new mail until S.
	run(m.key("q"))
	if m.sum != nil || m.sumWant {
		t.Fatal("q hides the pane")
	}
	writeRaw(t, in, "new", "3,U=3", "Message-ID: <c@x>\nFrom: C <c@x>\nSubject: Three\nDate: Fri, 04 Dec 2026 10:00:00 +0900\n\nthree\n")
	m.reload()
	if m.sumAuto() != nil || m.sum != nil {
		t.Fatal("hidden pane came back")
	}
	if _, cmd := m.key("q"); cmd == nil {
		t.Fatal("q without the pane quits")
	} else if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("q without the pane quits")
	}
}

func TestMailUISummarySpamUnsub(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		reply := "Action: spam\nSummary: Claims your account is locked."
		if strings.Contains(string(b), "Shoes.") {
			reply = "Action: unsubscribe\nSummary: A sale on shoes."
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": reply}}}})
	}))
	defer srv.Close()
	imapSrv := testimap.Start(t, "Junk")
	ic := imapSrv.Client()
	testimap.Append(t, ic, "INBOX", testimap.Msg("locked"))
	spam.Dial = func(context.Context, *config.Config, *config.Account) (*imapclient.Client, error) {
		return imapSrv.Client(), nil
	}

	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Summary: config.Summary{Endpoint: srv.URL + "/v1", Model: "m"},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: ".",
			ArchiveFolder: "Archive", PushDeletes: true, PushNew: true}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: Bank <x@evil.example>\nSubject: Locked\nDate: Fri, 04 Dec 2026 10:00:00 +0900\n\nLog in now.\n")
	writeRaw(t, in, "new", "2,U=2", "Message-ID: <b@x>\nFrom: Shop <s@shop.example>\nSubject: Sale\nList-Unsubscribe: <https://shop.example/u>\nDate: Thu, 03 Dec 2026 10:00:00 +0900\n\nShoes.\n")
	m := newMailModel(cfg)
	m.width, m.height = 140, 30
	opened := ""
	m.openFn = func(p string) error { opened = p; return nil }
	m.sumWant = true
	m.reload()
	run := func(_ tea.Model, cmd tea.Cmd) {
		for cmd != nil {
			_, cmd = m.Update(cmd())
		}
	}
	run(m, m.sumAuto())
	if v := m.View(); !strings.Contains(v, "suggested: SPAM") || !strings.Contains(v, "spam ") || !strings.Contains(v, "unsb ") {
		t.Fatalf("view:\n%s", v)
	}
	run(m.key("y"))
	if m.confirmSpam == nil {
		t.Fatal("spam asks first")
	}
	run(m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")}))
	for _, it := range m.all {
		if it.Subject == "Locked" {
			t.Fatalf("still in the Inbox: %q", m.flash)
		}
	}
	st, err := ic.Status("Junk", &imap.StatusOptions{NumMessages: true}).Wait()
	if err != nil || *st.NumMessages != 1 {
		t.Fatalf("not moved on the server: %v %v", st, err)
	}
	if m.selected().Subject != "Sale" {
		t.Fatalf("after spam: on %q", m.selected().Subject)
	}
	_ = opened
	// y on the newsletter asks to unsubscribe (archived once done); n cancels.
	run(m.key("y"))
	if m.confirm == nil || m.unsubArchive == "" {
		t.Fatal("unsubscribe asks first")
	}
	run(m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")}))
	if m.confirm != nil || m.unsubArchive != "" || len(m.all) != 1 {
		t.Fatal("n cancels")
	}
	// Unsubscribed (as the y answer would): archived and marked done.
	m.unsubArchive = m.selected().Path
	run(m.Update(mailUnsub{who: "s@shop.example", how: "link"}))
	if len(m.all) != 0 || m.sum.rows[1].acted != "unsubscribed" {
		t.Fatalf("after unsubscribe: %d in Inbox, %q, %q", len(m.all), m.sum.rows[1].acted, m.flash)
	}
}
