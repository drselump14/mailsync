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
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/charmbracelet/x/ansi"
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

// The summary view's older tests: steps done at once, every group shown
// (sumfast_test.go turns both back on).
func init() {
	undoWait, foldByDefault = time.Millisecond, false
}

// drainCmd runs cmd and what it leads to, batches too, as bubbletea would.
func drainCmd(m *mailModel, cmd tea.Cmd) {
	for cmd != nil {
		msg := cmd()
		if b, ok := msg.(tea.BatchMsg); ok {
			for _, c := range b {
				drainCmd(m, c)
			}
			return
		}
		_, cmd = m.Update(msg)
	}
}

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
	if v := m.View(); !strings.Contains(v, "Please review the plan.") || !strings.Contains(v, "会議の件") {
		t.Fatalf("the selected mail is previewed beside the list from the start:\n%s", v)
	}
	if m.items[0].Unread != true {
		t.Fatal("a previewed mail is not marked read")
	}
	m.width = 90 // narrow: the list alone until enter
	if v := m.View(); strings.Contains(v, "Please review the plan.") {
		t.Fatalf("narrow screen previews:\n%s", v)
	}
	m.width = 140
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
	if !m.attMode || len(m.atts) != 2 || m.atts[0].Type != "text/html" { // the HTML first, as neomutt
		t.Fatalf("attachments: %v %+v", m.attMode, m.atts)
	}
	if v := m.View(); !strings.Contains(v, "2 attachments") || !strings.Contains(v, "application/pdf") {
		t.Fatalf("attachment list:\n%s", v)
	}
	m.attKey("j")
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
		drainCmd(m, cmd)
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
		drainCmd(m, cmd)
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
	run(m.key("J")) // next mail, still open
	if !m.reading || m.items[1].Unread {
		t.Fatal("J in an open mail opens the next one")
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
		drainCmd(m, cmd)
	}
	resum := func() { m.sum, m.listView = nil, true; run(m.key("L")) }
	run(m.key("L")) // the summary view, its summary made
	if m.sum == nil || len(m.sum.rows) != 2 || !m.sum.done || len(calls) != 3 {
		t.Fatalf("summary: %+v, %d calls", m.sum, len(calls))
	}
	if m.selected().Subject != "Plan" || m.listWidth() != 70 {
		t.Fatalf("selected %q, list %d wide, want half", m.selected().Subject, m.listWidth())
	}
	v := m.View()
	for _, want := range []string{"Summary · Inbox: 3 messages (2 unread) · local-4b", "✦ NEEDS YOU 1", "Two mails came in.", "TODO   Tanaka           Asks you to review the plan", "T go through them", "↳ Asks you to review the plan by", "TODO 1", "ARCHIVE 1", "OTHER 1", "Y take 2 checked", "[x]   "} {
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
	if !strings.Contains(v, "Please review by Friday.") || !strings.Contains(v, "✦ TODO") {
		t.Fatal("the summary view does not preview the selected mail")
	}
	if !strings.Contains(v, "↳ Asks you to lunch.") {
		t.Fatal("no summary under a mail not selected")
	}
	for _, l := range strings.Split(v, "\n") {
		if w := ansi.StringWidth(l); w != m.width {
			t.Fatalf("line %d wide, want %d: %q", w, m.width, ansi.Strip(l))
		}
	}
	if strings.Index(v, "TODO 1") > strings.Index(v, "ARCHIVE 1") || strings.Index(v, "ARCHIVE 1") > strings.Index(v, "OTHER 1") {
		t.Fatalf("groups out of order:\n%s", v)
	}
	run(m.key("j")) // moving in the summary
	if v := m.View(); m.selected().Subject != "Lunch" || strings.Contains(v, "Please review by Friday.") {
		t.Fatalf("j in the summary, preview of %q:\n%s", m.selected().Subject, v)
	}
	if !m.items[1].Unread {
		t.Fatal("previewing from the summary marked the mail read")
	}
	m.width = 90 // too narrow for both: the list only
	if v := m.View(); m.listWidth() != 90 || strings.Contains(v, "Lunch?") {
		t.Fatalf("narrow summary view:\n%s", v)
	}
	m.width = 140
	run(m.key("k"))
	run(m.key("enter")) // open: the preview, its summary and step under it
	if v := m.View(); !strings.Contains(v, "Please review by Friday.") || !strings.Contains(v, "✦ TODO") || strings.Contains(v, "Summary · Inbox") {
		t.Fatalf("open mail:\n%s", v)
	}
	run(m.key("q"))
	if err := m.setRead(&m.items[0], false); err != nil { // as it was before opening
		t.Fatal(err)
	}
	m.sum.rows[0].acted = ""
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
	if err != nil || len(ev) != 3 || ev[0].Action != "open" {
		t.Fatalf("history: %+v %v", ev, err)
	}
	ev = ev[1:]
	if e := ev[0]; e.Action != "todo" || e.Suggested != "todo" || !e.ByModel || !e.Accepted || e.Source != "summary" ||
		e.From != "t@corp.jp" || e.Domain != "corp.jp" || e.MessageID != "a@x" || !e.Unread || e.Summary == "" {
		t.Fatalf("todo event: %+v", e)
	}
	if e := ev[1]; e.Action != "archive" || e.Suggested != "archive" || !e.Accepted {
		t.Fatalf("archive event: %+v", e)
	}

	run(m.key("L")) // the list view: the summary kept, its keys off
	if m.sum == nil || m.sumOn() || strings.Contains(m.View(), "Summary · Inbox") {
		t.Fatal("L: the list view")
	}
	if _, cmd := m.key("y"); cmd != nil || m.confirmBatch != nil {
		t.Fatal("y acts in the list view")
	}
	run(m.key("L"))
	if !m.sumOn() {
		t.Fatal("L again: the summary view")
	}
	if _, cmd := m.key("q"); cmd == nil {
		t.Fatal("q in the summary view quits")
	} else if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("q in the summary view quits")
	}

	// Nothing unread: the mail shown is summed up instead.
	resum()
	if m.sum == nil || !m.sum.all || len(m.sum.rows) != 2 || !strings.Contains(m.View(), "Summary · Inbox: 2 messages (0 unread)") {
		t.Fatalf("none unread: %+v", m.sum)
	}

	// The daemon summed up a mail already: S takes it from the cache.
	writeRaw(t, in, "new", "4,U=4", "Message-ID: <d@x>\nFrom: Ito <i@corp.jp>\nSubject: Report\nDate: Thu, 03 Dec 2026 10:00:00 +0900\n\nReport attached.\n")
	summary.OpenCache(summary.CachePath(cfg)).Put("local-4b", "d@x", summary.Line{Action: summary.Open, Text: "Sends the monthly report."})
	m.reload()
	n := len(calls)
	resum()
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
	_, cmd := m2.key("L")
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
		drainCmd(m, cmd)
	}
	run(m, m.sumAuto())
	if !m.sumOn() || len(m.sum.rows) != 1 || !m.sum.done {
		t.Fatalf("not shown on its own: %+v", m.sum)
	}
	run(m.key("esc"))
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

	// j/k go round the summary view; L: the list view, through new mail
	// until L again.
	start := m.selected().Subject
	run(m.key("j")) // j/k in the pane: through the mail summed up, round
	if m.selected().Subject == start {
		t.Fatalf("j in the pane stayed on %q", start)
	}
	run(m.key("j"))
	if m.selected().Subject != start {
		t.Fatalf("j past the last: on %q, want %q", m.selected().Subject, start)
	}
	run(m.key("k"))
	if m.selected().Subject == start {
		t.Fatalf("k past the first stayed on %q", start)
	}
	run(m.key("L"))
	if m.sumOn() || !m.listView {
		t.Fatal("L: the list view")
	}
	writeRaw(t, in, "new", "3,U=3", "Message-ID: <c@x>\nFrom: C <c@x>\nSubject: Three\nDate: Fri, 04 Dec 2026 10:00:00 +0900\n\nthree\n")
	m.reload()
	run(m, m.sumAuto()) // still summed up, for the way back
	if m.sumOn() || len(m.sum.rows) != 3 {
		t.Fatalf("the list view left: %v, %d rows", m.sumOn(), len(m.sum.rows))
	}
	run(m.key("L"))
	if !m.sumOn() {
		t.Fatal("L again: the summary view")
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
		drainCmd(m, cmd)
	}
	run(m, m.sumAuto())
	if v := m.View(); !strings.Contains(v, "SPAM 1") || !strings.Contains(v, "UNSUBSCRIBE 1") {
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

func TestMailUISummaryBatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		reply := "Action: archive\nSummary: A newsletter."
		if strings.Contains(string(b), "Sign by Friday.") {
			reply = "Action: todo\nSummary: Asks you to sign by Friday."
		} else if strings.Contains(string(b), "Photos.") {
			reply = "Action: open\nSummary: Shares photos."
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": reply}}}})
	}))
	defer srv.Close()
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Summary: config.Summary{Endpoint: srv.URL + "/v1", Model: "m"},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: ".",
			ArchiveFolder: "Archive", PushDeletes: true, PushNew: true}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@x>\nSubject: Lease\nDate: Fri, 04 Dec 2026 10:00:00 +0900\n\nSign by Friday.\n")
	writeRaw(t, in, "new", "2,U=2", "Message-ID: <b@x>\nFrom: B <b@x>\nSubject: News 1\nDate: Thu, 03 Dec 2026 10:00:00 +0900\n\nNews.\n")
	writeRaw(t, in, "new", "3,U=3", "Message-ID: <c@x>\nFrom: C <c@x>\nSubject: News 2\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n\nMore news.\n")
	writeRaw(t, in, "new", "4,U=4", "Message-ID: <d@x>\nFrom: D <d@x>\nSubject: Trip\nDate: Tue, 01 Dec 2026 10:00:00 +0900\n\nPhotos.\n")
	m := newMailModel(cfg)
	m.width, m.height = 140, 30
	m.sumWant = true
	m.reload()
	run := func(_ tea.Model, cmd tea.Cmd) {
		drainCmd(m, cmd)
	}
	run(m, m.sumAuto())
	run(m.key("Y")) // the 3 checked (archive 2, todo 1), no asking
	if m.confirmBatch != nil {
		t.Fatalf("Y asked: %+v", m.confirmBatch)
	}
	if !strings.Contains(m.all[0].Path, ":2,FS") {
		t.Fatalf("Y: the todo flagged: %s", m.all[0].Path)
	}
	var left []string
	for _, it := range m.all {
		left = append(left, it.Subject)
	}
	if strings.Join(left, ",") != "Lease,Trip" || m.all[0].Unread || !strings.Contains(m.flash, "archived 2, todo 1") {
		t.Fatalf("after Y: %v %q", left, m.flash)
	}
	if m.selected().Subject != "Trip" {
		t.Fatalf("on %q: the open suggestion is left", m.selected().Subject)
	}
	ev, _ := actlog.Load(filepath.Join(root, "actions.jsonl"))
	if len(ev) != 3 || !ev[0].Accepted || !ev[2].Accepted {
		t.Fatalf("batch history: %+v", ev)
	}
}

