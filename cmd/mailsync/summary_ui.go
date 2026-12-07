package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/drselump14/mailsync/internal/actlog"
	"github.com/drselump14/mailsync/internal/archive"
	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/newsletter"
	"github.com/drselump14/mailsync/internal/spam"
	"github.com/drselump14/mailsync/internal/summary"
)

// sumState is the S pane, under the list: the unread mail of the list
// summed up by a local model, each with a next step to accept (archive,
// open, todo), and an overview. The daemon sums up new mail as it comes
// (summary.auto), so most lines are in the cache already.
type sumState struct {
	gen      int
	query    string // the list it is for ("" = the Inbox)
	all      bool   // nothing was unread: the list's mail, read or not
	rows     []sumRow
	overview string
	err      string
	done     bool
}

type sumRow struct {
	from, subject, id, account, path string
	important                        bool
	line                             summary.Line
	failed                           bool
	acted                            string // "archived", "todo", "opened": what was done with it here
	change                           string // the step the reader chose instead (←/→)
	skip                             bool   // unchecked (space): left out of Y
}

// sumActions is the order ←/→ goes through the steps.
var sumCycle = []string{summary.Archive, summary.Todo, summary.Open, summary.Unsub, summary.Spam}

// action is the step to take: the reader's choice, else the suggestion.
func (r *sumRow) action() string {
	if r.change != "" {
		return r.change
	}
	return r.suggested()
}

// changed: the reader chose another step than the one suggested.
func (r *sumRow) changed() bool { return r.change != "" && r.change != r.suggested() }

// suggested is the step suggested: the model's, else by category.
func (r *sumRow) suggested() string {
	if r.line.Action != "" {
		return r.line.Action
	}
	if r.important {
		return summary.Open
	}
	return summary.Archive
}

type (
	mailSumLine struct {
		gen, i int
		line   summary.Line
		err    error
	}
	mailSumOverview struct {
		gen  int
		text string
		err  error
	}
)

var (
	muSumArch = muBase.Foreground(c("2"))
	muSumOpen = muBase.Foreground(c("39"))
	muSumTodo = muBase.Foreground(c("208")).Bold(true)
	muSumDone = muBase.Foreground(c("240"))
	muSumSpam = muBase.Foreground(c("196")).Bold(true)
	// The pane's bar: bright when it has the keys, grey when the list has.
	muPaneOn   = lipgloss.NewStyle().Foreground(c("0")).Background(c("6"))
	muPaneOnHi = muPaneOn.Bold(true)
	muPaneOff  = lipgloss.NewStyle().Foreground(c("240")).Background(c("0"))
	// Box borders: heavy cyan around the panel with the keys, thin grey
	// around the other.
	muBoxOn  = muBase.Foreground(c("6")).Bold(true)
	muBoxOff = muBase.Foreground(c("240"))
	muSumUns = muBase.Foreground(c("141"))
)

func actStyle(a string) lipgloss.Style {
	switch a {
	case summary.Todo:
		return muSumTodo
	case summary.Open:
		return muSumOpen
	case summary.Spam:
		return muSumSpam
	case summary.Unsub:
		return muSumUns
	}
	return muSumArch
}

func (m *mailModel) summarizer() *summary.Summer {
	if m.summer == nil {
		m.summer = summary.New(m.cfg.Summary, summary.CachePath(m.cfg))
	}
	return m.summer
}

// inInbox: the list is the Inbox (every account's, or one account's
// INBOX from the picker). Summaries are for it only: other folders and
// searches show no pane and sum nothing up.
func (m *mailModel) inInbox() bool {
	q := strings.ToLower(m.query)
	return q == "" || strings.HasSuffix(q, " folder:inbox") || strings.HasSuffix(q, ` folder:"inbox"`)
}

// sumOn: the inbox summary pane is shown under the full-width list.
func (m *mailModel) sumOn() bool {
	return m.sum != nil && m.inInbox() && !m.reading && !m.attMode && m.comp == nil
}

// sumSide: an Inbox mail is open, its summary and next step under its
// preview, the pane shown or not (y takes the step either way).
func (m *mailModel) sumSide() bool {
	return m.inInbox() && m.reading && !m.attMode && m.comp == nil
}

// sumErr is why the summary has nothing ("" if it has, or is hidden).
func (m *mailModel) sumErr() string {
	if m.sum == nil {
		return ""
	}
	return m.sum.err
}

// sumPaneHeight is the rows the inbox summary pane takes (bar included).
func (m *mailModel) sumPaneHeight() int {
	if !m.sumOn() {
		return 0
	}
	if m.sum.err != "" { // the model is down: a line, not half the screen
		return 3
	}
	return max(8, (m.height-2)*2/5)
}

// sumRowIn is the row of a list item in the summary's set (the mail the
// overview is of), if it is one of them.
func (m *mailModel) sumRowIn(it *mailItem) (int, *sumRow) {
	if m.sum == nil || it == nil {
		return -1, nil
	}
	for i := range m.sum.rows {
		r := &m.sum.rows[i]
		if r.account == it.Account && ((r.id != "" && r.id == it.ID) || r.path == it.Path) {
			return i, r
		}
	}
	return -1, nil
}

