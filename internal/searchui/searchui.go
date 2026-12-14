// Package searchui is mailsync's interactive mail search: a query line
// with vim-style editing, live results (searched in-process as you type)
// and a preview of the selected message. In AI mode (ctrl-s) the line is
// a question instead: enter sends it once to an LLM that writes the
// searches.
package searchui

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/msginfo"
)

// Searcher runs a query (newest: date order instead of relevance).
type Searcher func(ctx context.Context, query string, newest bool) ([]index.Result, error)

// Opener opens the chosen message (e.g. in neomutt). shown is the result
// list on screen when it can't be searched again from query (AI mode);
// nil otherwise.
type Opener func(query, path string, newest bool, shown []index.Result) error

// Asker turns a question into searches (shown in the status line) and
// their ranked results; rs[:best] are the best matches, the rest weaker.
type Asker func(ctx context.Context, question string) (searches []string, rs []index.Result, best int, err error)

// Options configure Run.
type Options struct {
	Query  string
	Search Searcher
	Open   Opener
	// Ask enables AI mode (ctrl-s); nil = no AI mode.
	Ask Asker
	// KeepOpen: ctrl-o opens the message and keeps searching (when the UI
	// runs beside the mail client rather than in place of it).
	KeepOpen bool
	// Scope names what is searched when it is not all mail (e.g. a
	// folder); shown in the prompt. Search and Ask apply it.
	Scope string
}

var (
	sPrompt    = lipgloss.NewStyle().Foreground(lipgloss.Color("12")).Bold(true)
	sAIPrompt  = lipgloss.NewStyle().Foreground(lipgloss.Color("13")).Bold(true)
	sNormal    = lipgloss.NewStyle().Foreground(lipgloss.Color("0")).Background(lipgloss.Color("11")).Bold(true)
	sInsert    = lipgloss.NewStyle().Foreground(lipgloss.Color("0")).Background(lipgloss.Color("10")).Bold(true)
	sDim       = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	sAcct      = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	sSem       = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	sBold      = lipgloss.NewStyle().Bold(true)
	sSel       = lipgloss.NewStyle().Background(lipgloss.Color("236"))
	sSelActive = lipgloss.NewStyle().Background(lipgloss.Color("24"))
	sList      = lipgloss.NewStyle().Foreground(lipgloss.Color("0")).Background(lipgloss.Color("14")).Bold(true)
	sMark      = lipgloss.NewStyle().Foreground(lipgloss.Color("11")).Bold(true)
	sErr       = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	sRule      = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	sCursor    = lipgloss.NewStyle().Reverse(true)
	sHdrName   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	spinner    = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
)

const debounce = 120 * time.Millisecond

type (
	tickMsg    struct{ seq int }
	resultsMsg struct {
		seq  int
		rs   []index.Result
		err  error
		took time.Duration
	}
	previewMsg struct {
		path  string
		lines []string // wrapped, unhighlighted
		err   error
	}
	askMsg struct {
		seq      int
		question string
		searches []string
		rs       []index.Result
		best     int
		err      error
		took     time.Duration
	}
	openedMsg struct {
		err  error
		quit bool
	}
	spinMsg struct{}
)

type model struct {
	opt Options
	ed  editor

	newest bool
	rs     []index.Result
	sel    int
	top    int // first visible result row
	took   time.Duration
	err    error
	flash  string

	seq, shownSeq int // query edits / results shown
	searching     bool
	cancel        context.CancelFunc
	frame         int

	preview     map[string]previewMsg
	pvScroll    int
	pvWidth     int
	highlightRe *regexp.Regexp

	width, height int
	done          bool

	// inList: in normal mode, the cursor is on the results (j/k move
	// between messages) rather than on the query line.
	inList bool

	// AI mode: the line is a question, sent on enter (not as you type).
	ai       bool
	asked    string   // question the results on screen answer
	searches []string // what the model searched for
	best     int      // rs[:best] are the best matches (AI mode)
}