func TestMailUISummaryReadMailLine(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "Action: archive\nSummary: A receipt."}}}})
	}))
	defer srv.Close()
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Summary:  config.Summary{Endpoint: srv.URL + "/v1", Model: "m"},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@x>\nSubject: New\nDate: Fri, 04 Dec 2026 10:00:00 +0900\n\nnew\n")
	writeRaw(t, in, "cur", "2,U=2:2,S", "Message-ID: <b@x>\nFrom: B <b@x>\nSubject: Receipt\nDate: Thu, 03 Dec 2026 10:00:00 +0900\n\nThanks.\n")
	m := newMailModel(cfg)
	m.width, m.height = 140, 30
	m.sumWant = true
	m.reload()
	run := func(_ tea.Model, cmd tea.Cmd) {
		drainCmd(m, cmd)
	}
	run(m, m.sumAuto())
	if len(m.sum.rows) != 1 || calls != 1 {
		t.Fatalf("set: %d rows, %d calls", len(m.sum.rows), calls)
	}
	run(m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})) // the read mail: outside the set, summed up once selected
	if calls != 2 {
		t.Fatalf("%d calls", calls)
	}
	run(m.Update(tea.KeyMsg{Type: tea.KeyEnter}))
	if v := m.View(); !strings.Contains(v, "A receipt.") || !strings.Contains(v, "✦ ARCHIVE") || strings.Contains(v, "Not in this summary") {
		t.Fatalf("open read mail:\n%s", v)
	}
	if len(m.sum.rows) != 1 {
		t.Fatal("the set (and its overview) changed")
	}
}

