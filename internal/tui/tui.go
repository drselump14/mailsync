// Package tui is a live terminal view of the mailsync daemon: per-account
// sync progress, recent events, and keys to trigger syncs.
package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/drselump14/mailsync/internal/ctl"
)

const (
	pollEvery = 300 * time.Millisecond
	maxEvents = 300
	barWidth  = 18
)

var (
	sTitle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	sDim     = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	sOK      = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	sWarn    = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	sErr     = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	sSel     = lipgloss.NewStyle().Bold(true)
	sBarFull = lipgloss.NewStyle().Foreground(lipgloss.Color("12"))
	sBarNone = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	sSection = lipgloss.NewStyle().Foreground(lipgloss.Color("8")).Bold(true)
	spinner  = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
)

type Model struct {
	socket   string
	status   []ctl.Status
	events   []ctl.Event
	lastSeq  uint64
	connErr  error
	sel      int
	width    int
	height   int
	frame    int
	flash    string
	flashErr bool
	now      func() time.Time
}

func New(socket string) Model {
	return Model{socket: socket, width: 100, height: 30, now: time.Now}
}

// Run starts the TUI in the alternate screen.
func Run(socket string) error {
	_, err := tea.NewProgram(New(socket), tea.WithAltScreen()).Run()
	return err
}

type (
	tickMsg struct{}
	pollMsg struct {
		status []ctl.Status
		events []ctl.Event
		err    error
	}
	flashMsg struct {
		text string
		err  bool
	}
)

func tick() tea.Cmd { return tea.Tick(pollEvery, func(time.Time) tea.Msg { return tickMsg{} }) }

func (m Model) poll() tea.Cmd {
	socket, since := m.socket, m.lastSeq
	return func() tea.Msg {
		st, err := ctl.Call(socket, ctl.Request{Cmd: "status"}, 2*time.Second)
		if err != nil {
			return pollMsg{err: err}
		}
		ev, err := ctl.Call(socket, ctl.Request{Cmd: "events", Since: since}, 2*time.Second)
		if err != nil {
			return pollMsg{err: err}
		}
		return pollMsg{status: st.Status, events: ev.Events}
	}
}

func (m Model) action(req ctl.Request, label string) tea.Cmd {
	socket := m.socket
	return func() tea.Msg {
		resp, err := ctl.Call(socket, req, 5*time.Second)
		switch {
		case err != nil:
			return flashMsg{label + ": " + err.Error(), true}
		case !resp.OK:
			return flashMsg{label + ": " + resp.Error, true}
		case resp.Msg != "":
			return flashMsg{strings.ReplaceAll(resp.Msg, "\n", "; "), false}
		}
		return flashMsg{label + ": ok", false}
	}
}

func (m Model) Init() tea.Cmd { return tea.Batch(m.poll(), tick()) }

func (m Model) selected() string {
	if m.sel >= 0 && m.sel < len(m.status) {
		return m.status[m.sel].Account
	}
	return ""
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tickMsg:
		m.frame++
		return m, tea.Batch(m.poll(), tick())
	case pollMsg:
		m.connErr = msg.err
		if msg.err != nil {
			m.status = nil
			return m, nil
		}
		m.status = msg.status
		if m.sel >= len(m.status) {
			m.sel = max(0, len(m.status)-1)
		}
		for _, e := range msg.events {
			if e.Seq > m.lastSeq {
				m.lastSeq = e.Seq
			}
		}
		m.events = append(m.events, msg.events...)
		if len(m.events) > maxEvents {
			m.events = m.events[len(m.events)-maxEvents:]
		}
	case flashMsg:
		m.flash, m.flashErr = msg.text, msg.err
	case tea.KeyMsg:
		acct := m.selected()
		switch msg.String() {
		case "q", "ctrl+c", "esc":
			return m, tea.Quit
		case "up", "k":
			if m.sel > 0 {
				m.sel--
			}
		case "down", "j":
			if m.sel < len(m.status)-1 {
				m.sel++
			}
		case "s", "enter":
			if acct != "" {
				return m, m.action(ctl.Request{Cmd: "sync", Target: acct}, "sync "+acct)
			}
		case "a":
			return m, m.action(ctl.Request{Cmd: "sync"}, "sync all")
		case "p":
			if acct != "" {
				cmd := "pause"
				if m.status[m.sel].Paused {
					cmd = "resume"
				}
				return m, m.action(ctl.Request{Cmd: cmd, Target: acct}, cmd+" "+acct)
			}
		case "r":
			if acct != "" {
				return m, m.action(ctl.Request{Cmd: "renew", Target: acct}, "renew "+acct)
			}
		case "R":
			return m, m.action(ctl.Request{Cmd: "reload"}, "reload")
		}
	}
	return m, nil
}

// Fraction of a sync done: completed folders plus the current folder's
// download share.
func Fraction(p *ctl.Progress) float64 {
	if p == nil || p.FolderCount == 0 {
		return 0
	}
	f := float64(p.FolderIndex - 1)
	if p.Total > 0 {
		f += float64(p.Done) / float64(p.Total)
	}
	return min(1, max(0, f/float64(p.FolderCount)))
}

