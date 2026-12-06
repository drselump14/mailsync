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
		return lines[len(lines)-1]
	}
	f := foot()
	for _, want := range []string{" e  Archive", " U  Unsubscribe", " X  Spam", " i/b  Sender", " t  Todo", " ?  Keys"} {
		if !strings.Contains(f, want) {
			t.Errorf("Inbox footer lacks %q: %s", want, f)
		}
	}
	if w := ansi.StringWidth(strings.Split(m.View(), "\n")[len(strings.Split(m.View(), "\n"))-1]); w > m.width {
		t.Fatalf("footer wider than the screen: %d", w)
	}

	// the Sent folder: its own mail
	path := filepath.Join(sent, "cur", "2,U=2:2,S")
	m.query, m.queryTitle = `account:w folder:Sent`, "Sent"
	m.results = []mailItem{{Message: inbox.Message{ID: "s@x", Subject: "Mine", Account: "w", Path: path}, folder: "Sent"}}
	m.filter()
	f = foot()
	for _, not := range []string{"Archive", "Unsubscribe", "Spam", "Sender"} {
		if strings.Contains(f, not) {
			t.Errorf("Sent footer offers %q: %s", not, f)
		}
	}
	if !strings.Contains(f, " t  Todo") || !strings.Contains(f, " F  Star") || !strings.Contains(f, " r  Reply") {
		t.Errorf("Sent footer lost keys that work there: %s", f)
	}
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

	// ? : every key, those that do nothing here dimmed; any key closes
	m.key("?")
	h := ansi.Strip(m.View())
	for _, want := range []string{"Keys · in sent", "Move", "Mail", "Write", "Find", "unsubscribe (asks) · not here", "star / unstar"} {
		if !strings.Contains(h, want) {
			t.Errorf("help lacks %q:\n%s", want, h)
		}
	}
	for _, l := range strings.Split(m.View(), "\n") {
		if ansi.StringWidth(l) > m.width {
			t.Fatalf("help line wider than the screen: %q", ansi.Strip(l))
		}
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	if m.helpOn {
		t.Fatal("any key closes the help")
	}
}
