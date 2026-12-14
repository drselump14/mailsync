package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/drselump14/mailsync/internal/actlog"
	"github.com/drselump14/mailsync/internal/config"
)

func TestCalendarEvent(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{Calendar: config.Calendar{Run: "here"}, General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: Aiko <a@x.jp>\nSubject: Plan\nDate: Wed, 02 Dec 2026 10:00:00 +0900\nContent-Type: text/calendar\n\n"+
		"BEGIN:VCALENDAR\nMETHOD:REQUEST\nBEGIN:VEVENT\nUID:1\nSUMMARY:Planning\nDTSTART;VALUE=DATE:20990105\nEND:VEVENT\nEND:VCALENDAR\n")
	writeRaw(t, in, "new", "2,U=2", "Message-ID: <b@x>\nFrom: B <b@x.jp>\nSubject: Other\nDate: Tue, 01 Dec 2026 10:00:00 +0900\n\nbody\n")
	var added, dry []string
	model := func() *mailModel {
		m := newMailModel(cfg)
		m.listView = true
		m.syncFn = func(string, string) {}
		m.calFn = func(_ context.Context, line string, d bool) (string, string, error) {
			if d {
				dry = append(dry, line)
				if strings.Contains(line, " /w") {
					return "", "warning: unknown calendar 'w', using home", nil
				}
				return "Planning · Mon · /home · :: Mail", "", nil
			}
			added = append(added, line)
			return "Planning · Mon · /home · :: Mail", "", nil
		}
		m.reload()
		m.move(m.itemIndex("a@x") - m.cur)
		return m
	}
	press := func(m *mailModel, k tea.KeyMsg) { _, c := m.Update(k); drive(m, c) }
	runes := func(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

	m := model()
	press(m, runes("E"))
	if m.cal == nil || len(added) != 0 || len(dry) != 2 {
		t.Fatalf("asked: %+v added %v dry %v flash %q", m.cal, added, dry, m.flash)
	}
	if want := `"Planning" 2099-01-05 :: Mail: Plan (Aiko)`; m.cal.line != want {
		t.Fatalf("line %q, want %q", m.cal.line, want)
	}
	if !strings.Contains(m.View(), "Add to the calendar?") {
		t.Fatal("no box")
	}
	press(m, runes("j")) // neither answers nor moves
	if m.cal == nil {
		t.Fatal("j closed the box")
	}
	press(m, runes("e")) // the cursor is before the notes
	press(m, runes(" 9:00"))
	press(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.cal == nil || m.cal.editing || m.cal.line != `"Planning" 2099-01-05 9:00 :: Mail: Plan (Aiko)` {
		t.Fatalf("edited: %+v", m.cal)
	}
	press(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.cal != nil || len(added) != 0 {
		t.Fatal("esc cancels")
	}

	// Moved on while the mail was read: no box.
	_, c := m.Update(runes("E"))
	m.move(m.itemIndex("b@x") - m.cur)
	drive(m, c)
	if m.cal != nil || !strings.Contains(m.flash, "event found") {
		t.Fatalf("moved on: %+v %q", m.cal, m.flash)
	}

	if err := actOn(model(), "event", "a@x"); err != nil || len(added) != 1 {
		t.Fatal(err, added)
	}
	if ev, _ := actlog.Load(filepath.Join(root, "actions.jsonl")); len(ev) != 1 || ev[0].Action != actlog.Calendar {
		t.Fatalf("history: %+v", ev)
	}
}

func TestEventPlugin(t *testing.T) {
	root := t.TempDir()
	out := filepath.Join(root, "got")
	cfg := &config.Config{Path: "/c.yaml", General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Calendar: config.Calendar{Run: `cat > "` + out + `"; echo "$MAILSYNC_ACCOUNT $MAILSYNC_CONFIG $MAILSYNC_EVENT_LINE" > "` + out + `.env"; echo working; echo noted`},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	writeRaw(t, filepath.Join(root, "w", "INBOX"), "new", "1,U=1", "Message-ID: <a@x>\nFrom: Aiko <a@x.jp>\nSubject: Plan\nContent-Type: text/calendar\n\n"+
		"BEGIN:VCALENDAR\nMETHOD:REQUEST\nBEGIN:VEVENT\nUID:1\nSUMMARY:It's $(touch "+root+"/pwned)\nDTSTART;VALUE=DATE:20990105\nEND:VEVENT\nEND:VCALENDAR\n")
	m := newMailModel(cfg)
	m.listView = true
	m.calFn = func(context.Context, string, bool) (string, string, error) {
		t.Error("qkal is the built-in plugin's")
		return "", "", nil
	}
	m.reload()
	run := func() { drive(m, m.calStart()) }
	run()
	if m.cal != nil || m.flash != "noted" || m.flashErr {
		t.Fatalf("flash %q cal %+v", m.flash, m.cal)
	}
	b, _ := os.ReadFile(out)
	var msg eventMsg
	if err := json.Unmarshal(b, &msg); err != nil || msg.Start != "2099-01-05" || !msg.AllDay || msg.Mail.MessageID != "a@x" || msg.Mail.Account != "w" {
		t.Fatalf("%s %v", b, err)
	}
	if b, _ := os.ReadFile(out + ".env"); !strings.HasPrefix(string(b), `w /c.yaml "It's $(touch`) {
		t.Fatalf("env %q", b)
	}
	if _, err := os.Stat(filepath.Join(root, "pwned")); err == nil {
		t.Fatal("the mail's text was run")
	}
	cfg.Calendar.Run = "echo error: no luck >&2; exit 3"
	if run(); !m.flashErr || m.flash != "calendar: plugin: no luck" {
		t.Fatalf("failure: %q", m.flash)
	}
}

func TestWithCalendar(t *testing.T) {
	for _, c := range [][4]string{
		{`"a" 2026-12-21 /w @ "x" :: n /w`, "w", "home", `"a" 2026-12-21 /home @ "x" :: n /w`},
		{`"a" 2026-12-21 /w :: n`, "w", "", `"a" 2026-12-21 :: n`},
		{`"a /w b" 2026-12-21 /w @ "q /w" :: n :: m`, "w", "", `"a /w b" 2026-12-21 @ "q /w" :: n :: m`},
		{`"a :: b" 2026-12-21 /w`, "w", "home", `"a :: b" 2026-12-21 /home`},
	} {
		if got := withCalendar(c[0], c[1], c[2]); got != c[3] {
			t.Errorf("%s\n got %s\nwant %s", c[0], got, c[3])
		}
	}
}

func TestScreenArgs(t *testing.T) {
	msg := eventMsg{Line: `"P" 2099-01-05 /w @ "x" :: n`, Mail: eventMail{Account: "w"}}
	if got, want := screenArgs(msg, "", true), []string{"add", "--fit", "--text", `"P" 2099-01-05 @ "x" :: n`, "--cal", "w"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	msg.Warnings = []string{"a", "b"}
	if got, want := screenArgs(msg, "home", false), []string{"add", "--text", `"P" 2099-01-05 @ "x" :: n`, "--cal", "home", "--status", "check: a · b"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}
