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
}

// action is the step suggested: the model's, else by category.
func (r *sumRow) action() string {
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

// sumOn: the summary is shown on the right, around the selected mail's
// preview.
func (m *mailModel) sumOn() bool {
	return m.sum != nil && !m.reading && !m.attMode && m.comp == nil
}

// sumRowOf is the summary row of a list item, if it has one.
func (m *mailModel) sumRowOf(it *mailItem) (int, *sumRow) {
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

// sumAuto keeps the pane up with the list while it is wanted: a summary
// for a list just opened, and new mail added to the one shown.
func (m *mailModel) sumAuto() tea.Cmd {
	if !m.sumWant || m.comp != nil || m.reading || m.typing || m.pick {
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
			if _, r := m.sumRowOf(it); r == nil {
				return m.extendSummary()
			}
		}
	}
	return nil
}

// extendSummary adds the list's new unread mail to the summary shown,
// keeping what was done with the others; the overview is made again.
func (m *mailModel) extendSummary() tea.Cmd {
	old, z := m.sum, m.summarizer()
	m.sumGen++
	s := &sumState{gen: m.sumGen, query: old.query, all: old.all}
	for i := range m.items {
		it := &m.items[i]
		_, r := m.sumRowOf(it)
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
	if _, r := m.sumRowOf(m.selected()); r == nil { // start on the first mail summed up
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
	var lines []string
	for _, r := range s.rows {
		if r.line.Text != "" && !r.failed {
			cat := "[bulk] "
			if r.important {
				cat = "[important] "
			}
			lines = append(lines, cat+r.from+" — "+r.line.Text)
		}
	}
	gen := s.gen
	return func() tea.Msg {
		c, _, err := z.LLM(context.Background())
		if err != nil {
			return mailSumOverview{gen: gen, err: err}
		}
		t, err := summary.Overview(context.Background(), c, z.Lang(), lines)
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
	switch k {
	case "q", "esc", "S": // hidden until S
		m.sum, m.scroll, m.sumWant = nil, 0, false
		return nil, true
	case "O":
		m.sumOverview, m.scroll = !m.sumOverview, 0
		return nil, true
	case "y", "e", "t", "enter", "U", "X":
	default:
		return nil, false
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
			m.setFlash("no suggestion for this mail yet (e:archive  t:todo  enter:open  U:unsubscribe  X:spam)", false)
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
		ev := m.event(it, actlog.Todo)
		if err := m.todo(it); err != nil {
			m.setFlash("todo: "+err.Error(), true)
			return nil, true
		}
		m.setFlash("todo (flagged, in Starred): "+it.Subject, false)
		m.logAction(ev)
		cmd = m.push(map[string]bool{it.Account: true}, "INBOX")
		if r != nil {
			r.acted = "todo"
		}
		m.sumAdvance(i)
	case summary.Open:
		m.logAction(m.event(it, actlog.Open))
		if r != nil {
			r.acted = "opened"
		}
		m.reading, m.scroll, m.sumOverview = true, 0, false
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

// sumAdvance moves to the next mail summed up and not dealt with, after
// row from (-1: from the start).
func (m *mailModel) sumAdvance(from int) {
	s := m.sum
	for k := 1; k <= len(s.rows); k++ {
		i := (from + k + len(s.rows)) % len(s.rows)
		if s.rows[i].acted == "" && m.sumGoto(i) {
			m.scroll = 0
			return
		}
	}
	m.setFlash(m.flash+" · every mail of the summary dealt with (S closes it)", false)
}

// sumRight draws the right panel: the selected mail summed up on top,
// its preview (or the overview, O) in the middle, and the step suggested
// with the keys at the bottom.
func (m *mailModel) sumRight(w, h int) []string {
	s := m.sum
	n := 0
	for _, r := range s.rows {
		if r.line.Text != "" {
			n++
		}
	}
	info := fmt.Sprintf(" Summary · %d unread", len(s.rows))
	if s.all {
		info = fmt.Sprintf(" Summary · %d mails (none unread)", len(s.rows))
	}
	if model := m.summarizer().Model(); model != "" {
		info += " · " + model
	}
	if !s.done && s.err == "" {
		info += fmt.Sprintf(" · %d/%d…", n, len(s.rows))
	}
	// The preview fills the top; the summary sits right above the step
	// suggested, at the bottom.
	bottom := []string{fill(muOther.Render(ansi.Truncate(info, w, "…")), w, muHdr)}
	bottom = append(bottom, m.sumDetail(w)...)
	bottom = append(bottom, muSep.Render(strings.Repeat("┄", w)))
	bottom = append(bottom, m.sumActions(w)...)
	mid := max(0, h-len(bottom))
	var body []string
	switch it := m.selected(); {
	case m.sumOverview:
		body = append([]string{muSideHead.Render(" Overview  (O: back to the mail)")}, m.sumOverviewLines(w)...)
	case it != nil:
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
	s := m.sum
	if s.err != "" {
		return sumWrap(s.err, " ", w, muErr)
	}
	_, r := m.sumRowOf(m.selected())
	if r == nil {
		return sumWrap("Not in this summary (read mail, or past summary.max). j/k to a mail marked arch/open/todo.", " ", w, muRead)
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
	keys := "e:archive  t:todo  enter:open  U:unsubscribe  X:spam  O:overview"
	_, r := m.sumRowOf(m.selected())
	switch {
	case r == nil || r.line.Text == "" || r.failed || m.sum.err != "":
		return sumWrap(keys, " ", w, muRead)
	case r.acted != "":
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
