package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/searchui"
)

// \ runs neomutt's search UI on all mail; its pick comes back as the list
// with the picked mail selected, sorted as the UI was. esc keeps the
// list. An AI mode pick is listed as it was and not searched again. /
// searches the open folder: the INBOX from the Inbox.
func TestMailUISearchUI(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@x>\nSubject: Invoice March\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n\ninvoice\n")
	writeRaw(t, in, "cur", "2,U=2:2,S", "Message-ID: <b@x>\nFrom: B <b@x>\nSubject: Invoice April\nDate: Thu, 03 Dec 2026 10:00:00 +0900\n\ninvoice\n")
	writeRaw(t, in, "cur", "3,U=3:2,S", "Message-ID: <c@x>\nFrom: C <c@x>\nSubject: Lunch\nDate: Fri, 04 Dec 2026 10:00:00 +0900\n\nlunch\n")
	writeRaw(t, filepath.Join(root, "w", "Archive"), "cur", "4,U=4:2,S", "Message-ID: <d@x>\nFrom: D <d@x>\nSubject: Invoice May\nDate: Sat, 05 Dec 2026 10:00:00 +0900\n\ninvoice\n")
	x, err := index.Open(cfg.Index.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.Update(context.Background(), indexSources(cfg), nil); err != nil {
		t.Fatal(err)
	}
	x.Close()

	m := newMailModel(cfg)
	m.width, m.height = 120, 30
	m.reload()
	m.askOnce = true // no AI mode in the test

	// run the search screen with a stand-in UI that searches and picks
	var opts searchui.Options
	pick := func(q string, i int, newest bool) func(searchui.Options) error {
		return func(o searchui.Options) error {
			opts = o
			rs, err := o.Search(context.Background(), q, newest)
			if err != nil || i < 0 {
				return err
			}
			return o.Open(q, rs[i].Path, newest, nil)
		}
	}
	run := func(here bool, ui func(searchui.Options) error) {
		t.Helper()
		defer func(old func(searchui.Options) error) { runSearchUI = old }(runSearchUI)
		runSearchUI = ui
		s := m.newSearchScreen(here)
		if err := s.Run(); err != nil {
			t.Fatal(err)
		}
		cmd := m.searched(s.got)
		for cmd != nil {
			msg := cmd()
			_, cmd = m.Update(msg)
			if _, ok := msg.(mailFound); ok {
				break
			}
		}
	}

	run(true, pick("invoice", 1, true)) // / from the Inbox: April, March (not May, archived); pick March
	if opts.Scope != "Inbox" || len(m.items) != 2 {
		t.Fatalf("scope %q, %d listed", opts.Scope, len(m.items))
	}
	if got := m.selected().Subject; got != "Invoice March" {
		t.Fatalf("selected %q, want the pick", got)
	}
	if m.items[0].Subject != "Invoice April" {
		t.Fatalf("not sorted newest first as the UI was: %q", m.items[0].Subject)
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "Search: invoice in Inbox · 2 found") {
		t.Fatalf("header lacks the search:\n%s", v)
	}

	run(false, pick("invoice", 0, true)) // \: all mail, May too; starts from the typed search
	if opts.Scope != "" || opts.Query != "invoice" || len(m.items) != 3 || m.selected().Subject != "Invoice May" {
		t.Fatalf("all mail: scope %q query %q, %d listed, %q", opts.Scope, opts.Query, len(m.items), m.selected().Subject)
	}

	run(false, pick("lunch", -1, false)) // esc: nothing changes
	if opts.Query != "invoice" {
		t.Fatalf("the UI opened with %q, want the current search", opts.Query)
	}
	if m.query != "invoice" || m.selected().Subject != "Invoice May" {
		t.Fatalf("esc changed the list: %q %q", m.query, m.selected().Subject)
	}

	// AI mode: the list on screen comes back as it was
	run(false, func(o searchui.Options) error {
		rs, _ := o.Search(context.Background(), "lunch", false)
		return o.Open("where do we eat?", rs[0].Path, false, rs)
	})
	if m.query != "where do we eat?" || len(m.items) != 1 || m.selected().Subject != "Lunch" || !m.searchAI {
		t.Fatalf("AI pick: %q %d", m.query, len(m.items))
	}
	if m.search(m.query, false) != nil {
		t.Fatal("an AI list must not be searched again as a query")
	}
	if !strings.Contains(m.flash, "found") {
		t.Fatalf("flash %q", m.flash)
	}

	// / in a folder searches that folder
	m.backToInbox()
	m.query, m.queryTitle = "account:w folder:Archive", "Archive"
	run(true, pick("invoice", 0, false))
	if opts.Scope != "Archive" || len(m.items) != 1 || m.selected().Subject != "Invoice May" {
		t.Fatalf("folder: scope %q, %d listed", opts.Scope, len(m.items))
	}
	if s := m.newSearchScreen(true); s.label != "Archive" || s.query != "invoice" {
		t.Fatalf("/ from a folder's results: %q %q", s.label, s.query)
	}

	// AI mode in a folder keeps that folder's mail
	x2, _ := m.openIndex()
	all, _ := x2.SearchSorted(context.Background(), "invoice", 10, true) // May, April, March
	ask := scopeAsker(x2, "folder:INBOX", func(context.Context, string) ([]string, []index.Result, int, error) {
		return []string{"invoice"}, all, 2, nil
	})
	_, rs, best, err := ask(context.Background(), "bills?")
	if err != nil || len(rs) != 2 || best != 1 || rs[0].Subject != "Invoice April" {
		t.Fatalf("AI in the Inbox: %d results, best %d, err %v", len(rs), best, err)
	}
}