// sumRowOf is a list item's summary row: in the set, else one of the
// others (read mail beside unread, past summary.max) from the cache the
// daemon fills, or summed up on demand (sumAuto) once selected.
func (m *mailModel) sumRowOf(it *mailItem) (int, *sumRow) {
	if i, r := m.sumRowIn(it); r != nil || it == nil {
		return i, r
	}
	k := it.Account + "\x00" + it.ID
	if r := m.sumExtra[k]; r != nil {
		return -1, r
	}
	if l, ok := m.summarizer().Cached(it.ID); ok {
		if m.sumExtra == nil {
			m.sumExtra = map[string]*sumRow{}
		}
		r := newSumRow(it)
		r.line = l
		m.sumExtra[k] = &r
		return -1, &r
	}
	return -1, nil
}

type mailSumExtra struct {
	key  string
	line summary.Line
	err  error
}

// sumExtraCmd sums up the selected mail when it has no line anywhere.
func (m *mailModel) sumExtraCmd() tea.Cmd {
	it := m.selected()
	if it == nil || it.ID == "" || m.sumErr() != "" {
		return nil
	}
	if _, r := m.sumRowOf(it); r != nil {
		return nil
	}
	k := it.Account + "\x00" + it.ID
	if m.sumExtra == nil {
		m.sumExtra = map[string]*sumRow{}
	}
	r := newSumRow(it) // empty line: "summing up…" until it comes
	m.sumExtra[k] = &r
	z, id, path := m.summarizer(), it.ID, it.Path
	return func() tea.Msg {
		l, err := z.Mail(context.Background(), id, path)
		return mailSumExtra{key: k, line: l, err: err}
	}
}

func (m *mailModel) gotSumExtra(msg mailSumExtra) {
	r := m.sumExtra[msg.key]
	if r == nil {
		return
	}
	if msg.err != nil {
		r.failed, r.line = true, summary.Line{Text: "(" + msg.err.Error() + ")"}
		return
	}
	r.line = msg.line
}

// sumAuto keeps the pane up with the list while it is wanted: a summary
// for a list just opened, and new mail added to the one shown.
func (m *mailModel) sumAuto() tea.Cmd {
	if m.sumSide() { // an open mail: its line, if it has none yet
		return m.sumExtraCmd()
	}
	if !m.inInbox() { // kept for the way back; nothing summed up here
		return nil
	}
	if !m.sumWant || m.comp != nil || m.reading || m.pick {
		return nil
	}
	if m.sum == nil || m.sum.query != m.query {
		key := fmt.Sprintf("%s\x00%d", m.query, len(m.items))
		if m.sum == nil && m.sumTried == key {
			return nil
		}
		m.sumTried = key
		cmd := m.startSummary(true)
		if m.sum != nil && m.sumFocusFirst {
			m.sumFocus, m.sumFocusFirst = true, false
		}
		return cmd
	}
	for i := range m.items {
		if it := &m.items[i]; it.Unread {
			if _, r := m.sumRowIn(it); r == nil {
				return m.extendSummary()
			}
		}
	}
	return m.sumExtraCmd()
}

// extendSummary adds the list's new unread mail to the summary shown,
// keeping what was done with the others; the overview is made again.
func (m *mailModel) extendSummary() tea.Cmd {
	old, z := m.sum, m.summarizer()
	m.sumGen++
	s := &sumState{gen: m.sumGen, query: old.query, all: old.all}
	for i := range m.items {
		it := &m.items[i]
		_, r := m.sumRowIn(it)
		switch {
		case r != nil:
			s.rows = append(s.rows, *r)
		case it.Unread && len(s.rows) < z.Max():
			s.rows = append(s.rows, newSumRow(it))
		}
	}
	m.sum = s
	return m.sumNext()
}

func newSumRow(it *mailItem) sumRow {
	return sumRow{from: fromName(it.From), subject: it.Subject, id: it.ID, account: it.Account,
		path: it.Path, important: it.cat == newsletter.Important}
}

// startSummary sums up the unread mail of the list shown (quiet: no
// message when there is nothing to sum up).
func (m *mailModel) startSummary(quiet bool) tea.Cmd {
	if !m.inInbox() {
		if !quiet {
			m.setFlash("the summary is for the Inbox only", false)
		}
		return nil
	}
	z := m.summarizer()
	m.sumGen++
	s := &sumState{gen: m.sumGen, query: m.query}
	add := func(unreadOnly bool) {
		for _, it := range m.items {
			if unreadOnly && !it.Unread {
				continue
			}
			if len(s.rows) == z.Max() {
				break
			}
			s.rows = append(s.rows, newSumRow(&it))
		}
	}
	if add(true); len(s.rows) == 0 { // inbox zero of unread: the mail shown instead
		s.all = true
		add(false)
	}
	if len(s.rows) == 0 {
		m.sum = nil
		if !quiet {
			m.setFlash("no mail here to sum up", false)
		}
		return nil
	}
	m.sum, m.scroll = s, 0
	if _, r := m.sumRowIn(m.selected()); r == nil { // start on the first mail summed up
		m.sumGoto(0)
	}
	return m.sumNext()
}

