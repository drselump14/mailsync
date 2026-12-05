package main

import (
	"context"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/newsletter"
)

var (
	nlDim    = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	nlHead   = lipgloss.NewStyle().Bold(true)
	nlSel    = lipgloss.NewStyle().Background(lipgloss.Color("24"))
	nlMark   = lipgloss.NewStyle().Foreground(lipgloss.Color("11")).Bold(true)
	nlOK     = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	nlErr    = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	nlAsk    = lipgloss.NewStyle().Foreground(lipgloss.Color("0")).Background(lipgloss.Color("11")).Bold(true)
	nlAcct   = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	nlMethod = map[string]lipgloss.Style{
		"one-click": lipgloss.NewStyle().Foreground(lipgloss.Color("10")),
		"link":      lipgloss.NewStyle().Foreground(lipgloss.Color("12")),
		"mailto":    lipgloss.NewStyle().Foreground(lipgloss.Color("13")),
	}
)

type nlResult struct {
	i   int
	how string
	err error
}

type nlModel struct {
	ctx     context.Context
	cfg     *config.Config
	ss      []newsletter.Sender
	cur     int
	top     int
	marked  map[int]bool
	result  map[int]string // per row: what happened
	failed  map[int]bool
	confirm []int // rows waiting for y/n
	queue   []int // rows being unsubscribed
	flash   string
	width   int
	height  int
}

func newslettersUI(ctx context.Context, cfg *config.Config, ss []newsletter.Sender) error {
	if len(ss) == 0 {
		fmt.Println("No newsletters found.")
		return nil
	}
	m := &nlModel{ctx: ctx, cfg: cfg, ss: ss, marked: map[int]bool{}, result: map[int]string{}, failed: map[int]bool{}, width: 120, height: 30}
	_, err := tea.NewProgram(m, tea.WithAltScreen()).Run()
	return err
}

func (m *nlModel) Init() tea.Cmd { return nil }

func (m *nlModel) listHeight() int { return max(3, m.height-4) }

func (m *nlModel) move(d int) {
	m.cur = min(max(0, m.cur+d), len(m.ss)-1)
	if m.cur < m.top {
		m.top = m.cur
	} else if m.cur >= m.top+m.listHeight() {
		m.top = m.cur - m.listHeight() + 1
	}
}

// next unsubscribes the first queued row.
func (m *nlModel) next() tea.Cmd {
	if len(m.queue) == 0 {
		return nil
	}
	i := m.queue[0]
	m.queue = m.queue[1:]
	m.result[i] = "…"
	ctx, cfg, s := m.ctx, m.cfg, m.ss[i]
	return func() tea.Msg {
		how, err := unsubscribe(ctx, cfg, s)
		return nlResult{i: i, how: how, err: err}
	}
}

func (m *nlModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.move(0)
	case nlResult:
		if msg.err != nil {
			m.result[msg.i], m.failed[msg.i] = msg.err.Error(), true
		} else {
			m.result[msg.i] = msg.how
			delete(m.marked, msg.i)
		}
		if len(m.queue) == 0 {
			m.flash = "done"
		}
		return m, m.next()
	case tea.KeyMsg:
		key := msg.String()
		if m.confirm != nil {
			switch key {
			case "y", "Y":
				m.queue, m.confirm = m.confirm, nil
				m.flash = fmt.Sprintf("unsubscribing from %d…", len(m.queue))
				return m, m.next()
			default:
				m.confirm, m.flash = nil, "cancelled"
			}
			return m, nil
		}
		m.flash = ""
		switch key {
		case "q", "esc", "ctrl+c":
			return m, tea.Quit
		case "j", "down", "ctrl+n":
			m.move(1)
		case "k", "up", "ctrl+p":
			m.move(-1)
		case "g", "home":
			m.move(-len(m.ss))
		case "G", "end":
			m.move(len(m.ss))
		case "ctrl+d", "pgdown":
			m.move(m.listHeight() / 2)
		case "ctrl+u", "pgup":
			m.move(-m.listHeight() / 2)
		case " ", "x":
			m.marked[m.cur] = !m.marked[m.cur]
			if !m.marked[m.cur] {
				delete(m.marked, m.cur)
			}
			m.move(1)
		case "enter":
			s := m.ss[m.cur]
			link := s.Info.URL
			if link == "" {
				link = s.Info.Mailto
			}
			if link == "" {
				link = "no link; newest mail: " + s.Path
			}
			m.flash = s.Addr + " · " + strings.Join(s.Accounts, ",") + " · " + link
		case "o":
			s := m.ss[m.cur]
			if s.Info.URL == "" {
				m.flash = "no unsubscribe page to open"
				return m, nil
			}
			if err := openURL(s.Info.URL); err != nil {
				m.flash = "open: " + err.Error()
			} else {
				m.flash = "opened " + s.Info.URL
			}
		case "u":
			var rows []int
			for i := range m.ss {
				if m.marked[i] {
					rows = append(rows, i)
				}
			}
			if len(rows) == 0 {
				rows = []int{m.cur}
			}
			var ok []int
			for _, i := range rows {
				if m.ss[i].Info.Method() != "" {
					ok = append(ok, i)
				}
			}
			if len(ok) == 0 {
				m.flash = "no unsubscribe link for that sender (enter shows its newest mail)"
				return m, nil
			}
			m.confirm = ok
		}
	}
	return m, nil
}

