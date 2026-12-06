package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/drselump14/mailsync/internal/ask"
	"github.com/drselump14/mailsync/internal/newsletter"
	"github.com/drselump14/mailsync/internal/summary"
)

// sumState is the S panel: the unread mail of the list summed up by a
// local model, one line each as they come, then an overview.
type sumState struct {
	gen      int
	rows     []sumRow
	overview string
	err      string
	done     bool
}

type sumRow struct {
	from, subject, id, path string
	important               bool
	text                    string
	failed                  bool
}

type (
	mailSumLine struct {
		gen, i int
		text   string
		err    error
	}
	mailSumOverview struct {
		gen  int
		text string
		err  error
	}
)

func (m *mailModel) sumLang() string {
	if l := m.cfg.Summary.Language; l != "" {
		return l
	}
	return "English"
}

// sumClient is the LLM, its model resolved on first use.
func (m *mailModel) sumLLM(ctx context.Context) (summary.Chatter, string, error) {
	m.sumMu.Lock()
	defer m.sumMu.Unlock()
	if m.sumClient == nil {
		ep := m.cfg.Summary.Endpoint
		if ep == "" {
			ep = "http://localhost:1337/v1"
		}
		c := &ask.Client{Endpoint: ep, Model: m.cfg.Summary.Model}
		if err := c.ResolveModel(ctx); err != nil {
			return nil, "", err
		}
		m.sumClient = c
	}
	return m.sumClient, m.sumClient.Model, nil
}

// sumModel is the model in use (or configured, before the first call).
func (m *mailModel) sumModel() string {
	m.sumMu.Lock()
	defer m.sumMu.Unlock()
	if m.sumClient != nil {
		return m.sumClient.Model
	}
	return m.cfg.Summary.Model
}

// startSummary sums up the unread mail of the list shown.
func (m *mailModel) startSummary() tea.Cmd {
	limit := m.cfg.Summary.Max
	if limit <= 0 {
		limit = 40
	}
	m.sumGen++
	s := &sumState{gen: m.sumGen}
	for _, it := range m.items {
		if !it.Unread {
			continue
		}
		if len(s.rows) == limit {
			break
		}
		s.rows = append(s.rows, sumRow{from: fromName(it.From), subject: it.Subject, id: it.ID, path: it.Path,
			important: it.cat == newsletter.Important})
	}
	if len(s.rows) == 0 {
		m.setFlash("no unread mail here to sum up", false)
		return nil
	}
	if m.sumCache == nil {
		m.sumCache = summary.OpenCache(stateFile(m.cfg, "summaries.json"))
	}
	m.sum, m.scroll = s, 0
	return m.sumNext()
}

// sumNext fills what the cache knows, then asks for the next line, or
// the overview once every line is there.
func (m *mailModel) sumNext() tea.Cmd {
	s := m.sum
	if s == nil || s.err != "" {
		return nil
	}
	model := m.sumModel()
	for i := range s.rows {
		r := &s.rows[i]
		if r.text != "" || r.failed {
			continue
		}
		if model != "" {
			if t, ok := m.sumCache.Get(model, r.id); ok {
				r.text = t
				continue
			}
		}
		gen, path, id, lang, cache := s.gen, r.path, r.id, m.sumLang(), m.sumCache
		return func() tea.Msg {
			ctx := context.Background()
			c, model, err := m.sumLLM(ctx)
			if err != nil {
				return mailSumLine{gen: gen, i: i, err: err}
			}
			if t, ok := cache.Get(model, id); ok {
				return mailSumLine{gen: gen, i: i, text: t}
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return mailSumLine{gen: gen, i: i, text: "(moved since listed)"}
			}
			t, err := summary.Mail(ctx, c, lang, summary.Text(data))
			if err == nil {
				cache.Put(model, id, t)
			}
			return mailSumLine{gen: gen, i: i, text: t, err: err}
		}
	}
	if len(s.rows) < 2 || s.overview != "" {
		s.done = true
		return nil
	}
	var lines []string
	for _, r := range s.rows {
		if r.text != "" && !r.failed {
			cat := "[bulk] "
			if r.important {
				cat = "[important] "
			}
			lines = append(lines, cat+r.from+" — "+r.text)
		}
	}
	gen, lang := s.gen, m.sumLang()
	return func() tea.Msg {
		c, _, err := m.sumLLM(context.Background())
		if err != nil {
			return mailSumOverview{gen: gen, err: err}
		}
		t, err := summary.Overview(context.Background(), c, lang, lines)
		return mailSumOverview{gen: gen, text: t, err: err}
	}
}

func (m *mailModel) gotSumLine(msg mailSumLine) tea.Cmd {
	s := m.sum
	if s == nil || s.gen != msg.gen || msg.i >= len(s.rows) {
		return nil
	}
	if msg.err != nil {
		if isDown(msg.err) {
			s.err = "the local model is not running (start it: osaurus serve)"
			return nil
		}
		s.rows[msg.i].failed = true
		s.rows[msg.i].text = "(" + msg.err.Error() + ")"
	} else {
		s.rows[msg.i].text = msg.text
	}
	return m.sumNext()
}

func (m *mailModel) gotSumOverview(msg mailSumOverview) {
	s := m.sum
	if s == nil || s.gen != msg.gen {
		return
	}
	s.done = true
	if msg.err != nil {
		s.err = "overview: " + msg.err.Error()
		return
	}
	s.overview = msg.text
}

func isDown(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) || strings.Contains(err.Error(), "connection refused")
}

// sumLines draws the panel.
func (m *mailModel) sumLines(w int) []string {
	s := m.sum
	n := 0
	for _, r := range s.rows {
		if r.text != "" {
			n++
		}
	}
	model := m.sumModel()
	head := fmt.Sprintf("Unread: %d mails", len(s.rows))
	if model != "" {
		head += " · " + model
	}
	out := []string{fill(muFrom.Render(ansi.Truncate(" "+head, w, "…")), w, muHdr)}
	wrap := func(text, indent string, st interface{ Render(...string) string }) {
		for _, l := range strings.Split(ansi.Wrap(clean(text), max(10, w-len(indent)), ""), "\n") {
			out = append(out, st.Render(indent+l))
		}
	}
	switch {
	case s.err != "":
		out = append(out, "")
		wrap(s.err, " ", muErr)
	case s.overview != "":
		out = append(out, "")
		for _, p := range strings.Split(s.overview, "\n") {
			if strings.TrimSpace(p) == "" {
				continue
			}
			st := muBase
			if strings.HasPrefix(strings.ToLower(p), "needs you") {
				st = muUnread
			}
			wrap(p, " ", st)
		}
	case !s.done:
		out = append(out, "", muRead.Render(fmt.Sprintf(" summing up %d/%d…", n, len(s.rows))))
	}
	sel := ""
	if it := m.selected(); it != nil {
		sel = it.Path
	}
	for _, r := range s.rows {
		out = append(out, "")
		st, mark := muUnread, " "
		if r.path == sel {
			st, mark = muSel, "▶"
		}
		out = append(out, st.Render(ansi.Truncate(mark+clean(r.from)+": "+clean(r.subject), w, "…")))
		switch {
		case r.text == "":
			out = append(out, muRead.Render("   …"))
		case r.failed:
			wrap(r.text, "   ", muErr)
		default:
			wrap(r.text, "   ", muBase)
		}
	}
	return out
}