// sumNext fills what the cache knows, then asks for the next line, or
// the overview once every line is there.
func (m *mailModel) sumNext() tea.Cmd {
	s := m.sum
	if s == nil || s.err != "" {
		return nil
	}
	z := m.summarizer()
	for i := range s.rows {
		r := &s.rows[i]
		if r.line.Text != "" || r.failed {
			continue
		}
		if l, ok := z.Cached(r.id); ok {
			r.line = l
			continue
		}
		gen, path, id := s.gen, r.path, r.id
		return func() tea.Msg {
			l, err := z.Mail(context.Background(), id, path)
			if errors.Is(err, summary.ErrMoved) {
				return mailSumLine{gen: gen, i: i, line: summary.Line{Text: "(" + err.Error() + ")"}}
			}
			return mailSumLine{gen: gen, i: i, line: l, err: err}
		}
	}
	if len(s.rows) < 2 || s.overview != "" {
		s.done = true
		return nil
	}
	var items []summary.OvItem
	for _, r := range s.rows {
		if r.line.Text != "" && !r.failed {
			items = append(items, summary.OvItem{ID: r.id, From: r.from, Important: r.important, Line: r.line})
		}
	}
	if t, ok := z.CachedOverview(items); ok { // made by the daemon already
		s.overview, s.done = t, true
		return nil
	}
	gen := s.gen
	return func() tea.Msg {
		t, err := z.Overview(context.Background(), items)
		return mailSumOverview{gen: gen, text: t, err: err}
	}
}

