package main

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/drselump14/mailsync/internal/summary"
)

// The action menu (l in the summary view): a small centred list of the
// steps for the selected mail, its current one selected. j/k (↑/↓) move,
// enter (or l) takes the one selected now, as y would; e/t/o/U/X/E take
// theirs straight away; esc, h or q close it.

type actItem struct {
	key, step, label string
}

var actItems = []actItem{
	{"e", summary.Archive, "Archive"},
	{"t", summary.Todo, "Todo"},
	{"o", summary.Open, "Read"},
	{"U", summary.Unsub, "Unsubscribe"},
	{"X", summary.Spam, "Spam"},
	{"E", stepEvent, "Calendar event"},
}

// actMenuOpen opens the menu on the selected mail, if it has a step to
// take (a suggestion not yet acted on).
func (m *mailModel) actMenuOpen() {
	_, r := m.sumRowIn(m.selected())
	if r == nil || r.acted != "" || r.line.Text == "" || r.failed {
		m.setFlash("no suggestion to act on here", false)
		return
	}
	m.actSel = 0
	for i, it := range actItems {
		if it.step == r.action() {
			m.actSel = i
		}
	}
	m.actOn = true
}

func (m *mailModel) actMenuKey(k string) (tea.Model, tea.Cmd) {
	n := len(actItems)
	switch k {
	case "j", "down", "ctrl+n", "tab":
		m.actSel = (m.actSel + 1) % n
		return m, nil
	case "k", "up", "ctrl+p", "shift+tab":
		m.actSel = (m.actSel - 1 + n) % n
		return m, nil
	case "esc", "h", "left", "q":
		m.actOn = false
		return m, nil
	case "enter", "l", "right", "y":
		return m, m.actTake(actItems[m.actSel].step)
	}
	for _, it := range actItems {
		if it.key == k {
			return m, m.actTake(it.step)
		}
	}
	return m, nil
}

// actTake makes step the mail's and takes it, as y would (unsubscribe and
// spam still ask).
func (m *mailModel) actTake(step string) tea.Cmd {
	m.actOn = false
	if step == stepEvent { // beside the mail's step, which stays to take
		return m.calStart()
	}
	_, r := m.sumRowIn(m.selected())
	if r == nil || r.acted != "" || r.line.Text == "" || r.failed {
		m.setFlash("no suggestion to act on here", false)
		return nil
	}
	r.change, r.skip = step, false // as sumSet, but staying on the mail
	if !r.changed() {
		r.change = ""
	}
	cmd, _ := m.sumKey("y")
	return cmd
}

func (m *mailModel) actMenu() []string {
	_, r := m.sumRowIn(m.selected())
	sug := ""
	if r != nil {
		sug = r.suggested()
	}
	inner := 26
	title := " Take a step "
	out := []string{muHelpBox.Render("┌─") + muHelpHead.Render(title) + muHelpBox.Render(strings.Repeat("─", max(0, inner-lipgloss.Width(title)))+"─┐")}
	for i, it := range actItems {
		label := it.label
		if it.step == sug {
			label += " · suggested"
		}
		st, mark := muHelpText, "  "
		if i == m.actSel {
			st, mark = muHelpSel, "▌ "
		}
		body := mark + label
		line := st.Render(body+strings.Repeat(" ", max(0, inner-2-lipgloss.Width(body)))) + muKey.Render(" "+it.key)
		out = append(out, muHelpBox.Render("│ ")+line+muHelpBox.Render(" │"))
	}
	hint := " enter takes · esc "
	out = append(out, muHelpBox.Render("└─")+muHelpDim.Render(hint)+muHelpBox.Render(strings.Repeat("─", max(0, inner-lipgloss.Width(hint)))+"─┘"))
	return out
}