func TestMailUITodoist(t *testing.T) {
	var created []map[string]string
	closed := ""
	td := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/tasks":
			var b map[string]string
			json.NewDecoder(r.Body).Decode(&b)
			created = append(created, b)
			json.NewEncoder(w).Encode(map[string]string{"id": "t9"})
		case strings.HasSuffix(r.URL.Path, "/close"):
			closed = r.URL.Path
			w.WriteHeader(204)
		}
	}))
	defer td.Close()
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "Action: todo\nSummary: Asks you to sign the lease by Friday."}}}})
	}))
	defer llm.Close()
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Summary: config.Summary{Endpoint: llm.URL + "/v1", Model: "m"},
		Todoist: config.Todoist{Enabled: true, TokenCmd: "echo tok", API: td.URL},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: ".",
			ArchiveFolder: "Archive", PushDeletes: true, PushNew: true}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: Landlord <l@x.example>\nSubject: Lease\nDate: Fri, 04 Dec 2026 10:00:00 +0900\n\nSign by Friday.\n")
	m := newMailModel(cfg)
	m.width, m.height = 140, 30
	var waited []string
	m.syncWaitFn = func(acct string, folders []string) error {
		waited = append(waited, strings.Join(folders, ","))
		return nil
	}
	m.sumWant = true
	m.reload()
	run := func(_ tea.Model, cmd tea.Cmd) {
		for cmd != nil {
			msg := cmd()
			if b, ok := msg.(tea.BatchMsg); ok { // run each, in order
				for _, c := range b {
					if c != nil {
						run2 := c
						for run2 != nil {
							_, run2 = m.Update(run2())
						}
					}
				}
				return
			}
			_, cmd = m.Update(msg)
		}
	}
	run(m, m.sumAuto())
	run(m.key("y")) // accept: todo, and a Todoist task
	if len(created) != 1 || created[0]["content"] != "Asks you to sign the lease by Friday." || created[0]["due_string"] != "friday" ||
		!strings.Contains(created[0]["description"], "Message-ID: <a@x>") || !strings.Contains(created[0]["description"], "From: Landlord") {
		t.Fatalf("task: %+v (%q)", created, m.flash)
	}
	if _, ok := m.todoLinks().Get("w", "a@x"); !ok || !strings.Contains(m.flash, "in Todoist") {
		t.Fatalf("not linked: %q", m.flash)
	}
	// t again: done: the task closed, unstarred then archived.
	run(m.key("t"))
	if closed != "/tasks/t9/close" || len(m.all) != 0 || len(waited) < 1 || waited[0] != "INBOX" {
		t.Fatalf("done: closed %q, %d in Inbox, waits %v, %q", closed, len(m.all), waited, m.flash)
	}
	if _, ok := m.todoLinks().Get("w", "a@x"); ok {
		t.Fatal("link kept")
	}
}

// Summaries are for the Inbox only: another folder or a search shows no
// pane, sums nothing up, and S/tab say so; back in the Inbox the pane is
// there again.
func TestMailUISummaryInboxOnly(t *testing.T) {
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
		drainCmd(m, cmd)
	}
	run(m, m.sumAuto())
	if !m.sumOn() {
		t.Fatal("inbox: pane shown")
	}
	before := calls

	m.query, m.queryTitle = `account:w folder:"Sent Mail"`, "Sent Mail"
	if m.sumOn() {
		t.Fatal("another folder shows the pane")
	}
	if m.sumAuto() != nil {
		t.Fatal("another folder sums up")
	}
	m.reading = true
	if m.sumSide() || m.sumAuto() != nil {
		t.Fatal("a mail opened from another folder is summed up")
	}
	m.reading = false
	for _, k := range []string{"L"} {
		run(m.key(k))
		if m.sumOn() || !strings.Contains(m.flash, "for the Inbox") {
			t.Fatalf("%s outside the Inbox: %q", k, m.flash)
		}
	}
	if calls != before {
		t.Fatal("the model was asked outside the Inbox")
	}

	m.query = "account:w folder:INBOX" // one account's INBOX counts
	if !m.inInbox() || !m.sumOn() {
		t.Fatal("an account's INBOX shows the pane")
	}
	m.query, m.queryTitle = "", ""
	if !m.sumOn() {
		t.Fatal("back in the Inbox the pane is there")
	}
}

// F stars and unstars, nothing else: read state kept, no archive, the
// flag pushed; it works with a mail open too.
func TestMailUIStar(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@x>\nSubject: One\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n\none\n")
	m := newMailModel(cfg)
	m.width, m.height = 120, 30
	m.reload()
	var pushed []string
	m.syncFn = func(a, f string) { pushed = append(pushed, a+"/"+f) }
	run := func(_ tea.Model, cmd tea.Cmd) {
		drainCmd(m, cmd)
	}
	run(m.key("F"))
	it := m.selected()
	if !flagged(it) || !it.Unread {
		t.Fatalf("F stars and keeps it unread: %s unread=%v", it.Path, it.Unread)
	}
	if _, err := os.Stat(it.Path); err != nil {
		t.Fatal("the starred file is not where the list says:", err)
	}
	if len(pushed) != 1 || pushed[0] != "w/INBOX" {
		t.Fatalf("pushed: %v", pushed)
	}
	if !strings.Contains(m.flash, "starred") {
		t.Fatal(m.flash)
	}
	m.reading = true
	run(m.key("F"))
	if it := m.selected(); flagged(it) || len(m.items) != 1 {
		t.Fatalf("F with the mail open unstars it, nothing archived: %s, %d items", it.Path, len(m.items))
	}
	ev, _ := actlog.Load(filepath.Join(root, "actions.jsonl"))
	if len(ev) != 2 || ev[0].Action != actlog.Star || ev[1].Action != actlog.Unstar {
		t.Fatalf("logged: %+v", ev)
	}
}

