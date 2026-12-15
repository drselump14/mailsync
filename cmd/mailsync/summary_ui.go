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
	usual                            string // the sender's usual step (the last 3 times), over the model's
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
	if r.usual != "" {
		return r.usual
	}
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
	muSumUns  = muBase.Foreground(c("141"))
	muSumGist = muBase.Foreground(c("245"))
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

// sumOn: the summary view (the default; L: the list view), the Inbox
// grouped by the step suggested, each mail with its line under it.
func (m *mailModel) sumOn() bool {
	return m.sum != nil && !m.listView && m.inInbox() && !m.reading && !m.attMode && m.comp == nil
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
		return m.startSummary(true)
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
			r := newSumRow(&it)
			r.usual = m.usualFor(it.addr)
			s.rows = append(s.rows, r)
		}
	}
	if add(true); len(s.rows) == 0 { // inbox zero of unread: the mail shown instead
		s.all = true
		add(false)
	}
	if len(s.rows) == 0 { // an empty Inbox: the summary view all the same, saying so
		s.done = true
		m.sum, m.scroll = s, 0
		if !quiet {
			m.setFlash("no mail here to sum up", false)
		}
		return nil
	}
	m.sum, m.scroll = s, 0
	if _, r := m.sumRowIn(m.selected()); r == nil { // start on the first mail summed up
		m.sumGoto(0)
	}
	m.sumHead = ""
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
	if c, ok := m.fastKey(k); ok {
		return c, true
	}
	switch k {
	case "j", "down", "ctrl+n", "k", "up", "ctrl+p", "g", "home", "G", "end":
		m.sumHead = ""
	}
	if m.reading { // the open mail: its step, nothing of the pane's
		switch k {
		case "y", "e", "t", "U", "X":
		default:
			return nil, false
		}
	}
	switch k {
	case "j", "down", "ctrl+n":
		m.sumMove(1)
		return nil, true
	case "k", "up", "ctrl+p":
		m.sumMove(-1)
		return nil, true
	case "g", "home":
		m.sumJump(0)
		return nil, true
	case "G", "end":
		m.sumJump(-1)
		return nil, true
	case "Y": // the checked steps, at once, no asking (u: undo)
		b := m.batch()
		if b == nil {
			m.setFlash("no checked suggestion to take at once (space checks one; open ones are read one by one)", false)
			return nil, true
		}
		return m.sumPend(b, true, -1), true
	case " ", "space":
		m.sumCheck(false)
		return nil, true
	case "ctrl+a": // a: the attachments, as everywhere
		m.sumCheck(true)
		return nil, true
	case "l", "right":
		if m.reading {
			return nil, false
		}
		m.actMenuOpen()
		return nil, true
	case "h": // the HTML view, as H
		if m.reading {
			return nil, false
		}
		_, cmd := m.key("H")
		return cmd, true
	case "left":
		m.sumChange(-1)
		return nil, true
	case "t", "o", "U", "X": // the summary view plans: the step, not the mail (y/Y take it); e archives
		if !m.reading {
			if _, r := m.sumRowIn(m.selected()); r == nil || r.acted != "" || !sumRowReady(r) {
				return nil, false // no step to plan (dealt with, the rest of the Inbox): as in the list
			}
			m.sumSet(map[string]string{"t": summary.Todo, "o": summary.Open, "U": summary.Unsub, "X": summary.Spam}[k])
			return nil, true
		}
	case "y", "enter":
	case "e": // archives at once, suggestion or not
		if !m.reading {
			if _, r := m.sumRowIn(m.selected()); r == nil || r.acted != "" {
				return nil, false // the rest of the Inbox, or done: as in the list
			}
		}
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
			m.setFlash("no suggestion for this mail yet (t/o/U/X set a step, e archives; enter opens it)", false)
			return nil, true
		}
		act = r.action()
	}
	switch act {
	case summary.Archive: // done in a while: u takes it back
		return m.sumPend(&sumBatch{archive: []string{it.Path}}, k == "y", i), true
	case summary.Todo:
		if !flagged(it) { // a todo made: in a while too (a todo done is at once)
			return m.sumPend(&sumBatch{todo: []string{it.Path}}, k == "y", i), true
		}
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
		if !m.reading { // opened from the summary: alone, the whole width (z: beside the list)
			m.focus = true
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

// sumGroups is the order the steps are listed in.
var sumGroups = []string{summary.Todo, summary.Open, summary.Unsub, summary.Spam, summary.Archive}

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
	// on to the mail after it where it was: changed, it moves to its
	// step's group
	next := -1
	if order := m.sumItems(); len(order) > 1 {
		for k, i := range order {
			if i == m.cur {
				next = order[(k+1)%len(order)]
			}
		}
	}
	r.change = a
	if !r.changed() {
		r.change = ""
	}
	r.skip = false
	if next >= 0 {
		m.move(next - m.cur)
	}
}

// sumRight draws the mail on the right, open or previewed beside the
// summary view: summed up first, with the step suggested and the keys,
// then the mail.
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
	// The mail summed up first, the step suggested and the keys under it,
	// then the mail itself.
	var top []string
	if m.reading { // previewed: the view's title says it already
		top = append(top, fill(muOther.Render(ansi.Truncate(info, w, "…")), w, muHdr))
	}
	top = append(top, m.sumDetail(w, h >= 20)...)
	top = append(top, m.sumActions(w)...)
	top = append(top, "")
	mid := max(0, h-len(top))
	m.bodyH = mid
	var body []string
	if it := m.selected(); it != nil {
		body = m.previewLines(it, w)
	}
	m.scroll = min(m.scroll, max(0, len(body)-mid))
	body = body[m.scroll:]
	out := top
	for i := 0; len(out) < h; i++ {
		l := ""
		if i < len(body) {
			l = body[i]
		}
		out = append(out, l)
	}
	return out[:h]
}