// Run starts the UI (alternate screen) and returns when it is closed.
func Run(opt Options) error {
	m := &model{opt: opt, newest: true, preview: map[string]previewMsg{}, width: 100, height: 30}
	m.ed.set(opt.Query)
	_, err := tea.NewProgram(m, tea.WithAltScreen()).Run()
	if m.cancel != nil {
		m.cancel()
	}
	return err
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(m.queryChanged(), spin())
}

func spin() tea.Cmd {
	return tea.Tick(90*time.Millisecond, func(time.Time) tea.Msg { return spinMsg{} })
}

// queryChanged schedules a (debounced) search for the current query.
func (m *model) queryChanged() tea.Cmd {
	m.seq++
	seq := m.seq
	if m.ai {
		if m.cancel != nil {
			m.cancel()
		}
		m.searching = false
		return nil // asked on enter
	}
	m.highlightRe = termsRe(m.ed.String())
	return tea.Tick(debounce, func(time.Time) tea.Msg { return tickMsg{seq} })
}

func termsRe(q string) *regexp.Regexp {
	var parts []string
	for _, t := range index.Terms(q) {
		parts = append(parts, regexp.QuoteMeta(t))
	}
	if len(parts) == 0 {
		return nil
	}
	return regexp.MustCompile("(?i)" + strings.Join(parts, "|"))
}

func (m *model) startSearch(seq int) tea.Cmd {
	if m.cancel != nil {
		m.cancel() // a newer query supersedes the running search
	}
	q := strings.TrimSpace(m.ed.String())
	if q == "" {
		m.rs, m.err, m.searching, m.shownSeq = nil, nil, false, seq
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.searching = true
	newest, search := m.newest, m.opt.Search
	return func() tea.Msg {
		t0 := time.Now()
		rs, err := search(ctx, q, newest)
		return resultsMsg{seq: seq, rs: rs, err: err, took: time.Since(t0)}
	}
}

// startAsk sends the question to the LLM (once, on enter).
func (m *model) startAsk() tea.Cmd {
	if m.cancel != nil {
		m.cancel()
	}
	q := strings.TrimSpace(m.ed.String())
	if q == "" {
		return nil
	}
	m.seq++
	seq := m.seq
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.searching, m.err = true, nil
	askFn := m.opt.Ask
	return func() tea.Msg {
		t0 := time.Now()
		searches, rs, best, err := askFn(ctx, q)
		return askMsg{seq: seq, question: q, searches: searches, rs: rs, best: best, err: err, took: time.Since(t0)}
	}
}

func (m *model) loadPreview() tea.Cmd {
	if len(m.rs) == 0 {
		return nil
	}
	path := m.rs[m.sel].Path
	width := m.width
	if p, ok := m.preview[path]; ok && m.pvWidth == width {
		_ = p
		return nil
	}
	return func() tea.Msg {
		data, err := os.ReadFile(path)
		if err != nil {
			return previewMsg{path: path, err: err}
		}
		d, names := msginfo.Readable(data, 64<<10)
		var b strings.Builder
		date := ""
		if d.Date > 0 {
			date = time.Unix(d.Date, 0).Format("2006-01-02 15:04")
		}
		fmt.Fprintf(&b, "From:    %s\nDate:    %s\nSubject: %s\n", d.From, date, d.Subject)
		if d.To != "" {
			fmt.Fprintf(&b, "To:      %s\n", d.To)
		}
		if len(names) > 0 {
			fmt.Fprintf(&b, "Files:   %s\n", strings.Join(names, ", "))
		}
		b.WriteString("\n" + d.Body)
		wrapped := ansi.Wrap(b.String(), max(20, width-2), "")
		return previewMsg{path: path, lines: strings.Split(wrapped, "\n")}
	}
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		if m.pvWidth != m.width {
			m.preview = map[string]previewMsg{}
			m.pvWidth = m.width
		}
		return m, m.loadPreview()
	case spinMsg:
		m.frame++
		return m, spin()
	case tickMsg:
		if msg.seq != m.seq {
			return m, nil // superseded by a later edit
		}
		return m, m.startSearch(msg.seq)
	case resultsMsg:
		if msg.seq < m.shownSeq || msg.seq != m.seq {
			return m, nil // stale
		}
		m.searching = false
		if msg.err != nil {
			if msg.err == context.Canceled {
				return m, nil
			}
			m.err = msg.err
			return m, nil
		}
		m.rs, m.err, m.took, m.shownSeq = msg.rs, nil, msg.took, msg.seq
		m.sel, m.top, m.pvScroll = 0, 0, 0
		return m, m.loadPreview()
	case askMsg:
		if msg.seq != m.seq || !m.ai {
			return m, nil // stale, or AI mode was left
		}
		m.searching = false
		if msg.err != nil {
			if msg.err != context.Canceled {
				m.err = msg.err
			}
			return m, nil
		}
		m.rs, m.err, m.took, m.shownSeq = msg.rs, nil, msg.took, msg.seq
		m.asked, m.searches, m.best = msg.question, msg.searches, msg.best
		m.highlightRe = termsRe(strings.Join(msg.searches, " "))
		m.sel, m.top, m.pvScroll = 0, 0, 0
		if len(m.rs) > 0 { // straight to the results
			m.ed.toNormal()
			m.inList = true
		}
		return m, m.loadPreview()
	case previewMsg:
		m.preview[msg.path] = msg
		return m, nil
	case openedMsg:
		if msg.err != nil {
			m.flash = "open failed: " + msg.err.Error()
			return m, nil
		}
		if msg.quit {
			m.done = true
			return m, tea.Quit
		}
		m.flash = "opened in neomutt"
		return m, nil
	case tea.KeyMsg:
		return m.key(msg)
	}
	return m, nil
}