func (m *nlModel) View() string {
	w := m.width
	var b strings.Builder
	b.WriteString(nlHead.Render(fmt.Sprintf("Newsletters · %d senders", len(m.ss))) +
		nlDim.Render("   space mark · u unsubscribe · o open page · enter details · q quit") + "\n")
	b.WriteString(nlDim.Render(ansi.Truncate(fmt.Sprintf("   %5s  %-10s  %-20s  %-32s  %-9s  %s", "MAILS", "LAST", "SENDER", "ADDRESS", "HOW", "LATEST SUBJECT / STATUS"), w, "")) + "\n")
	lh := m.listHeight()
	for i := m.top; i < m.top+lh; i++ {
		if i >= len(m.ss) {
			b.WriteString("\n")
			continue
		}
		b.WriteString(m.row(i, w) + "\n")
	}
	var foot string
	switch {
	case m.confirm != nil:
		var names []string
		for _, i := range m.confirm {
			names = append(names, m.ss[i].Name)
		}
		foot = nlAsk.Render(fmt.Sprintf(" Unsubscribe from %d: %s ? y/n ", len(m.confirm), strings.Join(names, ", ")))
	case m.flash != "":
		foot = nlMark.Render(m.flash)
	default:
		foot = nlDim.Render(fmt.Sprintf("%d/%d · %d marked", m.cur+1, len(m.ss), len(m.marked)))
	}
	b.WriteString(ansi.Truncate(foot, w, "…"))
	return b.String()
}

func (m *nlModel) row(i, w int) string {
	s := m.ss[i]
	mark := "   "
	if m.marked[i] {
		mark = nlMark.Render(" ● ")
	}
	how := howLabel(s.Info)
	howSt, ok := nlMethod[how]
	if !ok {
		howSt = nlDim
	}
	tail := s.Subject
	tailSt := lipgloss.NewStyle()
	switch {
	case m.result[i] != "":
		tail, tailSt = "→ "+m.result[i], nlOK
		if m.failed[i] {
			tailSt = nlErr
		}
	case statusLabel(s) != "":
		tail = statusLabel(s) + " · " + s.Subject
		tailSt = nlOK
		if s.Since > 0 {
			tailSt = nlErr
		}
	}
	segs := []struct {
		s  string
		st lipgloss.Style
	}{
		{fmt.Sprintf("%5d  ", s.Count), lipgloss.NewStyle()},
		{s.Last.Format("2006-01-02") + "  ", nlDim},
		{pad(s.Name, 20) + "  ", nlHead},
		{pad(s.Addr, 32) + "  ", nlAcct},
		{pad(how, 9) + "  ", howSt},
		{tail, tailSt},
	}
	var line strings.Builder
	room := w - 3
	for _, sg := range segs {
		if room <= 0 {
			break
		}
		t := ansi.Truncate(sg.s, room, "…")
		room -= ansi.StringWidth(t)
		st := sg.st
		if i == m.cur {
			st = st.Background(nlSel.GetBackground())
		}
		line.WriteString(st.Render(t))
	}
	if i == m.cur && room > 0 {
		line.WriteString(nlSel.Render(strings.Repeat(" ", room)))
	}
	return mark + line.String()
}

func pad(s string, n int) string {
	s = ansi.Truncate(s, n, "…")
	return s + strings.Repeat(" ", max(0, n-ansi.StringWidth(s)))
}