// e is for Inbox mail: in a folder like Sent it archives nothing, says
// why, and the footer does not offer it; a search hit in the INBOX can.
func TestMailUIArchiveInboxOnly(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: ".",
			ArchiveFolder: "Archive", PushDeletes: true, PushNew: true}}}
	sent := filepath.Join(root, "w", "Sent")
	writeRaw(t, sent, "cur", "1,U=1:2,S", "Message-ID: <s@x>\nFrom: Me <me@x>\nSubject: Sent one\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n\nhi\n")
	m := newMailModel(cfg)
	m.width, m.height = 140, 30
	m.reload()
	path := filepath.Join(sent, "cur", "1,U=1:2,S")
	m.query, m.queryTitle = `account:w folder:Sent`, "Sent"
	m.results = []mailItem{{Message: inbox.Message{ID: "s@x", Subject: "Sent one", Account: "w", Path: path}, folder: "Sent"}}
	m.filter()
	m.key("e")
	if _, err := os.Stat(path); err != nil {
		t.Fatal("e moved a sent mail:", err)
	}
	if !strings.Contains(m.flash, "not in the Inbox") {
		t.Fatalf("flash: %q", m.flash)
	}
	if strings.Contains(ansi.Strip(m.View()), " e  Archive") {
		t.Fatal("a folder's footer offers e")
	}
	if !m.canArchive(&mailItem{folder: "inbox"}) {
		t.Fatal("a search hit in the INBOX can be archived")
	}
}

// Among many suggestions: space unchecks one (Y leaves it), ←/→ changes
// one's step (Y takes it as changed, logged as a change), a checks all.
func TestMailUISummaryCheckChange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		reply := "Action: archive\nSummary: A newsletter."
		if strings.Contains(string(b), "Sign by Friday.") {
			reply = "Action: todo\nSummary: Asks you to sign by Friday."
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": reply}}}})
	}))
	defer srv.Close()
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Summary: config.Summary{Endpoint: srv.URL + "/v1", Model: "m"},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: ".",
			ArchiveFolder: "Archive", PushDeletes: true, PushNew: true}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@x>\nSubject: Lease\nDate: Fri, 04 Dec 2026 10:00:00 +0900\n\nSign by Friday.\n")
	writeRaw(t, in, "new", "2,U=2", "Message-ID: <b@x>\nFrom: B <b@x>\nSubject: News 1\nDate: Thu, 03 Dec 2026 10:00:00 +0900\n\nNews.\n")
	writeRaw(t, in, "new", "3,U=3", "Message-ID: <c@x>\nFrom: C <c@x>\nSubject: News 2\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n\nMore news.\n")
	m := newMailModel(cfg)
	m.width, m.height = 140, 44
	m.sumWant = true
	m.reload()
	m.syncFn = func(string, string) {}
	run := func(_ tea.Model, cmd tea.Cmd) {
		drainCmd(m, cmd)
	}
	key := func(k string) {
		if k == "space" {
			run(m.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")}))
			return
		}
		run(m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}))
	}
	run(m, m.sumAuto())
	// listed TODO first, then ARCHIVE; j/k go in that order
	if m.selected().Subject != "Lease" {
		t.Fatalf("starts on %q", m.selected().Subject)
	}
	key("k") // round: from the first to the last
	if m.selected().Subject != "News 2" {
		t.Fatalf("k on the first: on %q", m.selected().Subject)
	}
	key("j") // and from the last to the first
	if m.selected().Subject != "Lease" {
		t.Fatalf("j on the last: on %q", m.selected().Subject)
	}
	key("j")
	if m.selected().Subject != "News 1" {
		t.Fatalf("j: on %q", m.selected().Subject)
	}
	key("space") // News 1 unchecked, on to News 2
	if m.selected().Subject != "News 2" {
		t.Fatalf("space moves on: %q", m.selected().Subject)
	}
	key("H") // H: the HTML view, not the step
	if _, r := m.sumRowIn(m.selected()); r == nil || r.changed() || !m.htmlView {
		t.Fatalf("H in the summary view: html=%v row=%+v", m.htmlView, r)
	}
	key("h") // h too, and back
	if _, r := m.sumRowIn(m.selected()); r == nil || r.changed() || m.htmlView {
		t.Fatalf("h in the summary view: html=%v row=%+v", m.htmlView, r)
	}
	key("H")
	key("t") // News 2: archive → todo, so into the TODO group
	if v := ansi.Strip(m.View()); !strings.Contains(v, "TODO 2") || !strings.Contains(v, "ARCHIVE 1") ||
		strings.Index(v, "12-02 C") > strings.Index(v, "ARCHIVE 1") {
		t.Fatalf("a changed step moves the mail to its group:\n%s", v)
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "✎todo 12-02 C") || !strings.Contains(v, "[ ]   12-03 B") || !strings.Contains(v, "Y take 2 checked") {
		t.Fatalf("view:\n%s", v)
	}
	key("Y") // takes the checked as changed (todo 2), no asking
	if len(m.all) != 3 {
		t.Fatalf("todo keeps mail in the Inbox: %d", len(m.all))
	}
	starred := 0
	for _, it := range m.all {
		if flagged(&it) {
			starred++
		}
		if it.Subject == "News 1" && flagged(&it) {
			t.Fatal("the unchecked one was taken")
		}
	}
	if starred != 2 {
		t.Fatalf("starred %d", starred)
	}
	ev, _ := actlog.Load(filepath.Join(root, "actions.jsonl"))
	var changed *actlog.Event
	for i := range ev {
		if ev[i].Subject == "News 2" {
			changed = &ev[i]
		}
	}
	if changed == nil || !changed.Changed || changed.Accepted || changed.Suggested != "archive" || changed.Action != "todo" {
		t.Fatalf("change logged: %+v", changed)
	}
	// h back to the suggestion: no longer a change; ctrl+a: all checked again
	m.sum.rows[1].acted = ""
	key("ctrl+a")
	for _, r := range m.sum.rows {
		if r.skip {
			t.Fatal("ctrl+a checks all")
		}
	}
	// A short screen: the selected mail stays in sight, round and round.
	m.width, m.height = 90, 7 // no preview; 4 lines of list
	for i := 0; i < 7; i++ {
		key("j")
		v := ansi.Strip(m.View())
		if n := strings.Count(v, "\n") + 1; n != 7 || !strings.Contains(v, m.selected().Subject) {
			t.Fatalf("j %d: %q out of sight (%d lines):\n%s", i, m.selected().Subject, n, v)
		}
	}
}