func (m *model) listHeight() int {
	h := m.height - 3 // prompt, status, rule
	return max(3, h*2/5)
}

func (m *model) previewHeight() int {
	return max(0, m.height-3-m.listHeight()-1)
}

func (m *model) move(d int) tea.Cmd {
	if len(m.rs) == 0 {
		return nil
	}
	m.sel = min(max(0, m.sel+d), len(m.rs)-1)
	lh := m.listHeight()
	if m.sel < m.top {
		m.top = m.sel
	} else if m.sel >= m.top+lh {
		m.top = m.sel - lh + 1
	}
	m.pvScroll = 0
	return m.loadPreview()
}

func (m *model) open(keep bool) tea.Cmd {
	if len(m.rs) == 0 || m.opt.Open == nil {
		return nil
	}
	q, path, newest, open := m.ed.String(), m.rs[m.sel].Path, m.newest, m.opt.Open
	var shown []index.Result
	if m.ai {
		shown = m.rs
	}
	quit := !keep || !m.opt.KeepOpen
	m.flash = "opening…"
	return func() tea.Msg { return openedMsg{err: open(q, path, newest, shown), quit: quit} }
}

func (m *model) key(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	// Fast typing can arrive as one event with several runes; in normal
	// mode each one is a command.
	if m.ed.normal && k.Type == tea.KeyRunes && len(k.Runes) > 1 && !k.Paste {
		var cmds []tea.Cmd
		for i, r := range k.Runes {
			one := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}, Alt: k.Alt}
			_, cmd := m.key(one)
			cmds = append(cmds, cmd)
			if !m.ed.normal { // switched to insert: the rest is text
				rest := tea.KeyMsg{Type: tea.KeyRunes, Runes: k.Runes[i+1:]}
				if len(rest.Runes) > 0 {
					_, cmd = m.key(rest)
					cmds = append(cmds, cmd)
				}
				break
			}
		}
		return m, tea.Batch(cmds...)
	}
	m.flash = ""
	key := k.String()
	// keys that work in both modes
	switch key {
	case "ctrl+c":
		return m, tea.Quit
	case "enter":
		if m.ai && !m.inList && strings.TrimSpace(m.ed.String()) != m.asked {
			return m, m.startAsk() // a new question
		}
		if !m.inList { // from the query line to the results
			if !m.ed.normal {
				m.ed.toNormal()
			}
			m.inList = true
			return m, nil
		}
		return m, m.open(false)
	case "ctrl+o":
		return m, m.open(true)
	case "ctrl+s":
		return m, m.toggleAI()
	case "pgdown", "ctrl+f":
		if m.ed.normal || key == "pgdown" {
			m.pvScroll += max(1, m.previewHeight()-2)
			return m, nil
		}
	case "pgup", "ctrl+b":
		if m.ed.normal || key == "pgup" {
			m.pvScroll = max(0, m.pvScroll-max(1, m.previewHeight()-2))
			return m, nil
		}
	case "ctrl+d":
		if m.ed.normal {
			m.inList = true
			return m, m.move(m.listHeight() / 2)
		}
	case "ctrl+u":
		if m.ed.normal {
			m.inList = true
			return m, m.move(-m.listHeight() / 2)
		}
	}
	if m.ed.normal && m.inList {
		return m, m.listKey(key)
	}
	before := m.ed.String()
	var eff effect
	if m.ed.normal {
		switch key {
		case "J", "ctrl+e":
			m.pvScroll++
			return m, nil
		case "K", "ctrl+y":
			m.pvScroll = max(0, m.pvScroll-1)
			return m, nil
		}
		eff = m.ed.normalKey(key)
	} else {
		eff = m.ed.insertKey(key, k.Runes)
	}
	var cmd tea.Cmd
	switch eff {
	case effQuit:
		return m, tea.Quit
	case effDown:
		if m.ed.normal { // j on the query line: down into the results
			m.inList = true
		} else {
			cmd = m.move(1) // arrows / ctrl-n while typing
		}
	case effUp:
		if !m.ed.normal {
			cmd = m.move(-1)
		}
	case effFirst:
		m.inList = m.ed.normal
		cmd = m.move(-len(m.rs))
	case effLast:
		m.inList = m.ed.normal
		cmd = m.move(len(m.rs))
	}
	if m.ed.String() != before {
		return m, m.queryChanged()
	}
	return m, cmd
}