func sumWrap(text, indent string, w int, st interface{ Render(...string) string }) []string {
	var out []string
	for _, l := range strings.Split(ansi.Wrap(clean(text), max(10, w-ansi.StringWidth(indent)), ""), "\n") {
		out = append(out, st.Render(ansi.Truncate(indent+l, w, "…")))
	}
	return out
}

// sumDetail: the selected mail summed up, in a banner in the colour of the
// step suggested; roomy puts a blank line above and below the text.
func (m *mailModel) sumDetail(w int, roomy bool) []string {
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
		return append(out, sumBarLine(" ✦ SUMMING UP…", "", w, muBanOff))
	case r.failed:
		return append(out, sumWrap(r.line.Text, "   ", w, muErr)...)
	}
	if r.acted != "" && r.acted != "opened" { // opened: still to deal with
		out = append(out, sumBarLine(" ✦ DONE: "+r.acted, "", w, muBanOff))
		return append(out, sumBanner(r.line.Text, w, roomy, muPanDim, muPanDim)...)
	}
	a := r.action()
	head := " ✦ " + sumStepName[a]
	if r.line.Action == "" {
		head += " (by category)"
	}
	out = append(out, sumBarLine(head, "y accept ", w, stepBar(a)))
	return append(out, sumBanner(r.line.Text, w, roomy, muPanText.Bold(true), muPanText)...)
}

// sumBanner is a summary on the panels' background, its first line in
// first, the others in rest.
func sumBanner(text string, w int, roomy bool, first, rest lipgloss.Style) []string {
	var out []string
	blank := fill("", w, muPanBg)
	if roomy {
		out = append(out, blank)
	}
	st := first
	for _, l := range strings.Split(ansi.Wrap(clean(text), max(10, w-4), ""), "\n") {
		out = append(out, fill(st.Render(ansi.Truncate("  "+l, w, "…")), w, muPanBg))
		st = rest
	}
	if roomy {
		out = append(out, blank)
	}
	return out
}

// stepBar is a step's colour as a background: a banner's title, a tag.
func stepBar(a string) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(c("234")).Background(actStyle(a).GetForeground()).Bold(true)
}