// The summary view has no focus to switch: its keys and the list's act
// at once; q and ctrl+c quit.
func TestMailUISummaryViewKeys(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	m.width, m.height = 140, 30
	m.sumWant = true
	m.reload()
	m.syncFn = func(string, string) {}
	run := func(_ tea.Model, cmd tea.Cmd) {
		drainCmd(m, cmd)
	}
	run(m, m.sumAuto())
	if !m.sumOn() {
		t.Fatal("the summary view by default")
	}
	m.height = 60
	m.key("?")
	if h := ansi.Strip(m.View()); !strings.Contains(h, "Summary view") || !strings.Contains(h, "the list view") {
		t.Fatalf("help in the summary view:\n%s", h)
	}
	m.helpOn = false
	run(m.key("F")) // the list's mail keys act in the summary view too
	if !flagged(m.selected()) || !m.sumOn() {
		t.Fatal("F in the summary view stars")
	}
	for _, k := range []string{"q", "ctrl+c"} {
		if _, cmd := m.key(k); cmd == nil {
			t.Fatalf("%s does not quit", k)
		} else if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Fatalf("%s does not quit", k)
		}
	}
}

func TestMailUISummaryQuickStepHiddenPane(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "Action: archive\nSummary: A note."}}}})
	}))
	defer srv.Close()
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Summary: config.Summary{Endpoint: srv.URL + "/v1", Model: "m"},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: ".",
			ArchiveFolder: "Archive", PushDeletes: true, PushNew: true}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@x>\nSubject: One\nDate: Fri, 04 Dec 2026 10:00:00 +0900\n\none\n")
	writeRaw(t, in, "new", "2,U=2", "Message-ID: <b@x>\nFrom: B <b@x>\nSubject: Two\nDate: Thu, 03 Dec 2026 10:00:00 +0900\n\ntwo\n")
	m := newMailModel(cfg)
	m.width, m.height = 140, 30
	m.sumWant = true
	m.reload()
	run := func(_ tea.Model, cmd tea.Cmd) {
		drainCmd(m, cmd)
	}
	run(m, m.sumAuto())

	// e/t/o/U/X in the pane set the step, not touching the mail, and move on.
	first := m.selected().Subject
	run(m.key("t"))
	if _, r := m.sumRowIn(&m.items[0]); r == nil || r.action() != summary.Todo || !r.changed() {
		t.Fatalf("t: todo: %+v", r)
	}
	if m.selected().Subject == first {
		t.Fatal("t stays on the mail")
	}
	run(m.key("o")) // read instead of archive
	if _, r := m.sumRowIn(&m.items[1]); r == nil || r.action() != summary.Open {
		t.Fatalf("o: read: %+v", r)
	}
	if len(m.all) != 2 || strings.Contains(m.all[0].Path, ",F") {
		t.Fatalf("the pane changed the mail: %d left, %s", len(m.all), m.all[0].Path)
	}

	// The list view: an open mail still has its summary, and y takes it.
	run(m.key("L"))
	if m.sumOn() {
		t.Fatal("L: the list view")
	}
	m.move(-len(m.items))
	run(m.key("enter"))
	if !m.reading || !m.sumSide() {
		t.Fatal("open mail without the pane: no summary beside it")
	}
	run(m, m.sumAuto())
	if v := m.View(); !strings.Contains(v, "✦ TODO") { // the step set with t, kept
		t.Fatalf("no step under the preview:\n%s", v)
	}
	run(m.key("y"))
	if len(m.all) != 2 || !strings.Contains(m.flash, "odo") {
		t.Fatalf("y did not take the todo: %d left, %q", len(m.all), m.flash)
	}

	// L from an open mail: back to the summary view.
	if !m.reading {
		run(m.key("enter"))
	}
	run(m.key("L"))
	if m.reading || !m.sumOn() {
		t.Fatalf("L from a mail: reading=%v on=%v", m.reading, m.sumOn())
	}

	// e in the summary view archives at once, whatever the step.
	for m.selected().Subject != "Two" {
		m.sumMove(1)
	}
	run(m.key("e"))
	if len(m.all) != 1 || m.all[0].Subject != "One" {
		t.Fatalf("e did not archive Two: %d left, %q", len(m.all), m.flash)
	}

	// A question waits in a box in the middle, not in the footer.
	cp := m.all[0]
	m.confirmSpam = &cp
	lines := strings.Split(ansi.Strip(m.View()), "\n")
	at := -1
	for i, l := range lines {
		if strings.Contains(l, "Move to spam?") {
			at = i
		}
	}
	if at < len(lines)/4 || at > len(lines)*3/4 {
		t.Fatalf("the question at line %d of %d:\n%s", at, len(lines), strings.Join(lines, "\n"))
	}
	run(m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")}))
	if m.confirmSpam != nil || strings.Contains(ansi.Strip(m.View()), "Move to spam?") {
		t.Fatal("n closes the question")
	}
}