// toggleAI switches between live keyword search and AI mode. Entering AI
// mode asks the line right away (if any); later edits are asked with
// enter. Leaving it searches the line as typed.
func (m *model) toggleAI() tea.Cmd {
	if m.opt.Ask == nil {
		m.flash = "AI mode is off (no ask LLM configured)"
		return nil
	}
	m.ai = !m.ai
	m.asked, m.searches, m.err = "", nil, nil
	m.inList = false
	if m.ai {
		if m.cancel != nil {
			m.cancel()
		}
		m.rs, m.searching = nil, false
		m.highlightRe = nil
		m.ed.toInsert()
		m.ed.cur = len(m.ed.text)
		m.seq++
		return m.startAsk() // nil when the line is empty
	}
	return m.queryChanged()
}

// listKey handles normal-mode keys while the cursor is on the results.
func (m *model) listKey(key string) tea.Cmd {
	toQuery := func(pos string) tea.Cmd {
		m.inList = false
		switch pos {
		case "i":
			m.ed.toInsert()
		case "a", "A", "/":
			m.ed.toInsert()
			m.ed.cur = len(m.ed.text)
		case "I":
			m.ed.toInsert()
			m.ed.cur = m.ed.firstNonBlank()
		}
		return nil
	}
	if m.ed.pending == "g" {
		m.ed.pending = ""
		if key == "g" {
			return m.move(-len(m.rs))
		}
		return nil
	}
	switch key {
	case "j", "down", "ctrl+n":
		return m.move(1)
	case "k", "up", "ctrl+p":
		if m.sel == 0 { // above the first message: back to the query
			m.inList = false
			return nil
		}
		return m.move(-1)
	case "g":
		m.ed.pending = "g"
	case "G":
		return m.move(len(m.rs))
	case "J", "ctrl+e":
		m.pvScroll++
	case "K", "ctrl+y":
		m.pvScroll = max(0, m.pvScroll-1)
	case "i", "a", "A", "I", "/":
		return toQuery(key)
	case "esc":
		m.inList = false // back to the query line (normal mode)
	case "q":
		return tea.Quit
	}
	return nil
}

