package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/drselump14/mailsync/internal/actlog"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/summary"
)

// fastSetup: an Inbox summed up (Lease: todo, Trip: read, News 1 and 2:
// archive), steps waiting an hour (u can take them back), SPAM and
// ARCHIVE folded. before runs first (e.g. to write a history).
func fastSetup(t *testing.T, before func(root string)) (*mailModel, string) {
	t.Helper()
	t.Setenv("MAILSYNC_NO_IMAGES", "1")
	wait, fold := undoWait, foldByDefault
	undoWait, foldByDefault = time.Hour, true
	t.Cleanup(func() { undoWait, foldByDefault = wait, fold })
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
	t.Cleanup(srv.Close)
	root := t.TempDir()
	if before != nil {
		before(root)
	}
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
	drainCmd(m, m.sumAuto())
	if m.sum == nil || !m.sum.done {
		t.Fatalf("no summary: %+v", m.sum)
	}
	return m, in
}

func subjects(its []mailItem) string {
	var out []string
	for _, it := range its {
		out = append(out, it.Subject)
	}
	return strings.Join(out, ",")
}

func inInbox(t *testing.T, in string) int {
	t.Helper()
	n := 0
	for _, sub := range []string{"new", "cur"} {
		es, _ := os.ReadDir(filepath.Join(in, sub))
		n += len(es)
	}
	return n
}

// 5 selects ARCHIVE's title, space folds it to one line (and shows it
// again), Y takes the group: out of the list at once, done in a while,
// u takes it back.
func TestSumFastGroupsFoldUndo(t *testing.T) {
	m, in := fastSetup(t, nil)
	v := ansi.Strip(m.View())
	for _, want := range []string{"✦ NEEDS YOU 2", "TODO   A                Asks you to sign", "READ   D                Shares photos.", "ARCHIVE 2 ", "News 2", "TODO 1", "READ 1"} {
		if !strings.Contains(v, want) {
			t.Fatalf("view lacks %q:\n%s", want, v)
		}
	}
	if !strings.Contains(v, "↳ Shares photos.") {
		t.Fatalf("no summary line under a mail not selected:\n%s", v)
	}
	m.key("5")
	v = ansi.Strip(m.View())
	if m.sumHead != summary.Archive || !strings.Contains(v, "▸ARCHIVE 2") || !strings.Contains(v, "take the 2 of ARCHIVE") {
		t.Fatalf("5: head=%q\n%s", m.sumHead, v)
	}
	m.key(" ")
	if v := ansi.Strip(m.View()); strings.Contains(v, "News 2") || !strings.Contains(v, "B · C") {
		t.Fatalf("space folds the group:\n%s", v)
	}
	m.key(" ")
	if v := ansi.Strip(m.View()); !strings.Contains(v, "News 2") {
		t.Fatalf("space shows the group again:\n%s", v)
	}
	m.key("Y")
	if m.pending == nil || subjects(m.items) != "Lease,Trip" || inInbox(t, in) != 4 || !strings.Contains(m.flash, "u: undo") {
		t.Fatalf("Y on ARCHIVE: pending=%v list=%s inbox=%d %q", m.pending != nil, subjects(m.items), inInbox(t, in), m.flash)
	}
	m.key("u")
	if m.pending != nil || len(m.items) != 4 || inInbox(t, in) != 4 || !strings.Contains(m.flash, "undone") {
		t.Fatalf("u: list=%s inbox=%d %q", subjects(m.items), inInbox(t, in), m.flash)
	}
	for _, r := range m.sum.rows {
		if r.acted != "" {
			t.Fatalf("u left %q done", r.subject)
		}
	}
	m.key("5")
	m.key("Y")
	drainCmd(m, func() tea.Msg { return pendTick{m.pending.gen} }) // the wait is over
	if m.pending != nil || subjects(m.all) != "Lease,Trip" || inInbox(t, in) != 2 || strings.Contains(m.flash, "u: undo") {
		t.Fatalf("done: list=%s inbox=%d %q", subjects(m.all), inInbox(t, in), m.flash)
	}
}

// A step waiting is done when the TUI is left.
func TestSumFastFlushOnQuit(t *testing.T) {
	m, in := fastSetup(t, nil)
	m.key("e") // Lease, archived in a while
	if m.pending == nil || inInbox(t, in) != 4 {
		t.Fatalf("e: pending=%v inbox=%d", m.pending != nil, inInbox(t, in))
	}
	m.runSync(m.flushPending())
	if inInbox(t, in) != 3 {
		t.Fatalf("left: inbox=%d", inInbox(t, in))
	}
}