// modeStyle: green for the cheap CONDSTORE paths, yellow for a full fetch.
func modeStyle(mode string) lipgloss.Style {
	switch mode {
	case "unchanged", "incremental":
		return sOK
	case "full":
		return sWarn
	}
	return sDim
}

func bar(frac float64) string {
	n := int(frac*barWidth + 0.5)
	return sBarFull.Render(strings.Repeat("█", n)) + sBarNone.Render(strings.Repeat("░", barWidth-n))
}

func ago(now, t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return short(now.Sub(t)) + " ago"
}

func short(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

func (m Model) stateStyle(st string) lipgloss.Style {
	switch st {
	case "idle":
		return sOK
	case "syncing":
		return sTitle
	case "paused", "locked":
		return sWarn
	default:
		return sErr
	}
}

func (m Model) accountLines(s ctl.Status, selected bool) []string {
	now := m.now()
	cursor := "  "
	name := fmt.Sprintf("%-14s", s.Account) // pad before styling: escape codes break %-14s
	if selected {
		cursor = sTitle.Render("▶ ")
		name = sSel.Render(name)
	}
	state := s.State
	if state == "syncing" {
		state = spinner[m.frame%len(spinner)] + " syncing"
	}
	head := fmt.Sprintf("%s%s %s", cursor, name, m.stateStyle(s.State).Render(fmt.Sprintf("%-14s", state)))

	var detail string
	if s.State == "syncing" && s.Progress != nil {
		p := s.Progress
		detail = bar(Fraction(p)) + fmt.Sprintf(" %3.0f%%  ", Fraction(p)*100)
		where := p.Phase
		if p.FolderCount > 0 {
			where = fmt.Sprintf("%d/%d %s · %s", p.FolderIndex, p.FolderCount, p.Folder, p.Phase)
		}
		if p.Total > 0 {
			where += fmt.Sprintf(" %d/%d", p.Done, p.Total)
		}
		if p.Mode != "" {
			where += " " + modeStyle(p.Mode).Render("["+p.Mode+"]")
		}
		detail += where + sDim.Render("  "+short(now.Sub(s.Started)))
	} else {
		next := ""
		if !s.NextSync.IsZero() && !s.Paused {
			if d := s.NextSync.Sub(now); d > 0 {
				next = " · next in " + short(d)
			}
		}
		detail = sDim.Render("last " + ago(now, s.LastSync) + next)
	}
	lines := []string{head + "  " + detail}
	switch {
	case s.LastError != "" && s.State != "syncing":
		lines = append(lines, "    "+sErr.Render("✗ "+s.LastError))
	case s.LastResult != "" && s.State != "syncing":
		lines = append(lines, "    "+sDim.Render("✓ "+s.LastResult))
	}
	if len(s.Watching) > 0 && selected {
		lines = append(lines, "    "+sDim.Render("IDLE: "+strings.Join(s.Watching, ", ")))
	}
	return lines
}

func (m Model) View() string {
	w := max(m.width, 40)
	clip := lipgloss.NewStyle().MaxWidth(w)
	var out []string

	conn := sOK.Render("● daemon")
	if m.connErr != nil {
		conn = sErr.Render("○ daemon not running")
	}
	out = append(out, sTitle.Render(" mailsync ")+" "+conn+sDim.Render("  "+m.now().Format("15:04:05")))
	out = append(out, "")

	if m.connErr != nil {
		out = append(out, "  "+sDim.Render("start it with: mailsync daemon   (retrying…)"))
		out = append(out, "  "+sDim.Render(m.connErr.Error()))
	} else if len(m.status) == 0 {
		out = append(out, "  "+sDim.Render("no accounts configured"))
	}
	for i, s := range m.status {
		out = append(out, m.accountLines(s, i == m.sel)...)
	}

	out = append(out, "", sSection.Render(" events "+strings.Repeat("─", max(0, w-9))))
	used := len(out) + 2 // + flash + help
	room := max(3, m.height-used)
	evs := m.events
	if len(evs) > room {
		evs = evs[len(evs)-room:]
	}
	for _, e := range evs {
		st := sDim
		switch e.Level {
		case "WARN":
			st = sWarn
		case "ERROR":
			st = sErr
		}
		acct := ""
		if e.Account != "" {
			acct = e.Account + " "
		}
		out = append(out, sDim.Render(e.Time.Format("15:04:05"))+" "+sSel.Render(acct)+st.Render(e.Msg))
	}
	for i := len(evs); i < room; i++ {
		out = append(out, "")
	}

	if m.flash != "" {
		st := sOK
		if m.flashErr {
			st = sErr
		}
		out = append(out, st.Render("» "+m.flash))
	} else {
		out = append(out, "")
	}
	out = append(out, sDim.Render(" ↑↓ select  s sync  a sync all  p pause/resume  r renew token  R reload  q quit"))

	for i, l := range out {
		out[i] = clip.Render(l)
	}
	return strings.Join(out, "\n")
}