func (m *mailModel) gotSumLine(msg mailSumLine) tea.Cmd {
	s := m.sum
	if s == nil || s.gen != msg.gen || msg.i >= len(s.rows) {
		return nil
	}
	if msg.err != nil {
		if summary.IsDown(msg.err) {
			s.err = "the local model is not running (start it: osaurus serve)"
			return nil
		}
		s.rows[msg.i].failed = true
		s.rows[msg.i].line = summary.Line{Text: "(" + msg.err.Error() + ")"}
	} else {
		s.rows[msg.i].line = msg.line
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

// sumKey handles the keys of the summary pane; ok false: not one of them.
func (m *mailModel) sumKey(k string) (cmd tea.Cmd, ok bool) {
	if m.reading { // the open mail: its step, nothing of the pane's
		switch k {
		case "y", "e", "t", "U", "X":
		default:
			return nil, false
		}
	}
	switch k {
	case "q": // quits, as from the list
		return tea.Quit, true
	case "S": // hidden until S
		m.sum, m.sumScroll, m.sumWant, m.sumFocus = nil, 0, false, false
		return nil, true
	case "tab", "esc": // back to the list
		m.sumFocus = false
		return nil, true
	case "j", "down", "ctrl+n":
		m.sumMove(1)
		return nil, true
	case "k", "up", "ctrl+p":
		m.sumMove(-1)
		return nil, true
	case "N":
		m.sumScroll += max(1, m.sumPaneHeight()-3)
		return nil, true
	case "P":
		m.sumScroll = max(0, m.sumScroll-max(1, m.sumPaneHeight()-3))
		return nil, true
	case "Y":
		m.confirmBatch = m.batch()
		if m.confirmBatch == nil {
			m.setFlash("no checked suggestion to take at once (space checks one; open ones are read one by one)", false)
		}
		return nil, true
	case " ", "space":
		m.sumCheck(false)
		return nil, true
	case "a":
		m.sumCheck(true)
		return nil, true
	case "l", "right":
		m.sumChange(1)
		return nil, true
	case "h", "left":
		m.sumChange(-1)
		return nil, true
	case "e", "t", "o", "U", "X": // the pane plans: the step, not the mail (y/Y take it)
		if !m.reading {
			m.sumSet(map[string]string{"e": summary.Archive, "t": summary.Todo, "o": summary.Open, "U": summary.Unsub, "X": summary.Spam}[k])
			return nil, true
		}
	case "y", "enter":
	default:
		return nil, false
	}
	if m.reading {
		defer func() { cmd = tea.Batch(cmd, m.readLater()) }() // moved on to the next mail: read
	}
	it := m.selected()
	if it == nil {
		return nil, true
	}
	i, r := m.sumRowOf(it)
	m.accepting = k == "y"
	defer func() { m.accepting = false }()
	act := map[string]string{"e": summary.Archive, "t": summary.Todo, "enter": summary.Open, "U": summary.Unsub, "X": summary.Spam}[k]
	if k == "y" {
		if r == nil || r.line.Text == "" || r.failed {
			m.setFlash("no suggestion for this mail yet (e/t/o/U/X set a step; enter opens it)", false)
			return nil, true
		}
		act = r.action()
	}
	switch act {
	case summary.Archive:
		cmd = m.archive()
		if m.flashErr || strings.HasPrefix(m.flash, "not in") {
			return cmd, true
		}
		if r != nil {
			r.acted = "archived"
		}
		m.sumAdvance(i)
	case summary.Todo:
		what := "todo"
		if flagged(it) {
			what = "done"
		}
		cmd = m.todoToggle(it)
		if m.flashErr {
			return cmd, true
		}
		if r != nil {
			r.acted = what
		}
		m.sumAdvance(i)
	case summary.Open:
		m.logAction(m.event(it, actlog.Open))
		if r != nil {
			r.acted = "opened"
		}
		m.reading, m.scroll = true, 0
		cmd = m.readLater()
	case summary.Unsub: // asks first; once done the mail is archived
		if m.askUnsubscribe(it) {
			m.unsubArchive = it.Path
		}
	case summary.Spam:
		cp := *it
		m.confirmSpam, m.spamEv = &cp, m.event(it, actlog.Spam)
	}
	return cmd, true
}

// todo flags the mail (Starred in Gmail) and marks it read.
func (m *mailModel) todo(it *mailItem) error {
	flags := maildir.FlagsOf(filepath.Base(it.Path))
	if !strings.ContainsRune(flags, 'F') {
		np, err := maildir.RenameFlags(it.Path, maildir.NormFlags(flags+"F"))
		if err != nil {
			return err
		}
		m.movedPath(it, np)
	}
	if err := m.setRead(it, true); err != nil {
		return err
	}
	m.sig = m.signature()
	return nil
}

// sumGoto selects the list item of row i.
func (m *mailModel) sumGoto(i int) bool {
	r := &m.sum.rows[i]
	for j := range m.items {
		it := &m.items[j]
		if it.Account == r.account && ((r.id != "" && r.id == it.ID) || r.path == it.Path) {
			m.move(j - m.cur)
			return true
		}
	}
	return false
}

// sumMove selects the next (d 1) or previous (-1) mail of the summary,
// going round at either end.
func (m *mailModel) sumMove(d int) {
	order := m.sumOrder()
	i, _ := m.sumRowIn(m.selected())
	at := -1
	for k, j := range order {
		if j == i {
			at = k
		}
	}
	n := len(order)
	if at < 0 && d < 0 {
		at = n
	}
	for step := 1; step <= n; step++ { // round: past the last back to the first
		if m.sumGoto(order[((at+d*step)%n+n)%n]) {
			return
		}
	}
}

// sumGroups is the order the steps are listed in.
var sumGroups = []string{summary.Todo, summary.Open, summary.Unsub, summary.Spam, summary.Archive}

// sumOrder is the rows as Next steps lists them: by step, then those
// still being summed up, then those done.
func (m *mailModel) sumOrder() []int {
	var out, pending, done []int
	for _, a := range sumGroups {
		for i := range m.sum.rows {
			r := &m.sum.rows[i]
			if r.acted == "" && r.line.Text != "" && !r.failed && r.action() == a {
				out = append(out, i)
			}
		}
	}
	for i := range m.sum.rows {
		r := &m.sum.rows[i]
		switch {
		case r.acted != "":
			done = append(done, i)
		case r.line.Text == "" || r.failed:
			pending = append(pending, i)
		}
	}
	return append(append(out, pending...), done...)
}

// sumCheck checks or unchecks the selected row (space); all: every row
// (a), checked unless all are checked already.
func (m *mailModel) sumCheck(all bool) {
	if all {
		on := false
		for i := range m.sum.rows {
			if m.sum.rows[i].skip {
				on = true
			}
		}
		for i := range m.sum.rows {
			m.sum.rows[i].skip = !on
		}
		if on {
			m.setFlash("every suggestion checked", false)
		} else {
			m.setFlash("every suggestion unchecked: space checks one", false)
		}
		return
	}
	_, r := m.sumRowIn(m.selected())
	if r == nil || r.acted != "" {
		return
	}
	r.skip = !r.skip
	m.sumMove(1)
}

// sumChange moves the selected row's step to the next (d 1) or previous
// (-1) one; back on the suggestion it is no longer a change.
func (m *mailModel) sumChange(d int) {
	_, r := m.sumRowIn(m.selected())
	if r == nil || r.acted != "" || r.line.Text == "" || r.failed {
		m.setFlash("no suggestion to change here", false)
		return
	}
	k := 0
	for i, a := range sumCycle {
		if a == r.action() {
			k = i
		}
	}
	r.change = sumCycle[(k+d+len(sumCycle))%len(sumCycle)]
	if !r.changed() {
		r.change = ""
	}
	r.skip = false
}

// sumSet makes a the step of the selected mail, as ←/→ would.
func (m *mailModel) sumSet(a string) {
	_, r := m.sumRowIn(m.selected())
	if r == nil || r.acted != "" || r.line.Text == "" || r.failed {
		m.setFlash("no suggestion to change here", false)
		return
	}
	r.change = a
	if !r.changed() {
		r.change = ""
	}
	r.skip = false
	m.sumMove(1)
}

// sumAdvance moves to the next mail summed up and not dealt with, after
// row from (-1: from the start).
func (m *mailModel) sumAdvance(from int) {
	s := m.sum
	if s == nil { // the pane hidden: the open mail only
		return
	}
	for k := 1; k <= len(s.rows); k++ {
		i := (from + k + len(s.rows)) % len(s.rows)
		if s.rows[i].acted == "" && m.sumGoto(i) {
			m.scroll = 0
			return
		}
	}
	m.setFlash(m.flash+" · every mail of the summary dealt with (S closes it)", false)
}

// sumRight draws the right panel of an open mail: its preview, then the
// mail summed up right above the step suggested and the keys.
func (m *mailModel) sumRight(w, h int) []string {
	info := " Summary"
	if s := m.sum; s != nil {
		n := 0
		for _, r := range s.rows {
			if r.line.Text != "" {
				n++
			}
		}
		info = fmt.Sprintf(" Summary · %d unread", len(s.rows))
		if s.all {
			info = fmt.Sprintf(" Summary · %d mails (none unread)", len(s.rows))
		}
		if !s.done && s.err == "" {
			info += fmt.Sprintf(" · %d/%d…", n, len(s.rows))
		}
	}
	if model := m.summarizer().Model(); model != "" {
		info += " · " + model
	}
	// The preview fills the top; the summary sits right above the step
	// suggested, at the bottom.
	bottom := []string{fill(muOther.Render(ansi.Truncate(info, w, "…")), w, muHdr)}
	bottom = append(bottom, m.sumDetail(w)...)
	bottom = append(bottom, muSep.Render(strings.Repeat("┄", w)))
	bottom = append(bottom, m.sumActions(w)...)
	mid := max(0, h-len(bottom))
	var body []string
	if it := m.selected(); it != nil {
		body = m.previewLines(it, w)
	}
	m.scroll = min(m.scroll, max(0, len(body)-mid))
	body = body[m.scroll:]
	var out []string
	for i := 0; i < mid; i++ {
		l := ""
		if i < len(body) {
			l = body[i]
		}
		out = append(out, l)
	}
	return append(out, bottom...)
}

func sumWrap(text, indent string, w int, st interface{ Render(...string) string }) []string {
	var out []string
	for _, l := range strings.Split(ansi.Wrap(clean(text), max(10, w-ansi.StringWidth(indent)), ""), "\n") {
		out = append(out, st.Render(ansi.Truncate(indent+l, w, "…")))
	}
	return out
}

// sumDetail: the selected mail summed up, and what to do with it.
func (m *mailModel) sumDetail(w int) []string {
	if e := m.sumErr(); e != "" {
		return sumWrap(e, " ", w, muErr)
	}
	_, r := m.sumRowOf(m.selected())
	if r == nil {
		return sumWrap("no summary for this mail (no Message-ID)", " ", w, muRead)
	}
	out := []string{muUnread.Render(ansi.Truncate(" "+clean(r.from)+": "+clean(r.subject), w, "…"))}
	switch {
	case r.line.Text == "":
		return append(out, muRead.Render("   summing up…"))
	case r.failed:
		return append(out, sumWrap(r.line.Text, "   ", w, muErr)...)
	}
	return append(out, sumWrap(r.line.Text, "   ", w, muBase)...)
}

// sumActions: the step suggested for the selected mail, and the keys.
func (m *mailModel) sumActions(w int) []string {
	keys := "set step: e:archive  t:todo  o:open  U:unsubscribe  X:spam  ·  enter:open"
	if m.reading {
		keys = "e:archive  t:todo  U:unsubscribe  X:spam  q:close"
	}
	_, r := m.sumRowOf(m.selected())
	switch {
	case r == nil || r.line.Text == "" || r.failed || m.sumErr() != "":
		return sumWrap(keys, " ", w, muRead)
	case r.acted != "" && r.acted != "opened": // opened: still to deal with
		return append([]string{muSumDone.Render(" done: " + r.acted)}, sumWrap(keys, " ", w, muRead)...)
	}
	a := r.action()
	guess := ""
	if r.line.Action == "" {
		guess = " (by category)"
	}
	head := muBase.Render(" suggested: ") + actStyle(a).Render(strings.ToUpper(a)) + muRead.Render(guess) + muBase.Render("   y: accept")
	return append([]string{head}, sumWrap(keys, " ", w, muRead)...)
}

// sumOverviewLines: the overview of all of them, "Needs you" in bold.
func (m *mailModel) sumOverviewLines(w int) []string {
	s := m.sum
	switch {
	case s.overview != "":
		var out []string
		for _, p := range strings.Split(s.overview, "\n") {
			if strings.TrimSpace(p) == "" {
				continue
			}
			st := muBase
			if strings.HasPrefix(strings.ToLower(p), "needs you") {
				st = muUnread
			}
			out = append(out, sumWrap(p, " ", w, st)...)
		}
		return out
	case s.err != "":
		return nil
	case len(s.rows) < 2:
		return []string{muRead.Render(" (one mail: no overview)")}
	}
	return []string{muRead.Render(" overview once every mail is summed up…")}
}

// sumLabel is the list's label column for a mail of the summary.
func (m *mailModel) sumLabel(it *mailItem) (string, lipgloss.Style, bool) {
	if m.sum == nil { // the pane hidden: no labels
		return "", lipgloss.Style{}, false
	}
	_, r := m.sumRowOf(it)
	if r == nil || r.line.Text == "" || r.failed {
		return "", lipgloss.Style{}, false
	}
	if r.acted != "" {
		return "done ", muSumDone, true
	}
	a := r.action()
	return pad(map[string]string{summary.Archive: "arch", summary.Open: "open", summary.Todo: "todo", summary.Unsub: "unsb", summary.Spam: "spam"}[a], 5), actStyle(a), true
}

// askUnsubscribe asks y/n to unsubscribe from the mail's sender; false:
// the mail has no unsubscribe link.
func (m *mailModel) askUnsubscribe(it *mailItem) bool {
	data, err := os.ReadFile(it.Path)
	if err != nil {
		m.setFlash(err.Error(), true)
		return false
	}
	info := newsletter.Detect(data)
	if info.Method() == "" {
		m.setFlash("no unsubscribe link in this mail", true)
		return false
	}
	m.confirm = &newsletter.Sender{Addr: it.addr, Name: fromName(it.From), Info: info}
	e := m.event(it, actlog.Unsubscribe)
	m.unsubEv = &e
	return true
}

type mailSpamDone struct {
	path, account, subject, folder string
	ev                             actlog.Event
	err                            error
}

// reportSpam moves the mail to the account's spam folder on the server.
func (m *mailModel) reportSpam(it mailItem, ev actlog.Event) tea.Cmd {
	cfg := m.cfg
	return func() tea.Msg {
		d := mailSpamDone{path: it.Path, account: it.Account, subject: it.Subject, ev: ev}
		if it.acct == nil {
			d.err = errors.New("no account for this mail")
			return d
		}
		d.folder, d.err = spam.Report(context.Background(), cfg, it.acct, it.Path)
		return d
	}
}

// sumDone records what was done with the mail at path (a summary row) and
// moves on to the next; do, when given, acts on the mail first.
func (m *mailModel) sumDone(path, what string, do func(*mailItem) tea.Cmd) tea.Cmd {
	var cmd tea.Cmd
	if do != nil {
		for i := range m.items {
			if m.items[i].Path == path {
				m.move(i - m.cur)
				cmd = do(&m.items[i])
				break
			}
		}
	}
	if m.sum == nil {
		return cmd
	}
	for i := range m.sum.rows {
		if m.sum.rows[i].path == path {
			m.sum.rows[i].acted = what
			m.sumAdvance(i)
			break
		}
	}
	return cmd
}

// sumPane draws the inbox summary under the list: the overview of all the
// mail summed up beside the next steps, grouped (todo, open, unsubscribe,
// spam, archive), with the selected mail's line.
func (m *mailModel) sumPane(w, h int) []string {
	info, body := m.sumPaneBody(w-2, h-2)
	return boxed(info, body, w, m.sumFocus)
}

// sumPaneBody is the pane's title and its h lines, w wide.
func (m *mailModel) sumPaneBody(w, h int) (string, []string) {
	s := m.sum
	n := 0
	for _, r := range s.rows {
		if r.line.Text != "" {
			n++
		}
	}
	info := fmt.Sprintf(" Inbox summary · %d unread", len(s.rows))
	if s.all {
		info = fmt.Sprintf(" Inbox summary · %d mails (none unread)", len(s.rows))
	}
	if model := m.summarizer().Model(); model != "" {
		info += " · " + model
	}
	if !s.done && s.err == "" {
		info += fmt.Sprintf(" · summing up %d/%d…", n, len(s.rows))
	}
	if m.sumFocus {
		info = " SUMMARY ◀ keys here ·" + info + " · tab: list"
	} else {
		info += " · tab: focus"
	}
	var out []string
	body := h
	if s.err != "" {
		for _, l := range sumWrap(s.err, " ", w, muErr) {
			out = append(out, fill(l, w, muBase))
		}
		return info, padLines(out, h, w)
	}
	var left, right []string
	lw, rw := w, w
	if w >= 100 {
		lw = w * 9 / 20
		rw = w - lw - 3
	}
	left = append([]string{muSideHead.Render(" Overview")}, m.sumOverviewLines(lw)...)
	right = m.sumSteps(rw)
	if c := m.sumCurLine; c >= 0 && m.sumFocus { // the selected step in sight
		if c >= m.sumScroll+body {
			m.sumScroll = c - body + 1
		} else if c < m.sumScroll {
			m.sumScroll = c
		}
	}
	if w < 100 { // stacked: the steps, then the overview
		lines := append(right, "")
		lines = append(lines, left...)
		m.sumScroll = min(m.sumScroll, max(0, len(lines)-body))
		for _, l := range lines[m.sumScroll:] {
			out = append(out, fill(l, w, muBase))
		}
		return info, padLines(out, h, w)
	}
	m.sumScroll = min(m.sumScroll, max(0, max(len(left), len(right))-body))
	sep := muSep.Render("│")
	for i := m.sumScroll; i < m.sumScroll+body; i++ {
		l, r := "", ""
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			r = right[i]
		}
		out = append(out, fill(l, lw, muBase)+muBase.Render(" ")+sep+muBase.Render(" ")+fill(r, rw, muBase))
	}
	return info, out
}

func padLines(out []string, h, w int) []string {
	for len(out) < h {
		out = append(out, fill("", w, muBase))
	}
	return out[:h]
}

// sumSteps: the selected mail's line and step, then every step suggested,
// grouped, with the mail it is for.
func (m *mailModel) sumSteps(w int) []string {
	var out []string
	m.sumCurLine = -1
	_, cur := m.sumRowIn(m.selected())
	if _, r := m.sumRowOf(m.selected()); r != nil && r.line.Text != "" {
		st := muUnread
		if m.sumFocus {
			st = muSel
		}
		out = append(out, fill(st.Render(ansi.Truncate(" ▶ "+clean(r.from)+": "+clean(r.subject), w, "…")), w, st))
		out = append(out, sumWrap(r.line.Text, "   ", w, muBase)...)
		switch {
		case r.acted != "":
			out = append(out, muSumDone.Render("   done: "+r.acted))
		case !r.failed:
			l := muBase.Render("   → ") + actStyle(r.action()).Render(strings.ToUpper(r.action()))
			if r.changed() {
				l += muRead.Render(" ✎ was " + strings.ToUpper(r.suggested()))
			}
			if r.skip {
				l += muRead.Render("  (unchecked)")
			}
			l += muRead.Render("   y: take  e/t/o/U/X: set  space: check")
			out = append(out, ansi.Truncate(l, w, "…"))
		}
		out = append(out, "")
	}
	var rows []*sumRow
	pending, done, checked := 0, 0, 0
	for _, i := range m.sumOrder() {
		r := &m.sum.rows[i]
		switch {
		case r.acted != "":
			done++
		case r.line.Text == "" || r.failed:
			pending++
		default:
			rows = append(rows, r)
			if !r.skip {
				checked++
			}
		}
	}
	head := muSideHead.Render(" Next steps")
	if len(rows) > 0 {
		head += muRead.Render(fmt.Sprintf("  · %d of %d checked", checked, len(rows)))
	}
	if done > 0 {
		head += muSumDone.Render(fmt.Sprintf("  · %d done", done))
	}
	if pending > 0 {
		head += muRead.Render(fmt.Sprintf("  · %d to sum up", pending))
	}
	out = append(out, ansi.Truncate(head, w, "…"))
	if b := m.batch(); b != nil {
		out = append(out, ansi.Truncate(muRead.Render(fmt.Sprintf(" Y: take the %d checked  ·  space: check  a: all  e/t/o/U/X: set step", b.n())), w, "…"))
	}
	last := ""
	for _, r := range rows {
		if a := r.action(); a != last {
			n := 0
			for _, x := range rows {
				if x.action() == a {
					n++
				}
			}
			out = append(out, actStyle(a).Render(fmt.Sprintf(" %s %d", strings.ToUpper(a), n)))
			last = a
		}
		box, st := "[x]", muBase
		if r.skip {
			box, st = "[ ]", muRead
		}
		mark := " "
		if r.changed() {
			mark = "✎"
		}
		text := fmt.Sprintf(" %s%s %s — %s", box, mark, clean(r.from), clean(r.line.Text))
		lead := "  "
		if r == cur {
			lead = " ▌"
			m.sumCurLine = len(out)
			if m.sumFocus {
				st = muSel
			} else {
				st = muUnread
			}
		}
		out = append(out, fill(st.Render(ansi.Truncate(lead+text, w, "…")), w, st))
	}
	return out
}

// sumBatch is the suggestions not taken yet that can be taken at once:
// every one but open (that one is reading the mail).
type sumBatch struct {
	archive, todo, unsub, spam []string // paths
}

func (b *sumBatch) n() int { return len(b.archive) + len(b.todo) + len(b.unsub) + len(b.spam) }

// only keeps one kind (a, t, u, x); "" keeps all.
func (b *sumBatch) only(k string) *sumBatch {
	switch k {
	case "a":
		return &sumBatch{archive: b.archive}
	case "t":
		return &sumBatch{todo: b.todo}
	case "u":
		return &sumBatch{unsub: b.unsub}
	case "x":
		return &sumBatch{spam: b.spam}
	}
	return b
}

// prompt is the question Y asks.
func (b *sumBatch) prompt() string {
	var all, keys []string
	for _, g := range []struct {
		key, name string
		n         int
	}{{"a", "archive", len(b.archive)}, {"t", "todo", len(b.todo)}, {"u", "unsubscribe", len(b.unsub)}, {"x", "spam", len(b.spam)}} {
		if g.n > 0 {
			all = append(all, fmt.Sprintf("%s %d", g.name, g.n))
			keys = append(keys, g.key+" "+g.name)
		}
	}
	q := fmt.Sprintf("Take the %d checked steps (%s)? Y/y yes · only: %s · n cancel", b.n(), strings.Join(all, ", "), strings.Join(keys, " · "))
	if len(b.unsub) > 0 {
		q += " (unsubscribe links open in the browser)"
	}
	return q
}

func (m *mailModel) batch() *sumBatch {
	if m.sum == nil {
		return nil
	}
	b := &sumBatch{}
	for i := range m.sum.rows {
		r := &m.sum.rows[i]
		if r.acted != "" || r.failed || r.line.Text == "" || r.skip {
			continue
		}
		switch r.action() {
		case summary.Archive:
			b.archive = append(b.archive, r.path)
		case summary.Todo:
			b.todo = append(b.todo, r.path)
		case summary.Unsub:
			b.unsub = append(b.unsub, r.path)
		case summary.Spam:
			b.spam = append(b.spam, r.path)
		}
	}
	if b.n() == 0 {
		return nil
	}
	return b
}

// batchKey answers the Y question: y all, a/t/u/x one kind, else cancel.
func (m *mailModel) batchKey(b *sumBatch, k string) tea.Cmd {
	switch k {
	case "y", "Y":
		return m.applyBatch(b)
	case "a", "t", "u", "x":
		if b := b.only(k); b.n() > 0 {
			return m.applyBatch(b)
		}
	}
	m.setFlash("cancelled", false)
	return nil
}

func (m *mailModel) itemAt(p string) *mailItem {
	for i := range m.items {
		if m.items[i].Path == p {
			return &m.items[i]
		}
	}
	return nil
}

func (m *mailModel) markRow(p, what string) {
	if m.sum == nil {
		return
	}
	for i := range m.sum.rows {
		if m.sum.rows[i].path == p {
			m.sum.rows[i].acted = what
		}
	}
}

// batchJob is an unsubscribe or a spam report to do in the background.
type batchJob struct {
	it     mailItem
	ev     actlog.Event
	sender *newsletter.Sender // unsubscribe
	err    error
}

type mailBatchDone struct{ unsub, spam []batchJob }

// applyBatch takes the suggestions of b (logged as accepted): archive and
// todo at once, then unsubscribes and spam reports, which go over the
// network, in the background.
func (m *mailModel) applyBatch(b *sumBatch) tea.Cmd {
	m.accepting = true
	defer func() { m.accepting = false }()
	var res []archive.Result
	nA, nT, accts := 0, 0, map[string]bool{}
	var fail error
	var tasks []tea.Cmd
	for _, p := range b.todo {
		it := m.itemAt(p)
		if it == nil {
			continue
		}
		if flagged(it) { // a todo already
			continue
		}
		ev := m.event(it, actlog.Todo)
		if err := m.todo(it); err != nil {
			fail = err
			continue
		}
		m.logAction(ev)
		accts[it.Account] = true
		m.markRow(it.Path, "todo")
		nT++
		if m.todoistOn() {
			tasks = append(tasks, m.todoTask(*it, ev.Summary))
		}
	}
	for _, p := range b.archive {
		it := m.itemAt(p)
		if it == nil {
			continue
		}
		r, err := m.archiveOne(it)
		if err != nil {
			fail = err
			continue
		}
		res = append(res, r...)
		m.markRow(p, "archived")
		nA++
	}
	var unsub, spm []batchJob
	for _, p := range b.unsub {
		it := m.itemAt(p)
		if it == nil {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		info := newsletter.Detect(data)
		if info.Method() == "" {
			continue
		}
		unsub = append(unsub, batchJob{it: *it, ev: m.event(it, actlog.Unsubscribe),
			sender: &newsletter.Sender{Addr: it.addr, Name: fromName(it.From), Info: info}})
	}
	for _, p := range b.spam {
		if it := m.itemAt(p); it != nil {
			spm = append(spm, batchJob{it: *it, ev: m.event(it, actlog.Spam)})
		}
	}
	m.reload()
	msg := fmt.Sprintf("archived %d, %d todo", nA, nT)
	if len(unsub)+len(spm) > 0 {
		msg += fmt.Sprintf("; unsubscribing from %d, moving %d to spam…", len(unsub), len(spm))
	}
	m.setFlash(msg, false)
	if fail != nil {
		m.setFlash(msg+"; failed: "+fail.Error(), true)
	}
	m.sumAdvance(-1)
	cmds := append([]tea.Cmd{m.pushArchived(res), m.push(accts, "INBOX")}, tasks...)
	if len(unsub)+len(spm) > 0 {
		cfg := m.cfg
		cmds = append(cmds, func() tea.Msg {
			ctx := context.Background()
			for i := range unsub {
				_, unsub[i].err = unsubscribe(ctx, cfg, *unsub[i].sender)
			}
			for i := range spm {
				if spm[i].it.acct == nil {
					spm[i].err = errors.New("no account")
					continue
				}
				_, spm[i].err = spam.Report(ctx, cfg, spm[i].it.acct, spm[i].it.Path)
			}
			return mailBatchDone{unsub: unsub, spam: spm}
		})
	}
	return tea.Batch(cmds...)
}

// gotBatch: the unsubscribed mail is archived, both are marked done.
func (m *mailModel) gotBatch(msg mailBatchDone) tea.Cmd {
	var res []archive.Result
	accts := map[string]bool{}
	nU, nS, nErr := 0, 0, 0
	var last error
	for _, j := range msg.unsub {
		if j.err != nil {
			nErr, last = nErr+1, j.err
			continue
		}
		m.logAction(j.ev)
		m.markRow(j.it.Path, "unsubscribed")
		nU++
		if it := m.itemAt(j.it.Path); it != nil {
			if r, err := m.archiveOne(it); err == nil {
				res = append(res, r...)
			}
		}
	}
	for _, j := range msg.spam {
		if j.err != nil {
			nErr, last = nErr+1, j.err
			continue
		}
		m.logAction(j.ev)
		m.markRow(j.it.Path, "spam")
		accts[j.it.Account] = true
		nS++
	}
	m.reload()
	m.setFlash(fmt.Sprintf("unsubscribed from %d (archived), %d moved to spam", nU, nS), false)
	if nErr > 0 {
		m.setFlash(fmt.Sprintf("unsubscribed from %d, %d moved to spam; %d failed: %v", nU, nS, nErr, last), true)
	}
	return tea.Batch(m.pushArchived(res), m.push(accts, "INBOX"))
}

var focusRe = strings.NewReplacer("48;5;233m", "48;5;236m", "48;5;233;", "48;5;236;")

// focusBg lights the background of a rendered line, to show the panel
// that has the keys: the base background (233) becomes 236; cursors,
// headers and bars keep theirs.
func focusBg(s string) string {
	return focusRe.Replace(s)
}

// box is a panel's border: heavy and bright with the keys, thin and grey
// without.
type box struct {
	tl, tr, bl, br, h, v string
	st, title            lipgloss.Style
}

func boxOf(focused bool) box {
	if focused {
		return box{"┏", "┓", "┗", "┛", "━", "┃", muBoxOn, muPaneOnHi}
	}
	return box{"┌", "┐", "└", "┘", "─", "│", muBoxOff, muPaneOff}
}

// top is the border's top line, w wide, with a title in it.
func (b box) top(title string, w int) string {
	t := b.st.Render(b.tl+b.h+b.h) + b.title.Render(ansi.Truncate(title+" ", max(0, w-5), "…"))
	return t + b.st.Render(strings.Repeat(b.h, max(0, w-1-ansi.StringWidth(t)))+b.tr)
}

func (b box) bottom(w int) string {
	return b.st.Render(b.bl + strings.Repeat(b.h, max(0, w-2)) + b.br)
}

// boxed draws lines (w-2 wide) in a box w wide, title on top.
func boxed(title string, lines []string, w int, focused bool) []string {
	b := boxOf(focused)
	out := []string{b.top(title, w)}
	for _, l := range lines {
		out = append(out, b.st.Render(b.v)+fill(l, w-2, muBase)+b.st.Render(b.v))
	}
	return append(out, b.bottom(w))
}