// sumBarLine is a title bar w wide, right at its right edge if it fits.
func sumBarLine(left, right string, w int, st lipgloss.Style) string {
	left = ansi.Truncate(left, w, "…")
	gap := w - ansi.StringWidth(left) - ansi.StringWidth(right)
	if gap < 1 {
		return fill(st.Render(left), w, st)
	}
	return st.Render(left + strings.Repeat(" ", gap) + right)
}

// sumActions: the keys for the selected mail, as many lines as they need.
func (m *mailModel) sumActions(w int) []string {
	keys := [][2]string{{"e", "archive"}, {"t", "todo"}, {"o", "read"}, {"U", "unsubscribe"}, {"X", "spam"}, {"⏎", "open"}}
	if m.reading {
		keys = [][2]string{{"e", "archive"}, {"t", "todo"}, {"U", "unsubscribe"}, {"X", "spam"}, {"q", "close"}}
	}
	var out []string
	line, n := "", 0
	for _, k := range keys {
		kw := ansi.StringWidth(k[0]+k[1]) + 3 // a space before the key, after it, and after its name
		if n > 0 && n+kw > w {
			out, line, n = append(out, line), "", 0
		}
		line += muBase.Render(" ") + muFastKey.Render(k[0]) + muFastDim.Render(" "+k[1]+" ")
		n += kw
	}
	return append(out, line)
}

