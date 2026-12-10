package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/inbox"
)

func TestFolderKind(t *testing.T) {
	for f, want := range map[string]string{
		"INBOX": kindInbox, "[Gmail]/Sent Mail": kindSent, "sent": kindSent, "Sent Messages": kindSent,
		"Drafts": kindDrafts, "[Gmail].Trash": kindTrash, "Deleted Messages": kindTrash, "Junk": kindSpam,
		"[Gmail]/Spam": kindSpam, "archive": kindAll, "all": kindAll, "flagged": kindStarred,
		// Gmail in Japanese, as the server spells it
		"[Gmail].&kAFP4W4IMH8w4TD8MOs-": kindSent, "[Gmail].&MFkweTBmMG4w4TD8MOs-": kindAll,
		"[Gmail].&MLkwvzD8TtgwTQ-": kindStarred, "[Gmail].&kc2JgQ-": kindOther, "ciof.ivi": kindOther,
	} {
		if got := folderKind(f); got != want {
			t.Errorf("folderKind(%q) = %q, want %q", f, got, want)
		}
	}
}

// Keys that make no sense for the selected mail's folder do nothing, say
// why, and are left out of the footer; ? shows every key, those dimmed.
func TestMailUIKeysByFolder(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@x>\nSubject: One\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n\none\n")
	sent := filepath.Join(root, "w", "Sent")
	writeRaw(t, sent, "cur", "2,U=2:2,S", "Message-ID: <s@x>\nFrom: Me <me@x>\nSubject: Mine\nDate: Wed, 02 Dec 2026 11:00:00 +0900\n\nhi\n")
	m := newMailModel(cfg)
	m.width, m.height = 200, 30
	m.reload()
	var pushed []string
	m.syncFn = func(a, f string) { pushed = append(pushed, a+"/"+f) }
	foot := func() string {
		m.flash = ""
		lines := strings.Split(ansi.Strip(m.View()), "\n")
		return lines[len(lines)-2] + "\n" + lines[len(lines)-1] // the footer's two lines
	}
	f := foot()
	if !strings.Contains(f, " ?  Keys") || !strings.Contains(f, "Archive") || !strings.Contains(f, "Reply") {
		t.Errorf("the footer shows the keys, then the help key: %s", f)
	}
	if w := ansi.StringWidth(strings.Split(m.View(), "\n")[len(strings.Split(m.View(), "\n"))-1]); w > m.width {
		t.Fatalf("footer wider than the screen: %d", w)
	}

	// the Sent folder: its own mail
	path := filepath.Join(sent, "cur", "2,U=2:2,S")
	m.query, m.queryTitle = `account:w folder:Sent`, "Sent"
	m.results = []mailItem{{Message: inbox.Message{ID: "s@x", Subject: "Mine", Account: "w", Path: path}, folder: "Sent"}}
	m.filter()
	for _, k := range []string{"U", "X", "i", "b", "e"} {
		m.key(k)
		if m.flash == "" || m.confirm != nil || m.confirmSpam != nil {
			t.Fatalf("%s in Sent: flash %q, asks %v %v", k, m.flash, m.confirm != nil, m.confirmSpam != nil)
		}
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("a key moved the sent mail:", err)
	}

	// m in a folder pushes the account, not the INBOX
	pushed = nil
	_, cmd := m.key("m")
	for cmd != nil {
		msg := cmd()
		if b, ok := msg.(tea.BatchMsg); ok {
			for _, c := range b {
				if c != nil {
					c()
				}
			}
			break
		}
		_, cmd = m.Update(msg)
	}
	if len(pushed) != 1 || pushed[0] != "w/" {
		t.Fatalf("m in a folder pushed %v", pushed)
	}

	// ? : the keys in a box, searchable; those that do nothing here dimmed
	m.height = 60
	typ := func(s string) {
		for _, r := range s {
			if r == ' ' {
				m.Update(tea.KeyMsg{Type: tea.KeySpace})
			} else {
				m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
			}
		}
	}
	m.key("?")
	h := ansi.Strip(m.View())
	for _, want := range []string{"Keys · in sent", "Move", "Mail", "Write", "Find", "unsubscribe (asks) · not here", "star / unstar", "Mine"} {
		if !strings.Contains(h, want) {
			t.Errorf("help lacks %q:\n%s", want, h)
		}
	}
	for _, l := range strings.Split(m.View(), "\n") {
		if ansi.StringWidth(l) > m.width {
			t.Fatalf("help line wider than the screen: %q", ansi.Strip(l))
		}
	}
	typ("unsub")
	h = ansi.Strip(m.View())
	if !strings.Contains(h, "unsubscribe (asks)") || strings.Contains(h, "reply / reply to all") || !strings.Contains(h, "› unsub") {
		t.Fatalf("search unsub:\n%s", h)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc}) // clears the search
	if !m.helpOn || len(m.helpQuery) != 0 {
		t.Fatal("esc clears the search first")
	}
	typ("nothing like this")
	if !strings.Contains(ansi.Strip(m.View()), "no key matches") {
		t.Fatal("no match not said")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.helpOn {
		t.Fatal("esc closes the help")
	}

	// enter runs the key chosen: star / unstar
	m.key("?")
	typ("star unstar")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.helpOn || !strings.Contains(m.selected().Path, "F") {
		t.Fatalf("enter on F did not star: help %v, %s", m.helpOn, m.selected().Path)
	}
}

func TestRunKey(t *testing.T) {
	for k, want := range map[string]string{"F": "F", "/": "/", "\\": "\\", "enter": "enter", "ctrl+r": "ctrl+r",
		"j/k ↓/↑": "", "g/G": "", "r / R": "", "N/P · J/K": "", "ctrl+d/u": ""} {
		if got := runKey(k); got != want {
			t.Errorf("runKey(%q) = %q, want %q", k, got, want)
		}
	}
}