func (m *model) View() string {
	if m.done {
		return ""
	}
	w := m.width
	var b strings.Builder

	// query line
	mode := sInsert.Render(" INSERT ")
	switch {
	case m.ed.normal && m.inList:
		mode = sList.Render("  LIST  ")
	case m.ed.normal:
		mode = sNormal.Render(" NORMAL ")
		if m.ed.pending != "" {
			mode = sNormal.Render(" " + m.ed.pending + "… ")
		}
	}
	text := m.ed.text
	cur := min(m.ed.cur, len(text))
	var line strings.Builder
	line.WriteString(string(text[:cur]))
	switch {
	case m.inList:
		line.WriteString(string(text[cur:]))
	case cur < len(text):
		line.WriteString(sCursor.Render(string(text[cur])))
		line.WriteString(string(text[cur+1:]))
	default:
		line.WriteString(sCursor.Render(" "))
	}
	in := ""
	if m.opt.Scope != "" {
		in = " in " + m.opt.Scope
	}
	prompt := sPrompt.Render("search" + in + "›")
	if m.ai {
		prompt = sAIPrompt.Render("ask AI" + in + "›")
	}
	b.WriteString(ansi.Truncate(mode+" "+prompt+" "+line.String(), w, "…") + "\n")

	// status line
	var status string
	switch {
	case m.err != nil:
		status = sErr.Render(m.err.Error())
	case m.ai && m.searching:
		status = "asking AI…"
	case m.ai && m.asked == "":
		status = sDim.Render("type a question in any language · enter: ask")
	case m.ai && len(m.rs) == 0:
		status = "nothing found · " + sDim.Render(strings.Join(m.searches, " | "))
	case m.ai:
		status = fmt.Sprintf("%d/%d · %d best · %s · ", m.sel+1, len(m.rs), m.best, m.took.Round(100*time.Millisecond)) + sDim.Render(strings.Join(m.searches, " | "))
	case strings.TrimSpace(m.ed.String()) == "":
		status = sDim.Render("type to search · from: to: subject: account: folder: is:unread after:YYYY-MM-DD event:YYYY-MM-DD -word \"phrase\"")
	default:
		status = fmt.Sprintf("%d results · %s", len(m.rs), m.took.Round(time.Millisecond))
		if len(m.rs) > 0 {
			status = fmt.Sprintf("%d/%d · %s", m.sel+1, len(m.rs), m.took.Round(time.Millisecond))
		}
	}
	if m.searching {
		status = spinner[m.frame%len(spinner)] + " " + status
	}
	hint := "enter/↓: results · ctrl-s AI"
	switch {
	case m.ed.normal && m.inList:
		hint = "j/k move · enter open · ctrl-o keep · i or / edit · ctrl-s AI · q quit"
	case m.ed.normal:
		hint = "j/enter: results · i edit · ctrl-s AI · q quit"
	case m.ai:
		hint = "enter: ask · ctrl-s: back to search"
	}
	if m.ai {
		hint = strings.Replace(hint, "ctrl-s AI", "ctrl-s search", 1)
	}
	right := sDim.Render(hint)
	if m.flash != "" {
		right = sMark.Render(m.flash)
	}
	gap := max(1, w-ansi.StringWidth(status)-ansi.StringWidth(right))
	b.WriteString(ansi.Truncate(status+strings.Repeat(" ", gap)+right, w, "…") + "\n")

	// results
	lh := m.listHeight()
	for i := m.top; i < m.top+lh; i++ {
		if i >= len(m.rs) {
			b.WriteString("\n")
			continue
		}
		weak := m.ai && i >= m.best // below the best matches: dimmed
		b.WriteString(m.row(m.rs[i], i == m.sel, m.inList, weak, w) + "\n")
	}

	// preview
	b.WriteString(sRule.Render(strings.Repeat("─", w)) + "\n")
	ph := m.previewHeight()
	var lines []string
	if len(m.rs) > 0 {
		if p, ok := m.preview[m.rs[m.sel].Path]; ok {
			if p.err != nil {
				lines = []string{sErr.Render(p.err.Error())}
			} else {
				lines = p.lines
			}
		}
	}
	m.pvScroll = min(m.pvScroll, max(0, len(lines)-ph))
	for i := 0; i < ph; i++ {
		j := m.pvScroll + i
		if j < len(lines) {
			b.WriteString(m.previewLine(lines[j], j, w))
		}
		if i < ph-1 {
			b.WriteString("\n")
		}
	}
	return b.String()
}