// sumLabel is the list's label column for a mail of the summary.
func (m *mailModel) sumLabel(it *mailItem) (string, lipgloss.Style, bool) {
	if m.sum == nil || m.listView { // no summary, or the list view: no labels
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
	short := map[string]string{summary.Archive: "arch", summary.Open: "open", summary.Todo: "todo", summary.Unsub: "unsb", summary.Spam: "spam"}[a]
	if m.sumOn() { // grouped by the step: a check box, or the step chosen instead
		_, in := m.sumRowIn(it)
		switch {
		case in == nil:
			return pad(short, 5), actStyle(a), true
		case r.skip:
			return "[ ]  ", muRead, true
		case r.changed():
			return "✎" + short, actStyle(a), true
		case r.usual != "" && r.change == "": // the sender's usual step
			return "↺" + short, actStyle(a), true
		}
		return "[x]  ", actStyle(a), true
	}
	return pad(short, 5), actStyle(a), true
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
func (m *mailModel) applyBatch(b *sumBatch) tea.Cmd { return m.applyBatchOpt(b, true, false) }

// applyBatchOpt: quiet keeps the selection where it is (a step done in
// the background, u no longer able to take it back).
func (m *mailModel) applyBatchOpt(b *sumBatch, accepting, quiet bool) tea.Cmd {
	m.accepting = accepting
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
	if !quiet {
		m.sumAdvance(-1)
	}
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

// sumEntry is a line of the summary view's list: a group's title (head),
// or a mail (item, an index in m.items) with its summary row, if any.
type sumEntry struct {
	step string // a group's: its step
	fold string // a folded group's line: what it holds
	head string
	st   lipgloss.Style
	n    int
	item int
	row  *sumRow
}

// sumStepName is a step as the summary view titles its group.
var sumStepName = map[string]string{summary.Todo: "TODO", summary.Open: "READ", summary.Unsub: "UNSUBSCRIBE", summary.Spam: "SPAM", summary.Archive: "ARCHIVE"}

// sumRowReady: the row has its line, and so a step suggested.
func sumRowReady(r *sumRow) bool { return r.line.Text != "" && !r.failed }

// sumRowOrder is the rows by their step (the one chosen, else the one
// suggested; as the groups are listed), then those without one; what was
// done with them does not move them, so going on to the next is the next
// in the same order.
func (m *mailModel) sumRowOrder() []int {
	var out, rest []int
	for _, a := range sumGroups {
		for i := range m.sum.rows {
			if r := &m.sum.rows[i]; sumRowReady(r) && r.action() == a {
				out = append(out, i)
			}
		}
	}
	for i := range m.sum.rows {
		if !sumRowReady(&m.sum.rows[i]) {
			rest = append(rest, i)
		}
	}
	return append(out, rest...)
}

// sumEntries is the summary view's list: the mail summed up grouped by its
// step (todo, read, unsubscribe, spam, archive; a step changed moves the
// mail to its group), then those
// being summed up, those dealt with, and the rest of the Inbox.
func (m *mailModel) sumEntries() []sumEntry {
	at := map[string]int{}
	for i := range m.items {
		it := &m.items[i]
		if it.ID != "" {
			at[it.Account+"\x00"+it.ID] = i
		}
		at[it.Account+"\x00"+it.Path] = i
	}
	itemOf := func(r *sumRow) (int, bool) {
		if r.id != "" {
			if i, ok := at[r.account+"\x00"+r.id]; ok {
				return i, true
			}
		}
		i, ok := at[r.account+"\x00"+r.path]
		return i, ok
	}
	var out []sumEntry
	inSet := map[int]bool{}
	group := func(step, head string, st lipgloss.Style, keep func(r *sumRow) bool) {
		var es []sumEntry
		var rows []*sumRow
		for _, k := range m.sumRowOrder() {
			r := &m.sum.rows[k]
			if !keep(r) {
				continue
			}
			if i, ok := itemOf(r); ok && !inSet[i] {
				inSet[i] = true
				es = append(es, sumEntry{item: i, row: r})
				rows = append(rows, r)
			}
		}
		if len(es) == 0 {
			return
		}
		out = append(out, sumEntry{step: step, head: head, st: st, n: len(es), item: -1})
		if step != "" && m.sumFolded(step) { // one line: what it holds
			out = append(out, sumEntry{fold: sumFoldLine(rows), item: -1})
			return
		}
		out = append(out, es...)
	}
	for _, a := range sumGroups {
		group(a, sumStepName[a], actStyle(a), func(r *sumRow) bool { return r.acted == "" && sumRowReady(r) && r.action() == a })
	}
	group("", "SUMMING UP…", muRead, func(r *sumRow) bool { return r.acted == "" && r.line.Text == "" })
	group("", "NO SUGGESTION", muRead, func(r *sumRow) bool { return r.acted == "" && r.failed })
	group("", "DONE", muSumDone, func(r *sumRow) bool { return r.acted != "" })
	var rest []sumEntry
	for i := range m.items {
		if !inSet[i] {
			_, r := m.sumRowOf(&m.items[i])
			rest = append(rest, sumEntry{item: i, row: r})
		}
	}
	if len(rest) > 0 {
		out = append(out, sumEntry{head: "OTHER", st: muRead, n: len(rest), item: -1})
		out = append(out, rest...)
	}
	return out
}

// sumItems is the summary view's mail, in its order (m.items indexes).
func (m *mailModel) sumItems() []int {
	var out []int
	for _, e := range m.sumEntries() {
		if e.item >= 0 {
			out = append(out, e.item)
		}
	}
	return out
}

// sumMove selects the next (d 1) or previous (-1) mail in the summary
// view's order, going round at either end.
func (m *mailModel) sumMove(d int) {
	order := m.sumItems()
	n := len(order)
	if n == 0 {
		return
	}
	at := -1
	for k, i := range order {
		if i == m.cur {
			at = k
		}
	}
	if at < 0 && d < 0 {
		at = 0
	}
	m.move(order[((at+d)%n+n)%n] - m.cur)
}

// sumJump selects the first (0) or last (-1) mail of the summary view.
func (m *mailModel) sumJump(k int) {
	order := m.sumItems()
	if len(order) == 0 {
		return
	}
	if k < 0 {
		k = len(order) - 1
	}
	m.move(order[k] - m.cur)
}

// sumAdvance moves to the next mail summed up and not dealt with, after
// row from (-1: from the start).
func (m *mailModel) sumAdvance(from int) {
	s := m.sum
	if s == nil { // no summary: the open mail only
		return
	}
	order := m.sumRowOrder()
	at := -1
	for k, i := range order {
		if i == from {
			at = k
		}
	}
	for k := 1; k <= len(order); k++ {
		i := order[(at+k+len(order))%len(order)]
		if r := &s.rows[i]; sumRowReady(r) && m.sumFolded(r.action()) {
			continue // a folded group is left to Y
		}
		if s.rows[i].acted == "" && m.sumGoto(i) {
			m.scroll = 0
			return
		}
	}
	m.setFlash(m.flash+" · every mail of the summary dealt with", false)
}

// sumTitle is the summary view's title: the Inbox, the model, progress
// and what Y takes.
func (m *mailModel) sumTitle() string {
	s := m.sum
	ready, unread := 0, 0
	for _, r := range s.rows {
		if r.line.Text != "" {
			ready++
		}
	}
	for _, it := range m.all {
		if it.Unread {
			unread++
		}
	}
	info := fmt.Sprintf(" Summary · Inbox: %d messages (%d unread)", len(m.all), unread)
	if model := m.summarizer().Model(); model != "" {
		info += " · " + model
	}
	if !s.done && s.err == "" {
		info += fmt.Sprintf(" · summing up %d/%d…", ready, len(s.rows))
	}
	if m.unreadOnly {
		info += " · unread only"
	}
	return info
}

// sumListLines is the summary view's list, h lines w wide: the groups'
// titles, each mail's row, and its line under it, scrolled to keep the
// selected mail in sight.
func (m *mailModel) sumListLines(w, h int) []string {
	var lines []string
	head := map[int]bool{}
	cur, curEnd := -1, -1
	for _, e := range m.sumEntries() {
		if e.fold != "" {
			lines = append(lines, muRead.Render(ansi.Truncate("     "+clean(e.fold), w, "…")))
			continue
		}
		if e.item < 0 {
			head[len(lines)] = true
			if e.step != "" && e.step == m.sumHead {
				cur, curEnd = len(lines), len(lines)+1
			}
			lines = append(lines, m.sumGroupTitle(e, w))
			continue
		}
		sel := e.item == m.cur && m.sumHead == ""
		if sel {
			cur = len(lines)
		}
		if ks := m.rowKeys(e.row, w); sel && ks != "" && !m.peek() { // the selected mail's keys at its right edge (beside a preview: there)
			lines = append(lines, m.row(e.item, w-ansi.StringWidth(ks))+ks)
		} else {
			lines = append(lines, m.row(e.item, w))
		}
		if r := e.row; r != nil && sumRowReady(r) { // its summary under every mail
			st := muRead
			if sel {
				st = muSel
			}
			lines = append(lines, fill(st.Render(ansi.Truncate("       ↳ "+clean(r.line.Text), w, "…")), w, st))
		}
		if sel {
			curEnd = len(lines) - 1
		}
	}
	if cur >= 0 {
		top := cur
		if head[cur-1] { // its group's title in sight too
			top = cur - 1
		}
		if top < m.sumScroll {
			m.sumScroll = top
		}
		if curEnd >= m.sumScroll+h {
			m.sumScroll = curEnd - h + 1
		}
	}
	m.sumScroll = max(0, min(m.sumScroll, len(lines)-h))
	out := make([]string, 0, h)
	for i := m.sumScroll; i < m.sumScroll+h; i++ {
		l := ""
		if i < len(lines) {
			l = lines[i]
		}
		out = append(out, fill(l, w, muBase))
	}
	return out
}

var (
	muBanOff  = lipgloss.NewStyle().Foreground(c("251")).Background(c("238")).Bold(true) // a banner without a step to take
	muPanHead = lipgloss.NewStyle().Foreground(c("0")).Background(c("214")).Bold(true)
	muPanBg   = muBase.Background(c("236")) // the overview's own background
	muPanText = muPanBg.Foreground(c("230"))
	muPanKey  = muPanBg.Foreground(c("179")).Bold(true)
	muPanSub  = muPanBg.Foreground(c("214")).Bold(true)
	muPanDim  = muPanBg.Foreground(c("248"))
	muPanErr  = muPanBg.Foreground(c("203"))
)

// overviewHead is the overview's own sentences, without the list under it
// (the panel lists the mail itself).
func overviewHead(s string) string {
	if i := strings.Index(strings.ToLower(s), "needs you:"); i >= 0 {
		s = s[:i]
	}
	return clean(s)
}

// sumPanel is at the bottom of the summary view, under the list and the
// preview, w wide: the overview, then the mail that needs you (todo and
// read, not dealt with), a line each, at most a third of the lh lines and
// a gap above. A short screen gets the counts and the overview only, a
// very short one nothing.
func (m *mailModel) sumPanel(w, lh int) []string {
	if lh < 12 {
		return nil
	}
	s := m.sum
	ready := 0
	for _, r := range s.rows {
		if r.line.Text != "" {
			ready++
		}
	}
	progress := ""
	if !s.done && s.err == "" {
		progress = fmt.Sprintf("  · summing up %d/%d…", ready, len(s.rows))
	}
	need := m.needsYou()
	keys := ""
	if len(need) > 0 {
		keys = "T go through them "
	}
	line := func(l string) string { return fill(ansi.Truncate(l, w, "…"), w, muPanBg) }
	gap, blank := muBase.Render(strings.Repeat(" ", w)), line("")

	var say []string // what there is to say before the mail: the overview
	text, st := overviewHead(s.overview), muPanText.Bold(true)
	switch {
	case s.err != "":
		text, st = s.err, muPanErr
	case len(s.rows) == 0:
		text = "Inbox zero: nothing to do."
	case text == "" && len(need) == 0 && s.done:
		text, st = "nothing needs you: the rest is Y away", muPanDim
	}
	if text = clean(text); text != "" {
		say = strings.Split(ansi.Wrap(text, max(10, w-4), ""), "\n")
	}
	lines := func(n int) []string { // say, in at most n lines
		var out []string
		for i, l := range say {
			if i == n-1 && len(say) > n {
				l = ansi.Truncate(l, max(1, w-5), "") + "…"
			}
			if i < n {
				out = append(out, line(st.Render("  "+l)))
			}
		}
		return out
	}

	most := lh / 3
	if most < 6 { // short: the counts, and one line of the overview
		n := map[string]int{}
		for i := range s.rows {
			if r := &s.rows[i]; r.acted == "" && sumRowReady(r) {
				n[r.action()]++
			}
		}
		head := muPanBg.Render("  ")
		for _, a := range sumGroups {
			if n[a] > 0 {
				head += stepBar(a).Render(fmt.Sprintf(" %d %s ", n[a], sumStepName[a])) + muPanBg.Render("  ")
			}
		}
		head += muPanDim.Render(strings.TrimPrefix(progress, "  · "))
		if room := w - ansi.StringWidth(head) - ansi.StringWidth(keys); keys != "" && room > 0 {
			head += muPanBg.Render(strings.Repeat(" ", room)) + muPanKey.Render(keys)
		}
		return append([]string{gap, line(head)}, lines(1)...)
	}

	said := lines(2)
	room := most - 1 - len(said) // the bar, the overview
	var mails []string
	for k, r := range need {
		if k == room-1 && len(need) > room {
			mails = append(mails, line(muPanDim.Render(fmt.Sprintf("  +%d more", len(need)-k))))
			break
		}
		what := r.subject
		if r.line.Text != "" {
			what = r.line.Text
		}
		mails = append(mails, line(muPanBg.Render("  ")+stepBar(r.action()).Render(" "+sumStepName[r.action()]+" ")+
			muPanSub.Render("  "+pad(clean(r.from), 16)+" ")+muPanText.Render(clean(what))))
	}
	out := []string{gap, sumBarLine(fmt.Sprintf(" ✦ NEEDS YOU %d", len(need))+progress, keys, w, muPanHead)}
	blanks := 2 // above and below; one more between the overview and the mail
	if len(said) > 0 && len(mails) > 0 {
		blanks++
	}
	if 1+len(said)+len(mails)+blanks > most || len(said)+len(mails) == 0 { // no room for them
		return append(append(out, said...), mails...)
	}
	out = append(append(out, blank), said...)
	if blanks == 3 {
		out = append(out, blank)
	}
	return append(append(out, mails...), blank)
}