// T: one mail at a time, alone, the summary first; s skips, q leaves.
func TestSumFastTriage(t *testing.T) {
	m, _ := fastSetup(t, nil)
	m.key("T")
	if !m.triage || !m.reading || !m.alone() || m.selected().Subject != "Lease" {
		t.Fatalf("T: triage=%v reading=%v alone=%v on %q", m.triage, m.reading, m.alone(), m.selected().Subject)
	}
	v := ansi.Strip(m.View())
	if !strings.Contains(v, "Triage · 1 of 4") || strings.Index(v, "Asks you to sign") > strings.Index(v, "Sign by Friday.") {
		t.Fatalf("triage view:\n%s", v)
	}
	m.key("s")
	if m.selected().Subject != "Trip" || !m.reading {
		t.Fatalf("s: on %q", m.selected().Subject)
	}
	m.key("q")
	if m.triage || m.reading {
		t.Fatal("q leaves triage")
	}
}

// A sender's step the last three times is suggested over the model's.
func TestSumFastUsual(t *testing.T) {
	m, _ := fastSetup(t, func(root string) {
		l := &actlog.Log{Path: filepath.Join(root, "actions.jsonl")}
		for i := 0; i < 3; i++ {
			l.Add(actlog.Event{Action: actlog.Archive, From: "a@x", Account: "w"})
		}
	})
	_, r := m.sumRowIn(&m.items[0])
	if r == nil || r.subject != "Lease" || r.suggested() != summary.Archive || r.line.Action != summary.Todo {
		t.Fatalf("Lease: %+v", r)
	}
	if l, _, _ := m.sumLabel(&m.items[0]); l != "↺arch" {
		t.Fatalf("label %q", l)
	}
}

// The overview is under the list and the preview, the width of both: the
// counts only on a short screen, nothing on a very short one; the view
// keeps its size.
func TestSumPanelBottom(t *testing.T) {
	m, _ := fastSetup(t, nil)
	m.sum.overview = "A lease to sign and some photos.\n\nNeeds you:\n- sign"
	for _, tc := range []struct {
		h         int
		has, hasN string
	}{{40, "NEEDS YOU 2", "- sign"}, {22, "NEEDS YOU 2", "- sign"}, {17, " 1 TODO ", "NEEDS YOU"}, {12, "ARCHIVE 2", "T go through"}} {
		for _, w := range []int{60, 90, 140} {
			m.width, m.height = w, tc.h
			v := ansi.Strip(m.View())
			ls := strings.Split(v, "\n")
			if len(ls) != tc.h || !strings.Contains(v, tc.has) || strings.Contains(v, tc.hasN) {
				t.Fatalf("%dx%d: %d lines, want %q and no %q:\n%s", w, tc.h, len(ls), tc.has, tc.hasN, v)
			}
			for _, l := range ls {
				if ansi.StringWidth(l) != w {
					t.Fatalf("%dx%d: a line %d wide: %q", w, tc.h, ansi.StringWidth(l), l)
				}
			}
			if tc.h > 12 && strings.Index(v, "A lease to sign and") < strings.Index(v, "ARCHIVE 2 ─") {
				t.Fatalf("%dx%d: the overview is not under the list:\n%s", w, tc.h, v)
			}
		}
	}
}

// No mail left: "Inbox zero" in the middle, no preview and no overview,
// also when the last mail was open.
func TestInboxZero(t *testing.T) {
	m, _ := fastSetup(t, nil)
	m.reading = true
	m.all = nil
	m.filter()
	for _, list := range []bool{false, true} {
		m.listView = list
		v := ansi.Strip(m.View())
		ls := strings.Split(v, "\n")
		at := -1
		for i, l := range ls {
			if ansi.StringWidth(l) != m.width {
				t.Fatalf("line %d is %d wide: %q", i, ansi.StringWidth(l), l)
			}
			if strings.Contains(l, "Inbox zero") {
				at = i
				if side := strings.Index(l, "Inbox zero"); side < 60 || side > 70 {
					t.Fatalf("not centred: %q", l)
				}
			}
		}
		if len(ls) != m.height || at < 12 || at > 16 || m.reading || strings.Contains(v, "│") || strings.Contains(v, "NEEDS YOU") {
			t.Fatalf("list view %v: at line %d\n%s", list, at, v)
		}
	}
}