func TestMailUIActMenu(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		reply := "Action: archive\nSummary: A newsletter."
		if strings.Contains(string(b), "Sign by Friday.") {
			reply = "Action: todo\nSummary: Asks you to sign by Friday."
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": reply}}}})
	}))
	defer srv.Close()
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Summary: config.Summary{Endpoint: srv.URL + "/v1", Model: "m"},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: ".",
			ArchiveFolder: "Archive", PushDeletes: true, PushNew: true}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@x>\nSubject: Lease\nDate: Fri, 04 Dec 2026 10:00:00 +0900\n\nSign by Friday.\n")
	writeRaw(t, in, "new", "2,U=2", "Message-ID: <b@x>\nFrom: B <b@x>\nSubject: News 1\nDate: Thu, 03 Dec 2026 10:00:00 +0900\n\nNews.\n")
	writeRaw(t, in, "new", "3,U=3", "Message-ID: <c@x>\nFrom: C <c@x>\nSubject: News 2\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n\nMore news.\n")
	m := newMailModel(cfg)
	m.width, m.height = 140, 44
	m.sumWant = true
	m.reload()
	m.syncFn = func(string, string) {}
	run := func(_ tea.Model, cmd tea.Cmd) {
		drainCmd(m, cmd)
	}
	key := func(k string) {
		if k == "space" {
			run(m.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")}))
			return
		}
		run(m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}))
	}
	run(m, m.sumAuto())
	key("j") // News 1, archive suggested
	key("l")
	if v := ansi.Strip(m.View()); !m.actOn || !strings.Contains(v, "Take a step") || !strings.Contains(v, "Archive · suggested") {
		t.Fatalf("l opens the menu: on=%v\n%s", m.actOn, v)
	}
	if actItems[m.actSel].step != summary.Archive {
		t.Fatalf("the suggestion selected: %q", actItems[m.actSel].step)
	}
	key("j") // Todo
	key("esc")
	if m.actOn {
		t.Fatal("esc closes it")
	}
	if _, r := m.sumRowIn(m.selected()); r == nil || r.changed() {
		t.Fatalf("esc changes nothing: %+v", r)
	}
	key("l")
	run(m.Update(tea.KeyMsg{Type: tea.KeyEsc}))
	key("l")
	key("j") // Todo
	run(m.Update(tea.KeyMsg{Type: tea.KeyEnter}))
	if m.actOn {
		t.Fatal("enter closes it")
	}
	for i := range m.all {
		if m.all[i].Subject != "News 1" {
			continue
		}
		if _, r := m.sumRowIn(&m.all[i]); r == nil || r.acted == "" {
			t.Fatalf("enter takes the step: %+v", r)
		}
	}
}

