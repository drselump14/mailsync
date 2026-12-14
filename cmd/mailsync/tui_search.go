package main

import (
	"context"
	"fmt"
	"io"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/searchui"
)

// The mail TUI's search runs the same interactive search as neomutt's
// (mailsync search -i): live results as you type, a vim-style editor,
// the preview, the sort toggle and AI mode (ctrl-s). / searches the open
// folder (the INBOX from the Inbox), \ all mail. The search takes the
// screen; enter brings the pick back as the list.

// runSearchUI runs the search screen (a variable for the tests).
var runSearchUI = searchui.Run

// mailSearched is the search screen's answer: the pick, or ok=false
// (esc).
type mailSearched struct {
	ok     bool
	query  string // as typed
	scope  string // the folder's query it was limited to ("" = all mail)
	label  string // the folder's name
	path   string // the mail picked
	newest bool
	shown  []index.Result // AI mode: the list on screen (not a search)
	err    error
}

// searchScreen runs the search UI with the terminal handed over.
type searchScreen struct {
	m            *mailModel
	scope, label string // "" = all mail
	query        string // to start with
	got          mailSearched
}

func (s *searchScreen) SetStdin(io.Reader)  {}
func (s *searchScreen) SetStdout(io.Writer) {}
func (s *searchScreen) SetStderr(io.Writer) {}

func (s *searchScreen) Run() error {
	m := s.m
	x, err := m.openIndex()
	if err != nil {
		return err
	}
	m.embOnce.Do(func() {
		if e, err := loadEmbedder(m.cfg); err == nil && e != nil {
			x.Embedder = e
		}
		useContexts(m.cfg, x)
	})
	if !m.askOnce {
		m.askOnce = true
		m.asker = searchAsker(context.Background(), m.cfg, x)
	}
	return runSearchUI(searchui.Options{
		Query: s.query,
		Scope: s.label,
		Search: func(ctx context.Context, q string, newest bool) ([]index.Result, error) {
			return x.SearchSorted(ctx, scoped(s.scope, q), 300, newest)
		},
		Open: func(q, path string, newest bool, shown []index.Result) error {
			s.got = mailSearched{ok: true, query: q, scope: s.scope, label: s.label, path: path, newest: newest, shown: shown}
			return nil
		},
		Ask: scopeAsker(x, s.scope, m.asker),
	})
}

// allMail is the All Mail view's query: every message.
const allMail = "after:1970-01-01"

// scoped limits a typed query to scope (a folder's query). Terms are
// ANDed, so a typed OR stays inside the typed part.
func scoped(scope, q string) string {
	if scope == "" || scope == allMail {
		return q
	}
	return scope + " " + q
}

// scopeAsker keeps AI mode's results that are in scope.
func scopeAsker(x *index.Index, scope string, ask searchui.Asker) searchui.Asker {
	if ask == nil || scope == "" || scope == allMail {
		return ask
	}
	return func(ctx context.Context, question string) ([]string, []index.Result, int, error) {
		searches, rs, best, err := ask(ctx, question)
		if err != nil || len(rs) == 0 {
			return searches, rs, best, err
		}
		hits, err := x.Matches(ctx, scope)
		if err != nil {
			return nil, nil, 0, err
		}
		in := make(map[string]bool, len(hits))
		for _, h := range hits {
			in[h.Key] = true
		}
		var out []index.Result
		keptBest := 0
		for i, r := range rs {
			key := r.MessageID
			if key == "" {
				key = fmt.Sprintf("#%d", r.ID)
			}
			if !in[key] {
				continue
			}
			if i < best {
				keptBest++
			}
			out = append(out, r)
		}
		return searches, out, keptBest, nil
	}
}

// openSearch hands the screen to the search UI.
func (m *mailModel) openSearch(here bool) tea.Cmd {
	s := m.newSearchScreen(here)
	return tea.Exec(s, func(err error) tea.Msg {
		got := s.got
		if err != nil {
			got.err = err
		}
		return got
	})
}

// newSearchScreen sets up a search of all mail, or (here) of the open
// folder: the INBOX from the Inbox, the same folder again from results.
func (m *mailModel) newSearchScreen(here bool) *searchScreen {
	s := &searchScreen{m: m}
	switch {
	case !here:
	case m.query == "": // the Inbox
		s.scope, s.label = "folder:INBOX", "Inbox"
	case m.queryTitle != "": // a folder
		s.scope, s.label = m.query, m.queryTitle
	default: // a search's results
		s.scope, s.label = m.searchScope, m.searchLabel
	}
	if m.query != "" && m.queryTitle == "" && (!here || s.scope == m.searchScope) {
		s.query = m.searchTyped // search again from what was typed
	}
	return s
}

// searched loads the pick into the list, the picked mail selected.
func (m *mailModel) searched(msg mailSearched) tea.Cmd {
	if msg.err != nil {
		m.setFlash("search: "+msg.err.Error(), true)
		return nil
	}
	if !msg.ok || msg.query == "" {
		return nil // esc: the list stays as it was
	}
	q := scoped(msg.scope, msg.query)
	m.query, m.queryTitle, m.sideOpen = q, "", -1
	m.searchNewest, m.searchAI = msg.newest, msg.shown != nil
	m.searchTyped, m.searchScope, m.searchLabel = msg.query, msg.scope, msg.label
	m.pickPath = msg.path
	if msg.shown != nil { // AI mode: its list, not a search of the question
		return func() tea.Msg {
			return mailFound{query: q, results: toItems(msg.shown), total: -1}
		}
	}
	m.setFlash("searching…", false)
	return m.search(q, false)
}

// selectPath puts the cursor on the mail at path, if it is listed.
func (m *mailModel) selectPath(path string) {
	for i, it := range m.items {
		if it.Path == path {
			m.cur = i
			m.move(0)
			return
		}
	}
}
