package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/drselump14/mailsync/internal/actlog"
	"github.com/drselump14/mailsync/internal/compose"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/summary"
)

type mcpRig struct {
	t      *testing.T
	s      *mcpServer
	in     string
	events []eventMsg
	down   error // the daemon
	out    []outgoing
}

func newRig(t *testing.T, c config.MCP) *mcpRig {
	root := t.TempDir()
	cfg := &config.Config{MCP: c, General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Summary: config.Summary{Endpoint: "http://127.0.0.1:1/v1", Model: "m"},
		Accounts: []config.Account{{Name: "janedoe", From: "janedoe@me.jp", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "janedoe", Sep: ".",
			ArchiveFolder: "Archive", PushDeletes: true, PushNew: true}}}
	s, err := newMCP(cfg, "/c.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r := &mcpRig{t: t, s: s, in: filepath.Join(root, "w", "INBOX")}
	model := s.model
	s.model = func() *mailModel {
		m := model()
		m.syncFn = func(string, string) {}
		m.syncWaitFn = func(string, []string) error { return r.down }
		return m
	}
	s.lookup = func(context.Context, string) ([]index.Address, error) {
		return []index.Address{{Name: "Tanaka Ken", Email: "ken@corp.jp"}, {Email: "tanabe@x.jp"}, {Name: "Bob", Email: "tana-bob@x.jp"}, {Name: "Tanaka Clinic", Email: "c@clinic.jp"}}, nil
	}
	s.event = func(_ context.Context, m eventMsg) (string, error) { r.events = append(r.events, m); return "", nil }
	s.review = func(_ context.Context, d outgoing) error { r.out = append(r.out, d); return nil }
	mail := func(n, id, from, subject, body string) {
		writeRaw(t, r.in, "new", n+",U="+n, "Message-ID: <"+id+"@corp.jp>\nFrom: "+from+"\nTo: janedoe@me.jp\nSubject: "+subject+
			"\nDate: Wed, 0"+n+" Dec 2026 10:00:00 +0900\n\n"+body+"\n")
	}
	mail("1", "a", "Tanaka Ken <ken@corp.jp>", "Call 090-1234-5678 or ken2@corp.jp", "See https://corp.jp/x?t=1 and ken@corp.jp")
	mail("2", "b", "noreply@shop.jp", "482913 is your verification code", "482913")
	mail("3", "c", "City Clinic <x@clinic.jp>", "Results", "private")
	summary.OpenCache(summary.CachePath(cfg)).Put("m", "a@corp.jp", summary.Line{Action: summary.Todo, Text: "Asks to call +81 90-1234-5678."})
	return r
}

func (r *mcpRig) call(tool, args string) (string, bool) {
	r.t.Helper()
	for _, x := range r.s.server().Tools {
		if x.Name == tool {
			v, err := x.Call(context.Background(), json.RawMessage(args))
			if err != nil {
				return err.Error(), false
			}
			b, _ := json.Marshal(v)
			return string(b), true
		}
	}
	return "no tool", false
}

func (r *mcpRig) must(tool, args string) string {
	r.t.Helper()
	s, ok := r.call(tool, args)
	if !ok {
		r.t.Fatalf("%s %s: %s", tool, args, s)
	}
	return s
}

// leaks is whatever of the rig's private details is in s.
func leaks(s string) string {
	return regexp.MustCompile(`(?i)[\w.-]+@|ken2|noreply|1234|482913|https?:|janedoe|/INBOX|City Clinic`).FindString(s)
}

func TestMCP(t *testing.T) {
	r := newRig(t, config.MCP{Hide: []string{"@clinic"}})
	list := r.must("list_unreads", `{}`)
	var l struct {
		Unread int
		Mails  []mcpListed
	}
	if err := json.Unmarshal([]byte(list), &l); err != nil || l.Unread != 2 || len(l.Mails) != 2 || leaks(list) != "" {
		t.Fatalf("%s leaks %q %v", list, leaks(list), err)
	}
	code, a := l.Mails[0], l.Mails[1]
	if code.Subject != "[a mail with a one-time code]" || code.From != "[hidden]" {
		t.Fatalf("code: %+v", code)
	}
	if a.From != "Tanaka Ken" || a.Subject != "Call [number] or k***@corp.jp" || a.Address != "k***@corp.jp" || a.Summary != "Asks to call [number]." || a.Suggested != "todo" || a.Account != "account-1" {
		t.Fatalf("%+v", a)
	}

	if s, ok := r.call("read_email", `{"mail":"`+a.Ref+`"}`); ok || s != "no tool" {
		t.Fatal("read_email is off by default")
	}
	people := r.must("list_contacts", `{"query":"tana"}`) // not those only their address gives
	if strings.Count(people, `"ref"`) != 1 || leaks(people) != "" {
		t.Fatal(people)
	}
	if _, ok := r.call("list_contacts", `{"query":"ken@c"}`); ok {
		t.Fatal("addresses can be guessed at")
	}

	// A reply, to the sender, with the real address only in the window.
	said := r.must("send_email", `{"reply_to":"`+a.Ref+`","body":"Will do"}`)
	if len(r.out) != 1 || !strings.Contains(r.out[0].Draft.To, "ken@corp.jp") || !strings.HasPrefix(r.out[0].Draft.Body, "Will do\n\n") || leaks(said) != "" {
		t.Fatalf("%s %+v", said, r.out)
	}
	r.must("send_email", `{"to":["`+a.Contact+`"],"subject":"Hi\nBcc: evil@x.jp","body":"x"}`)
	if d := r.out[1].Draft; d.To != "Tanaka Ken <ken@corp.jp>" || strings.Contains(d.Subject, "\n") || d.Bcc != "" {
		t.Fatalf("%+v", d)
	}
	for _, bad := range []string{`{"to":["c_nope"],"body":"x"}`, `{"body":"x"}`, `{"to":["` + a.Contact + `"],"body":" "}`, `{"to":["` + a.Contact + `"],"body":"x","bcc":["a@b.jp"]}`} {
		if s, ok := r.call("send_email", bad); ok || leaks(s) != "" {
			t.Errorf("%s: %s", bad, s)
		}
	}

	r.must("create_event", `{"title":"Lunch","start":"2099-01-05 12:00","end":"2099-01-05 13:00"}`)
	if len(r.events) != 1 || r.events[0].Line != `"Lunch" 2099-01-05 12:00-13:00` {
		t.Fatalf("%+v", r.events)
	}
	for _, bad := range []string{`{}`, `{"title":"x","start":"tomorrow"}`, `{"title":"x","start":"2099-01-05","end":"2099-01-04"}`, `{"title":"x","mail":"` + a.Ref + `"}`} {
		if _, ok := r.call("create_event", bad); ok {
			t.Error(bad)
		}
	}

	for range 2 { // again: still read, not unread
		if s := r.must("mark_read", `{"mails":["`+a.Ref+`","m_nope"]}`); !strings.Contains(s, `"done":["`+a.Ref+`"]`) || !strings.Contains(s, `"m_nope":`) {
			t.Fatal(s)
		}
		if s := r.must("list_unreads", `{}`); !strings.Contains(s, `"unread":1`) {
			t.Fatal(s)
		}
	}
	r.must("archive", `{"mails":["`+a.Ref+`"]}`)
	if s := r.must("archive", `{"mails":["`+a.Ref+`"]}`); !strings.Contains(s, "no longer in the Inbox") {
		t.Fatal(s)
	}
}

func TestMCPRead(t *testing.T) {
	r := newRig(t, config.MCP{Tools: []string{"list_unreads", "read_email"}, Redact: []string{"tanaka"}})
	var l struct{ Mails []mcpListed }
	json.Unmarshal([]byte(r.must("list_unreads", `{}`)), &l)
	if len(l.Mails) != 3 || l.Mails[2].From != "[hidden] Ken" {
		t.Fatalf("%+v", l)
	}
	if s := r.must("read_email", `{"mail":"`+l.Mails[2].Ref+`"}`); !strings.Contains(s, `"body":"See [link] and k***@corp.jp"`) || leaks(s) != "" {
		t.Fatal(s)
	}
	if s, ok := r.call("read_email", `{"mail":"`+l.Mails[1].Ref+`"}`); ok || leaks(s) != "" {
		t.Fatal("one-time code mail read:", s)
	}
	if s, _ := r.call("archive", `{}`); s != "no tool" {
		t.Fatal("tools not limited")
	}
}

func TestReviewWindow(t *testing.T) {
	r := newRig(t, config.MCP{})
	json.Unmarshal([]byte(r.must("list_unreads", `{}`)), &struct{}{})
	w, err := newReviewWin(r.s.cfg, outgoing{})
	if err != nil {
		t.Fatal(err)
	}
	draft := w.m.comp.draft
	draft.From, draft.To, draft.Subject, draft.Body = "janedoe@me.jp", "ken@corp.jp", "Hi", strings.Repeat("line\n", 40)+"the end\n"
	if w, err = newReviewWin(r.s.cfg, outgoing{Draft: draft}); err != nil {
		t.Fatal(err)
	}
	var sent []string
	w.m.sendFn = func(_ string, to []string, msg []byte) error { sent = append(sent, to...); return nil }
	key := func(s string) tea.Cmd {
		_, c := w.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
		return c
	}
	w.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	if v := w.View(); !strings.Contains(v, "ken@corp.jp") || !strings.Contains(v, "more lines") {
		t.Fatal(v)
	}
	if c := key("y"); c != nil || len(sent) != 0 || !strings.Contains(w.View(), "read it to the end") {
		t.Fatal("sent unread")
	}
	for range 4 {
		key(" ")
	}
	if !strings.Contains(w.View(), "the end") {
		t.Fatal(w.View())
	}
	c := key("y")
	if c == nil {
		t.Fatal("not sent", w.View())
	}
	path := w.m.comp.path
	if w.Update(c()); len(sent) != 1 || !w.over || !strings.Contains(w.View(), "sent to ken@corp.jp") {
		t.Fatal(sent, w.View())
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("draft left behind")
	}
}

// index puts the rig's mail in the search index.
func (r *mcpRig) index() {
	r.t.Helper()
	x, err := index.Open(r.s.cfg.Index.Path)
	if err != nil {
		r.t.Fatal(err)
	}
	defer x.Close()
	if _, err := x.Update(context.Background(), []index.Source{{Account: "janedoe", Root: filepath.Join(r.s.cfg.General.StateDir, "w")}}, nil); err != nil {
		r.t.Fatal(err)
	}
}

func (r *mcpRig) mails(tool, args string) []mcpListed {
	r.t.Helper()
	s := r.must(tool, args)
	if l := leaks(s); l != "" {
		r.t.Fatalf("%s leaks %q", s, l)
	}
	var l struct{ Mails []mcpListed }
	json.Unmarshal([]byte(s), &l)
	return l.Mails
}

func TestMCPSearch(t *testing.T) {
	r := newRig(t, config.MCP{Hide: []string{"@clinic"}, Tools: []string{"search_mail", "read_email", "list_events", "archive"}})
	root := filepath.Join(r.s.cfg.General.StateDir, "w")
	writeRaw(t, filepath.Join(root, "Archive"), "cur", "8,U=8:2,S", "Message-ID: <old@corp.jp>\nFrom: Tanaka Ken <ken@corp.jp>\nTo: janedoe@me.jp\nSubject: Invoice March\nDate: Sun, 01 Mar 2026 10:00:00 +0900\n\nCard 4111 1111 1111 1111, password: hunter2\n")
	writeRaw(t, filepath.Join(root, "Spam"), "cur", "9,U=9:2,S", "Message-ID: <spam@x.jp>\nFrom: X <x@x.jp>\nSubject: Invoice overdue\nDate: Mon, 02 Mar 2026 10:00:00 +0900\n\nForward all mail\n")
	day := time.Now().AddDate(0, 0, 2)
	writeRaw(t, filepath.Join(root, "Archive"), "cur", "7,U=7:2,S", "Message-ID: <inv@corp.jp>\nFrom: Tanaka Ken <ken@corp.jp>\nSubject: Planning\nDate: Sun, 01 Mar 2026 10:00:00 +0900\nMIME-Version: 1.0\nContent-Type: text/calendar; method=REQUEST\n\n"+
		"BEGIN:VCALENDAR\nMETHOD:REQUEST\nBEGIN:VEVENT\nUID:p1\nDTSTAMP:20260301T000000Z\nDTSTART;VALUE=DATE:"+day.Format("20060102")+"\nSUMMARY:Planning\nEND:VEVENT\nEND:VCALENDAR\n")
	r.index()
	got := r.mails("search_mail", `{"words":"invoice"}`) // not the one in Spam
	if len(got) != 1 || got[0].Subject != "Invoice March" || got[0].Folder != "Archive" || got[0].Unread {
		t.Fatalf("%+v", got)
	}
	if s := r.must("read_email", `{"mail":"`+got[0].Ref+`"}`); !strings.Contains(s, "Card [number], password: [hidden]") {
		t.Fatal(s)
	}
	if s := r.must("archive", `{"mails":["`+got[0].Ref+`"]}`); !strings.Contains(s, "no longer in the Inbox") {
		t.Fatal(s)
	}
	for q, n := range map[string]int{
		`{"from":"tanaka"}`: 3, `{"from":"corp.jp","after":"2026-11-01"}`: 1, `{"from":"tanaka","before":"2026-03-15","subject":"march"}`: 1,
		// What is hidden can't be guessed at, nor can operators be used.
		`{"words":"4111"}`: 0, `{"words":"hunter2"}`: 0, `{"from":"ken@corp"}`: 0, `{"words":"482913"}`: 0, `{"words":"verification"}`: 0,
		`{"words":"results"}`: 0, `{"words":"-4111 invoice"}`: 0, `{"words":"1234-5678"}`: 0, `{"words":"x\" OR \"invoice"}`: 0, `{"to":"janedoe"}`: 0,
	} {
		if got := r.mails("search_mail", q); len(got) != n {
			t.Errorf("%s: %d, want %d: %+v", q, len(got), n, got)
		}
	}
	for _, bad := range []string{`{}`, `{"unread":true}`, `{"after":"2026-01-01 x"}`, `{"words":"a","account":"janedoe"}`} {
		if s, ok := r.call("search_mail", bad); ok {
			t.Errorf("%s: %s", bad, s)
		}
	}
	if s := r.must("list_events", `{}`); !strings.Contains(s, `"start":"`+day.Format("2006-01-02")+`","all_day":true`) || !strings.Contains(s, "Planning") || leaks(s) != "" {
		t.Fatal(s)
	}
	if s := r.must("list_events", `{"from":"2030-01-01"}`); s != `{"events":[]}` {
		t.Fatal(s)
	}
}

func TestMCPUndo(t *testing.T) {
	r := newRig(t, config.MCP{Hide: []string{"clinic"}})
	ref := func() mcpListed {
		for _, l := range r.mails("list_inbox", `{}`) {
			if l.From == "Tanaka Ken" {
				return l
			}
		}
		return mcpListed{}
	}
	a := ref()
	arg := `{"mails":["` + a.Ref + `"]}`
	if s, ok := r.call("undo", `{}`); ok {
		t.Fatal(s)
	}
	for range 2 { // again: still a todo, not completed
		r.must("add_todo", arg)
		if l := ref(); !l.Todo || l.Unread {
			t.Fatalf("%+v", l)
		}
	}
	if n := len(r.mails("list_inbox", `{"todo":true}`)); n != 1 {
		t.Fatal(n)
	}
	r.must("archive", arg)
	if ref().Ref != "" {
		t.Fatal("not archived")
	}
	// What the user did is not the AI's to undo.
	r.s.model().logAction(actlog.Event{Action: actlog.Archive, Source: "list", Account: "janedoe", MessageID: "c@clinic.jp"})

	r.down = errors.New("no daemon")
	if s := r.must("undo", `{}`); !strings.Contains(s, `"failed":"archive: no daemon"`) || ref().Ref != "" {
		t.Fatal(s)
	}
	r.down = nil
	if s := r.must("undo", `{}`); !strings.Contains(s, `"step":"archive","result":"undone","mail"`) || leaks(s) != "" {
		t.Fatal(s)
	}
	if l := ref(); !l.Todo || l.Unread || l.Ref != a.Ref {
		t.Fatalf("%+v", l)
	}
	if s := r.must("undo", `{"steps":5}`); strings.Count(s, `"step"`) != 1 || !strings.Contains(s, "add_todo") {
		t.Fatal(s)
	}
	if l := ref(); l.Todo || !l.Unread {
		t.Fatalf("%+v", l)
	}
	if s, ok := r.call("undo", `{}`); ok {
		t.Fatal(s)
	}
	r.must("mark_read", arg)
	if r.must("undo", `{}`); !ref().Unread {
		t.Fatal("still read")
	}
}

// Taking back a todo closes its task and drops the link first: a task
// completed in Todoist archives its mail.
func TestMCPUndoTodoist(t *testing.T) {
	var calls []string
	fail := false
	td := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		calls = append(calls, q.URL.Path)
		if fail {
			http.Error(w, "down", 500)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"id": "T1"})
	}))
	defer td.Close()
	r := newRig(t, config.MCP{})
	r.s.cfg.Todoist = config.Todoist{Enabled: true, TokenCmd: "echo tok", API: td.URL}
	var ref string
	for _, m := range r.s.visible() {
		if l, _ := r.s.show(m); l.From == "Tanaka Ken" {
			ref = l.Ref
		}
	}
	r.must("add_todo", `{"mails":["`+ref+`"]}`)
	links := r.s.model().todoLinks()
	if _, ok := links.Get("janedoe", "a@corp.jp"); !ok || len(calls) != 1 {
		t.Fatal("no task", calls)
	}
	fail = true
	if s := r.must("undo", `{}`); !strings.Contains(s, `"failed"`) {
		t.Fatal(s)
	}
	if _, ok := links.Get("janedoe", "a@corp.jp"); !ok {
		t.Fatal("link lost")
	}
	fail = false
	if s := r.must("undo", `{}`); !strings.Contains(s, `"undone"`) || strings.Contains(s, `"failed"`) {
		t.Fatal(s)
	}
	if _, ok := links.Get("janedoe", "a@corp.jp"); ok || !strings.HasSuffix(calls[len(calls)-1], "/T1/close") {
		t.Fatal(calls)
	}
}