func TestMailUIEmptyInboxSummaryView(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Summary:  config.Summary{Endpoint: "http://127.0.0.1:1/v1", Model: "m"},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	if err := os.MkdirAll(filepath.Join(root, "w", "INBOX", "cur"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := newMailModel(cfg)
	m.width, m.height = 110, 30
	m.sumWant = true
	m.reload()
	m.sumAuto()
	if v := ansi.Strip(m.View()); !m.sumOn() || !strings.Contains(v, "nothing to do") || !strings.Contains(v, "? keys") {
		t.Fatalf("an empty Inbox opens in the summary view: on=%v\n%s", m.sumOn(), v)
	}
}

// mailsync open: the TUI opens on the mail, being read (the Inbox's mail
// in the Inbox; other mail on its own).
func TestMailUIOpenOn(t *testing.T) {
	t.Setenv("MAILSYNC_NO_IMAGES", "1")
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@x.jp>\nSubject: First\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n\none\n")
	writeRaw(t, in, "new", "2,U=2", "Message-ID: <b@x>\nFrom: B <b@x.jp>\nSubject: Second\nDate: Tue, 01 Dec 2026 10:00:00 +0900\n\ntwo\n")
	arch := filepath.Join(root, "w", "archive")
	writeRaw(t, arch, "cur", "9:2,S", "Message-ID: <old@x>\nFrom: C <c@x.jp>\nSubject: Old one\nDate: Mon, 30 Nov 2026 10:00:00 +0900\n\nthe old body\n")

	m := newMailModel(cfg)
	m.width, m.height = 140, 20
	m.listView = true
	m.reload()
	m.openOn("b@x", "")
	if s := m.selected(); !m.reading || s == nil || s.ID != "b@x" || m.query != "" {
		t.Fatalf("inbox mail: reading=%v selected=%+v query=%q", m.reading, s, m.query)
	}

	m = newMailModel(cfg)
	m.width, m.height = 140, 20
	m.reload()
	m.openOn("old@x", filepath.Join(arch, "cur", "9:2,S"))
	s := m.selected()
	if !m.reading || s == nil || s.ID != "old@x" || s.Subject != "Old one" || s.Unread || !m.listView {
		t.Fatalf("other mail: reading=%v listView=%v selected=%+v", m.reading, m.listView, s)
	}
	if v := m.View(); !strings.Contains(v, "the old body") {
		t.Fatalf("the mail is shown:\n%s", v)
	}
}

func TestRenderScale(t *testing.T) {
	for _, c := range []struct {
		width, cellH int
		want         float64
	}{
		{1200, 24, 24.0 / 14},  // Retina, 10pt: as big as the terminal's text
		{800, 24, 800.0 / 600}, // narrow: 600 CSS pixels still fit
		{600, 13, 1},           // not Retina
		{300, 24, 1},           // never below 1
	} {
		if got := renderScale(c.width, c.cellH); got != c.want {
			t.Errorf("renderScale(%d, %d) = %v, want %v", c.width, c.cellH, got, c.want)
		}
	}
}

// a lists the HTML version first (as neomutt); O opens it in the browser,
// in the summary view too, attached images inlined.
func TestMailUIHTMLAttachment(t *testing.T) {
	t.Setenv("MAILSYNC_NO_IMAGES", "1")
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <h@x>\nFrom: Shop <s@x.jp>\nSubject: Sale\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n"+
		"MIME-Version: 1.0\nContent-Type: multipart/related; boundary=B\n\n--B\nContent-Type: text/html; charset=utf-8\n\n<p>Hi <img src=\"cid:logo\"></p>\n"+
		"--B\nContent-Type: image/png\nContent-Disposition: inline; filename=\"logo.png\"\nContent-ID: <logo>\nContent-Transfer-Encoding: base64\n\niVBORw0KGgo=\n--B--\n")
	m := newMailModel(cfg)
	m.width, m.height = 140, 20
	m.listView = true
	m.reload()
	var opened string
	m.openFn = func(p string) error { opened = p; return nil }
	m.key("a")
	if !m.attMode || len(m.atts) == 0 || m.atts[0].Type != "text/html" {
		t.Fatalf("a: the HTML first: %+v", m.atts)
	}
	m.attKey("a")
	m.listView = false // O works where o plans a step
	m.key("O")
	b, err := os.ReadFile(opened)
	if err != nil || !strings.Contains(string(b), "Hi ") || !strings.Contains(string(b), "data:image/png;base64,") {
		t.Fatalf("O opens the HTML, images inlined: %q %v", b, err)
	}
}

// The list beside a mail takes 15%; z shows the open mail alone.
func TestMailUIFocus(t *testing.T) {
	t.Setenv("MAILSYNC_NO_IMAGES", "1")
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@x.jp>\nSubject: First\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n\nthe first body\n")
	writeRaw(t, in, "new", "2,U=2", "Message-ID: <b@x>\nFrom: B <b@x.jp>\nSubject: Second\nDate: Tue, 01 Dec 2026 10:00:00 +0900\n\nthe second body\n")
	m := newMailModel(cfg)
	m.width, m.height = 160, 20
	m.listView = true
	m.reload()
	m.key("enter")
	if lw := m.listWidth(); lw != 24 {
		t.Fatalf("list width %d, want 15%% (24)", lw)
	}
	m.key("z")
	v := ansi.Strip(m.View())
	if !m.alone() || m.listWidth() != 0 || m.previewWidth() != 160 || strings.Contains(v, "│") || !strings.Contains(v, "the first body") {
		t.Fatalf("z: alone=%v lw=%d pw=%d\n%s", m.alone(), m.listWidth(), m.previewWidth(), v)
	}
	m.key("J") // the next mail, still alone
	if v := ansi.Strip(m.View()); !m.alone() || !strings.Contains(v, "the second body") {
		t.Fatalf("J alone:\n%s", v)
	}
	m.key("z")
	if m.alone() || m.listWidth() != 24 {
		t.Fatal("z again: beside the list")
	}
}

// A mail opened from the summary view: the list beside it is 15% too.
func TestMailUISummaryOpenQuarter(t *testing.T) {
	t.Setenv("MAILSYNC_NO_IMAGES", "1")
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	writeRaw(t, filepath.Join(root, "w", "INBOX"), "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@x.jp>\nSubject: First\n\nbody\n")
	m := newMailModel(cfg)
	m.width, m.height = 200, 20
	m.listView = false
	m.reload()
	m.reading = true
	if lw := m.listWidth(); lw != 30 {
		t.Fatalf("list width %d, want 15%% (30)", lw)
	}
}

// enter in the summary view opens the mail alone; in the list view beside it.
func TestMailUISummaryEnterAlone(t *testing.T) {
	t.Setenv("MAILSYNC_NO_IMAGES", "1")
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	writeRaw(t, filepath.Join(root, "w", "INBOX"), "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@x.jp>\nSubject: First\n\nbody\n")
	m := newMailModel(cfg)
	m.width, m.height = 160, 20
	m.listView = false
	m.sum = &sumState{done: true}
	m.reload()
	if !m.sumOn() {
		t.Skip("no summary view in this setup")
	}
	m.key("enter")
	if !m.reading || !m.alone() {
		t.Fatalf("summary enter: reading=%v alone=%v", m.reading, m.alone())
	}
	m.key("q")
	m.listView = true
	m.key("enter")
	if !m.reading || m.alone() {
		t.Fatalf("list enter: reading=%v alone=%v", m.reading, m.alone())
	}
}

// j/k move in the list and scroll an open mail; J/K scroll the preview
// and, in an open mail, go to the others.
func TestMailUIScrollKeys(t *testing.T) {
	t.Setenv("MAILSYNC_NO_IMAGES", "1")
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	for i := 1; i <= 3; i++ {
		writeRaw(t, filepath.Join(root, "w", "INBOX"), "new", fmt.Sprintf("%d,U=%d", i, i), fmt.Sprintf(
			"Message-ID: <%d@x>\nFrom: A <a@x.jp>\nSubject: S%d\nDate: Wed, 0%d Dec 2026 10:00:00 +0900\n\n%s", i, i, i, strings.Repeat("a line\n\n", 60)))
	}
	for _, c := range []struct {
		name        string
		open        bool
		cur, scroll int
		keys        string
		wantCur     int
		wantScroll  int
	}{
		{"list: j, k move", false, 0, 0, "j j k", 1, 0},
		{"list: J, K scroll the preview", false, 1, 0, "J J shift+down K", 1, 2},
		{"list: not above the top", false, 1, 0, "K shift+up", 1, 0},
		{"list: moving starts at the top", false, 0, 5, "j", 1, 0},
		{"open: j, k scroll", true, 1, 0, "j down ctrl+n k", 1, 2},
		{"open: not above the top", true, 1, 1, "k up ctrl+p", 1, 0},
		{"open: J, K go to the others, at their top", true, 1, 4, "J", 2, 0},
		{"open: K", true, 1, 4, "shift+up", 0, 0},
		{"open: the last mail stays, where it was", true, 2, 4, "J", 2, 4},
	} {
		m := newMailModel(cfg)
		m.width, m.height, m.listView = 160, 20, true
		m.syncFn = func(string, string) {}
		m.reload()
		if v := ansi.Strip(m.View()); !strings.Contains(v, "Scroll preview") {
			t.Fatalf("the footer does not tell:\n%s", v)
		}
		m.move(c.cur)
		m.reading, m.scroll = c.open, c.scroll
		for _, k := range strings.Fields(c.keys) {
			m.key(k)
			m.View()
		}
		if m.cur != c.wantCur || m.scroll != c.wantScroll || m.reading != c.open {
			t.Errorf("%s: mail %d line %d (open %v), want mail %d line %d", c.name, m.cur, m.scroll, m.reading, c.wantCur, c.wantScroll)
		}
	}
	m := newMailModel(cfg) // past the end: back at once
	m.width, m.height, m.listView = 160, 20, true
	m.reload()
	m.reading = true
	for range 500 {
		m.key("j")
	}
	m.View()
	end := m.scroll
	m.key("k")
	if m.View(); end >= 500 || m.scroll != end-1 {
		t.Fatalf("end %d, then %d", end, m.scroll)
	}
}

// tab and B move the keys into the sidebar; enter there opens the folder
// as a list wide enough for dates, no mail opened.
func TestMailUISidebar(t *testing.T) {
	t.Setenv("MAILSYNC_NO_IMAGES", "1")
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	writeRaw(t, filepath.Join(root, "w", "INBOX"), "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@x.jp>\nSubject: First\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n\nbody\n")
	m := newMailModel(cfg)
	m.width, m.height, m.listView = 160, 20, true
	m.reload()
	press := func(k string) {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		switch k {
		case "tab":
			msg = tea.KeyMsg{Type: tea.KeyTab}
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		}
		m.Update(msg)
	}
	press("B")
	if !m.sideOn || !m.sideActive() {
		t.Fatal("B shows the sidebar, the keys in it")
	}
	m.side = []sideEntry{{label: "Inbox"}, {label: "Sent", query: "folder:sent", total: 1}}
	press("tab")
	if m.sideActive() || !m.sideOn {
		t.Fatal("tab goes back to the list, the sidebar still shown")
	}
	press("enter") // a mail open: the folder's list replaces it
	press("tab")
	if v := ansi.Strip(m.View()); !m.sideActive() || !strings.Contains(v, "FOLDERS") {
		t.Fatalf("tab goes into the sidebar:\n%s", v)
	}
	press("j")
	press("enter")
	if m.query != "folder:sent" || m.reading || m.sideActive() {
		t.Fatalf("enter: query %q reading %v in sidebar %v", m.query, m.reading, m.sideActive())
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "Loading Sent…") || strings.Contains(v, "No mail here") {
		t.Fatalf("while it loads:\n%s", v)
	}
	it := m.all[0]
	it.folder = "sent"
	m.Update(mailFound{query: "folder:sent", results: []mailItem{it}, total: 1})
	v := ansi.Strip(m.View())
	if lw := m.listWidth(); lw != m.mainWidth()*45/100 || !strings.Contains(v, "12-02 A ") || strings.Contains(v, "Loading") {
		t.Fatalf("list width %d of %d:\n%s", lw, m.mainWidth(), v)
	}
	m.width, m.query, m.queryTitle = 200, "is:unread", "Unread" // over all folders: each row names its own
	if v := ansi.Strip(m.View()); !strings.Contains(v, "sent    12-02 A ") {
		t.Fatalf("folder and date:\n%s", v)
	}
	m.width, m.query, m.queryTitle = 160, "folder:sent", "Sent"
	press("enter") // the mail open: 15% again
	if lw := m.listWidth(); lw != 24 {
		t.Fatalf("open mail: list width %d", lw)
	}
	m.reading, m.width = false, 70 // too narrow for it
	press("tab")
	if m.sideActive() || !strings.Contains(m.flash, "80 columns") {
		t.Fatalf("narrow: %q", m.flash)
	}
}

// A folder's first page shows before its size is known; the pages go on
// from the rows read, so a file gone since does not make mail show twice.
func TestMailUIFolderPages(t *testing.T) {
	t.Setenv("MAILSYNC_NO_IMAGES", "1")
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")}}
	in := filepath.Join(root, "w", "INBOX")
	const n = pageSize + 20
	for i := range n {
		writeRaw(t, in, "cur", fmt.Sprintf("%d,U=%d:2,S", i, i+1), fmt.Sprintf(
			"Message-ID: <%d@x>\nFrom: A <a@x.jp>\nSubject: S%d\nDate: %s\n\nx\n", i, i, time.Unix(1764000000+int64(i)*60, 0).Format(time.RFC1123Z)))
	}
	x, err := index.Open(cfg.Index.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.Update(context.Background(), []index.Source{{Account: "w", Root: filepath.Join(root, "w")}}, nil); err != nil {
		t.Fatal(err)
	}
	x.Close()
	os.Remove(filepath.Join(in, "cur", fmt.Sprintf("%d,U=%d:2,S", n-1, n))) // the newest, gone since

	m := newMailModel(cfg)
	m.width, m.height, m.listView = 160, 20, true
	m.side = []sideEntry{{label: "Inbox"}, {label: "All Mail", query: "after:1970-01-01"}}
	_, cmd := m.Update(m.openSide(1)())
	if len(m.results) != pageSize-1 || !m.counting || !strings.Contains(ansi.Strip(m.View()), "more as you scroll") {
		t.Fatalf("first page: %d mails, counting %v", len(m.results), m.counting)
	}
	drainCmd(m, cmd)
	if m.counting || m.total != n {
		t.Fatalf("count: %d (counting %v), want %d", m.total, m.counting, n)
	}
	m.move(n)
	_, cmd = m.Update(nil) // near the end: the next page
	drainCmd(m, cmd)
	seen := map[string]bool{}
	for _, it := range m.results {
		if seen[it.ID] {
			t.Fatalf("%s twice", it.ID)
		}
		seen[it.ID] = true
	}
	if len(seen) != n-1 || m.moreCmd() != nil {
		t.Fatalf("%d mails, want %d", len(seen), n-1)
	}
}
