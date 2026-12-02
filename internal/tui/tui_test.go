package tui

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/drselump14/mailsync/internal/ctl"
)

var ansi = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func plain(s string) string { return ansi.ReplaceAllString(s, "") }

func TestFraction(t *testing.T) {
	for _, tc := range []struct {
		p    *ctl.Progress
		want float64
	}{
		{nil, 0},
		{&ctl.Progress{Phase: "listing"}, 0},
		{&ctl.Progress{FolderIndex: 1, FolderCount: 4}, 0},
		{&ctl.Progress{FolderIndex: 3, FolderCount: 4}, 0.5},
		{&ctl.Progress{FolderIndex: 2, FolderCount: 2, Done: 50, Total: 100}, 0.75},
	} {
		if got := Fraction(tc.p); got != tc.want {
			t.Errorf("Fraction(%+v) = %v, want %v", tc.p, got, tc.want)
		}
	}
}

func fixture() Model {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	m := New("/nonexistent")
	m.now = func() time.Time { return now }
	m.width, m.height = 120, 20
	m.status = []ctl.Status{
		{Account: "work", State: "syncing", Started: now.Add(-7 * time.Second),
			Progress: &ctl.Progress{Phase: "downloading", Mode: "incremental", Folder: "INBOX", FolderIndex: 2, FolderCount: 4, Done: 10, Total: 40}},
		{Account: "home", State: "idle", LastSync: now.Add(-90 * time.Second), NextSync: now.Add(3 * time.Minute),
			LastResult: "3 folders, +2 new", Watching: []string{"INBOX"}},
		{Account: "old", State: "needs-reauth", LastError: "authentication failed"},
	}
	m.events = []ctl.Event{{Seq: 1, Time: now, Level: "INFO", Account: "home", Msg: "sync ok"},
		{Seq: 2, Time: now, Level: "ERROR", Account: "old", Msg: "auth failed"}}
	return m
}

func TestView(t *testing.T) {
	v := plain(fixture().View())
	for _, want := range []string{
		"● daemon", "work", "syncing", "31%", "2/4 INBOX · downloading 10/40 [incremental]", "7s",
		"home", "idle", "last 1m30s ago · next in 3m00s", "✓ 3 folders, +2 new",
		"needs-reauth", "✗ authentication failed",
		"10:00:00 home sync ok", "10:00:00 old auth failed", "s sync",
	} {
		if !strings.Contains(v, want) {
			t.Errorf("view missing %q:\n%s", want, v)
		}
	}
	// account columns line up whether or not the row is selected
	var stateCols []int
	for _, l := range strings.Split(v, "\n") {
		for _, st := range []string{"syncing", "idle", "needs-reauth"} {
			if i := strings.Index(l, st); i > 0 && (strings.HasPrefix(l, "▶") || strings.HasPrefix(l, "  ")) && !strings.HasPrefix(l, "    ") {
				col := len([]rune(l[:i]))
				if st == "syncing" {
					col -= 2 // spinner + space precede the word
				}
				stateCols = append(stateCols, col)
				break
			}
		}
	}
	if len(stateCols) != 3 || stateCols[0] != stateCols[1] || stateCols[1] != stateCols[2] {
		t.Errorf("state columns misaligned: %v\n%s", stateCols, v)
	}
	for _, l := range strings.Split(v, "\n") {
		if w := len([]rune(l)); w > 120 {
			t.Errorf("line wider than terminal (%d): %q", w, l)
		}
	}
}

func TestKeysAndDisconnected(t *testing.T) {
	m := fixture()
	m2, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m2.(Model).selected() != "home" {
		t.Fatal("down did not select next account")
	}
	if _, cmd := m2.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")}); cmd == nil {
		t.Fatal("s produced no command")
	}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	if cmd == nil || cmd() != tea.Quit() {
		t.Fatal("q did not quit")
	}
	// action against a dead socket reports an error flash
	m3, cmd := m2.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	m4, _ := m3.Update(cmd())
	if f := m4.(Model); !f.flashErr || !strings.Contains(f.flash, "sync home") {
		t.Fatalf("flash = %q", f.flash)
	}
	m5, _ := m.Update(pollMsg{err: errors.New("connect: no such file")})
	if v := plain(m5.(Model).View()); !strings.Contains(v, "daemon not running") || strings.Contains(v, "work") {
		t.Fatalf("disconnected view:\n%s", v)
	}
}