var hdrRe = regexp.MustCompile(`^(From|Date|Subject|To|Files):(\s+)`)

func (m *model) previewLine(l string, n, w int) string {
	if n < 6 {
		if loc := hdrRe.FindStringSubmatchIndex(l); loc != nil {
			l = sHdrName.Render(l[:loc[3]+1]) + l[loc[3]+1:]
		}
	}
	if m.highlightRe != nil {
		l = m.highlightRe.ReplaceAllStringFunc(l, func(s string) string { return sMark.Render(s) })
	}
	return ansi.Truncate(l, w, "")
}

func (m *model) row(r index.Result, sel, active, weak bool, w int) string {
	unread := !strings.Contains(r.Flags, "S")
	text := lipgloss.NewStyle()
	if unread {
		text = sBold
	}
	if weak {
		text = sDim
	}
	mark, markSt := "  ", lipgloss.NewStyle()
	if r.Semantic {
		mark, markSt = "≈ ", sSem
	}
	snip := strings.NewReplacer("[", "", "]", "", "\t", " ").Replace(r.Snippet)
	type seg struct {
		s  string
		st lipgloss.Style
	}
	segs := []seg{
		{mark, markSt},
		{r.When().Format("2006-01-02") + " ", sDim},
		{pad(r.Account, 10) + " ", sAcct},
		{pad(fromName(r.From), 20) + " ", text},
		{strings.ReplaceAll(r.Title(), "\t", " "), text},
	}
	if snip != "" {
		segs = append(segs, seg{"  " + snip, sDim})
	}
	// Every segment carries the selection background itself: a styled
	// segment ends with a reset, which would clear an outer background.
	var bg lipgloss.Style
	lead := " "
	if sel {
		bg = sSel
		lead = sDim.Render("▌")
		if active {
			bg = sSelActive
			lead = sMark.Render("▌")
		}
	}
	paint := func(st lipgloss.Style, s string) string {
		if sel {
			st = st.Background(bg.GetBackground())
		}
		return st.Render(s)
	}
	var b strings.Builder
	room := w - 1
	for _, sg := range segs {
		if room <= 0 {
			break
		}
		t := sg.s
		if ansi.StringWidth(t) > room {
			t = ansi.Truncate(t, room, "…")
		}
		room -= ansi.StringWidth(t)
		b.WriteString(paint(sg.st, t))
	}
	if sel && room > 0 {
		b.WriteString(paint(lipgloss.NewStyle(), strings.Repeat(" ", room)))
	}
	return lead + b.String()
}

func pad(s string, n int) string {
	s = ansi.Truncate(s, n, "…")
	return s + strings.Repeat(" ", max(0, n-ansi.StringWidth(s)))
}

func fromName(s string) string {
	if i := strings.Index(s, " <"); i > 0 {
		return strings.Trim(s[:i], `"`)
	}
	return s
}