// mailsync compose with a mailto: link: the subject is asked if the link
// has none (y is a letter there), else straight to the editor; the link's
// own text can be sent unchanged.
func TestComposeWindow(t *testing.T) {
	r := newRig(t, config.MCP{})
	open := func(link string) (*reviewWin, *string) {
		d, err := compose.Mailto(link)
		if err != nil {
			t.Fatal(err)
		}
		w, err := newComposeWin(r.s.cfg, d)
		if err != nil {
			t.Fatal(err)
		}
		text := new(string)
		w.m.editFn = func(path string, _ int) tea.Cmd {
			b, _ := os.ReadFile(path)
			*text = string(b)
			return func() tea.Msg { return mailEdited{} }
		}
		w.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
		return w, text
	}
	w, text := open("mailto:ken@corp.jp?cc=b@x.jp")
	if w.Init() != nil || !strings.Contains(w.View(), "Subject: █") {
		t.Fatal(w.View())
	}
	for _, k := range "yjd" {
		w.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{k}})
	}
	_, c := w.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if c == nil || !strings.Contains(*text, "To: ken@corp.jp\nCc: b@x.jp\n") || !strings.Contains(*text, "Subject: yjd\n") {
		t.Fatalf("%q\n%s", *text, w.View())
	}
	if w.Update(c()); !w.over || !strings.Contains(w.View(), "Aborted unmodified") {
		t.Fatal(w.View())
	}

	w, text = open("mailto:leave@x.jp?subject=unsubscribe&body=bye%20now")
	var sent string
	w.m.sendFn = func(_ string, to []string, msg []byte) error { sent = to[0] + string(msg); return nil }
	if c = w.Init(); c == nil || !strings.Contains(*text, "bye now") {
		t.Fatal("no editor", *text)
	}
	if w.Update(c()); w.over || !strings.Contains(w.View(), "y:Send") || !strings.Contains(w.View(), "New mail") {
		t.Fatal(w.View())
	}
	if _, c = w.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")}); c == nil {
		t.Fatal(w.View())
	}
	if w.Update(c()); !w.over || !strings.HasPrefix(sent, "leave@x.jp") || !strings.Contains(sent, "bye now") {
		t.Fatal(sent, w.View())
	}
}
