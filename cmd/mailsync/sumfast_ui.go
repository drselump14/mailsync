package main

// The summary view, made for speed: steps wait a few seconds before they
// are done, so u takes them back (and nothing has to ask); a group is
// taken in one key (Y on its title, [ ] and 1-5 to get there); SPAM and
// ARCHIVE are folded to one line; a bar says what Y will do; T goes
// through the mail one at a time; a sender's usual step (the last three
// times the same) is suggested over the model's; and the overview is the
// mail that needs you.

import (
	"fmt"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/drselump14/mailsync/internal/actlog"
	"github.com/drselump14/mailsync/internal/summary"
)

// undoWait is how long a step waits to be done, u taking it back;
// foldByDefault folds SPAM (both changed by tests).
var (
	undoWait      = 8 * time.Second
	foldByDefault = true
)

// sumPending is the last step or batch taken, not done yet.
type sumPending struct {
	b         *sumBatch
	gen       int
	accepting bool
	hide      map[string]bool // out of the list meanwhile (archive, unsubscribe, spam)
	rows      []string        // the paths marked done
	what      string          // "archived 3, 1 todo"
}

type pendTick struct{ gen int }

// sumPend takes b in a while: its mail is shown done (and out of the list)
// at once, and done once undoWait has passed, or the next step is taken,
// or the TUI is left. from is the row to go on from (-1: the first not
// dealt with).
func (m *mailModel) sumPend(b *sumBatch, accepting bool, from int) tea.Cmd {
	cmd := m.flushPending()
	m.pendGen++
	p := &sumPending{b: b, gen: m.pendGen, accepting: accepting, hide: map[string]bool{}}
	mark := func(paths []string, what string, hide bool) {
		for _, path := range paths {
			m.markRow(path, what)
			p.rows = append(p.rows, path)
			if hide {
				p.hide[path] = true
			}
		}
	}
	mark(b.archive, "archived", true)
	mark(b.todo, "todo", false)
	mark(b.unsub, "unsubscribed", true)
	mark(b.spam, "spam", true)
	m.pending = p
	var parts []string
	for _, g := range []struct {
		n    int
		name string
	}{{len(b.archive), "archived"}, {len(b.todo), "todo"}, {len(b.unsub), "unsubscribing"}, {len(b.spam), "spam"}} {
		if g.n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", g.name, g.n))
		}
	}
	p.what = strings.Join(parts, ", ")
	m.filter()
	m.setFlash(p.what+" · u: undo", false)
	m.sumAdvance(from) // may say every mail is dealt with
	gen := p.gen
	return tea.Batch(cmd, tea.Tick(undoWait, func(time.Time) tea.Msg { return pendTick{gen} }))
}

// flushPending does the step waiting, if any, keeping the selection.
func (m *mailModel) flushPending() tea.Cmd {
	p := m.pending
	if p == nil {
		return nil
	}
	m.pending = nil
	keep := ""
	if s := m.selected(); s != nil {
		keep = s.Path
	}
	for _, path := range p.rows { // applyBatch marks them again as it does them
		m.markRow(path, "")
	}
	m.filter()
	flash, flashErr := m.flash, m.flashErr
	cmd := m.applyBatchOpt(p.b, p.accepting, true)
	if m.flashErr { // a failure is worth seeing
		flash, flashErr = m.flash, true
	}
	m.flash, m.flashErr = strings.Replace(flash, " · u: undo", "", 1), flashErr // done: no undo now
	if keep != "" {
		m.selectPath(keep)
	}
	return cmd
}

// undo takes back the step waiting.
func (m *mailModel) undo() bool {
	p := m.pending
	if p == nil {
		return false
	}
	m.pending = nil
	for _, path := range p.rows {
		m.markRow(path, "")
	}
	m.filter()
	if len(p.rows) > 0 {
		m.selectPath(p.rows[0])
	}
	m.setFlash("undone: "+p.what, false)
	return true
}

// hidden: the mail is out of the list while its step waits.
func (m *mailModel) hidden(path string) bool { return m.pending != nil && m.pending.hide[path] }

// runSync runs cmd and what it leads to, here: the step waiting when the
// TUI is left.
func (m *mailModel) runSync(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			m.runSync(c)
		}
	case mailBatchDone:
		m.runSync(m.gotBatch(msg))
	}
}

// --- groups ---

// sumGroupKey is a step's key for Y (b.only), "" for read.
var sumGroupKey = map[string]string{summary.Archive: "a", summary.Todo: "t", summary.Unsub: "u", summary.Spam: "x"}

// sumFolded: the group is shown as one line (SPAM starts so).
func (m *mailModel) sumFolded(step string) bool {
	if f, ok := m.sumFold[step]; ok {
		return f
	}
	return foldByDefault && step == summary.Spam
}

// sumHeads is the groups listed, in order.
func (m *mailModel) sumHeads() []string {
	var out []string
	for _, e := range m.sumEntries() {
		if e.item < 0 && e.step != "" {
			out = append(out, e.step)
		}
	}
	return out
}

// sumToGroup selects a group's title: its mail below it (the first one
// selected, unless folded); Y then takes the group.
func (m *mailModel) sumToGroup(step string) {
	for _, h := range m.sumHeads() {
		if h != step {
			continue
		}
		m.sumHead = step
		if !m.sumFolded(step) {
			for _, e := range m.sumEntries() {
				if e.item >= 0 && e.row != nil && e.row.acted == "" && sumRowReady(e.row) && e.row.action() == step {
					m.move(e.item - m.cur)
					break
				}
			}
		}
		return
	}
	m.setFlash("no "+sumStepName[step]+" suggestions", false)
}

// sumGroupStep goes to the next (d 1) or previous (-1) group's title.
func (m *mailModel) sumGroupStep(d int) {
	hs := m.sumHeads()
	if len(hs) == 0 {
		return
	}
	at := -1
	cur := m.sumHead
	if cur == "" { // the group of the selected mail
		if _, r := m.sumRowIn(m.selected()); r != nil && r.acted == "" && sumRowReady(r) {
			cur = r.action()
			if d < 0 { // [ from a mail: its own group's title first
				m.sumToGroup(cur)
				return
			}
		}
	}
	for i, h := range hs {
		if h == cur {
			at = i
		}
	}
	if at < 0 && d < 0 {
		at = len(hs)
	}
	m.sumToGroup(hs[((at+d)%len(hs)+len(hs))%len(hs)])
}

// sumFoldLine says what a folded group holds: its senders, most first.
func sumFoldLine(rows []*sumRow) string {
	n := map[string]int{}
	var who []string
	for _, r := range rows {
		if n[r.from] == 0 {
			who = append(who, r.from)
		}
		n[r.from]++
	}
	sort.SliceStable(who, func(i, j int) bool { return n[who[i]] > n[who[j]] })
	var parts []string
	for i, w := range who {
		if i == 3 {
			parts = append(parts, fmt.Sprintf("+%d more", len(who)-3))
			break
		}
		if n[w] > 1 {
			w += fmt.Sprintf(" %d", n[w])
		}
		parts = append(parts, w)
	}
	return strings.Join(parts, " · ")
}

// sumBar is what Y will take, by kind: the selected group's, else every
// checked step.
func (m *mailModel) sumBar() string {
	b := m.batch()
	if b == nil {
		return ""
	}
	what := fmt.Sprintf("take %d checked: ", b.n())
	if m.sumHead != "" {
		k := sumGroupKey[m.sumHead]
		if k == "" {
			return " " + sumStepName[m.sumHead] + " is read one by one: enter opens the first"
		}
		b = b.only(k)
		if b.n() == 0 {
			return ""
		}
		what = fmt.Sprintf("take the %d of %s: ", b.n(), sumStepName[m.sumHead])
	}
	var parts []string
	for _, g := range []struct {
		n    int
		name string
		st   func(...string) string
	}{{len(b.archive), "archive", muSumArch.Render}, {len(b.todo), "todo", muSumTodo.Render},
		{len(b.unsub), "unsubscribe", muSumUns.Render}, {len(b.spam), "spam", muSumSpam.Render}} {
		if g.n > 0 {
			parts = append(parts, g.st(fmt.Sprintf("%d %s", g.n, g.name)))
		}
	}
	return " " + muFastKey.Render("Y") + muFastDim.Render(" "+what) + strings.Join(parts, muFastDim.Render(" · "))
}

var (
	muFastKey    = muBase.Foreground(c("179")).Bold(true)
	muFastDim    = muBase.Foreground(c("245"))
	muFastSelKey = muSel.Foreground(c("179")).Bold(true)
	muFastSelDim = muSel.Foreground(c("245")).Bold(false)
)

// sumFoot is the summary view's one footer line: the message, else what
// Y will take, and ? for the keys on the right.
func (m *mailModel) sumFoot(w int) string {
	right := muFastKey.Render("?") + muFastDim.Render(" keys ")
	left := m.sumBar()
	if m.flash != "" {
		st := muSumDone
		if m.flashErr {
			st = muErr
		}
		left = st.Render(" " + clean(m.flash))
	}
	room := w - ansi.StringWidth(right)
	left = ansi.Truncate(left, room, "…")
	return left + muBase.Render(strings.Repeat(" ", max(0, room-ansi.StringWidth(left)))) + right
}

// rowKeys is the selected row's keys, for its right edge: y takes its
// step, e archives, ⏎ reads. "" when the list is too narrow.
func (m *mailModel) rowKeys(r *sumRow, w int) string {
	if w < 70 {
		return ""
	}
	k := func(key, label string, st interface{ Render(...string) string }) string {
		return muFastSelKey.Render(key) + st.Render(" "+label) + muFastSelDim.Render("  ")
	}
	s := ""
	if r != nil && r.acted == "" && sumRowReady(r) {
		a := r.action()
		s += k("y", strings.ToLower(sumStepName[a]), muSel.Inherit(actStyle(a)).Background(c("0")))
		if a != summary.Archive {
			s += k("e", "archive", muFastSelDim)
		}
	} else {
		s += k("e", "archive", muFastSelDim)
	}
	return s + k("⏎", "read", muFastSelDim)
}

// --- triage ---

// sumTriage opens the first mail not dealt with, alone; each step taken
// goes on to the next (folded groups are left to Y).
func (m *mailModel) sumTriage() tea.Cmd {
	for _, i := range m.sumItems() {
		if _, r := m.sumRowIn(&m.items[i]); r != nil && r.acted == "" && sumRowReady(r) {
			m.move(i - m.cur)
			m.triage, m.reading, m.focus, m.scroll, m.sumHead = true, true, true, 0, ""
			m.logAction(m.event(m.selected(), actlog.Open))
			return m.readLater()
		}
	}
	m.setFlash("nothing to triage: every mail shown is dealt with", false)
	return nil
}

// triageTitle: where triage is.
func (m *mailModel) triageTitle() string {
	n, done, at := 0, 0, 0
	for _, i := range m.sumRowOrder() {
		r := &m.sum.rows[i]
		if !sumRowReady(r) || m.sumFolded(r.action()) && r.acted == "" {
			continue
		}
		n++
		if r.acted != "" {
			done++
		}
		if _, cur := m.sumRowIn(m.selected()); cur == r {
			at = n
		}
	}
	bar := ""
	if n > 0 {
		k := done * 10 / n
		bar = "  " + strings.Repeat("▰", k) + strings.Repeat("▱", 10-k)
	}
	return fmt.Sprintf(" Triage · %d of %d · %d done%s · q: back to the summary", at, n, done, bar)
}

// --- a sender's usual step ---

// usualFor is the step taken the last three times with mail from addr,
// when it was the same each time ("" otherwise).
func (m *mailModel) usualFor(addr string) string {
	if m.usual == nil {
		m.usual = map[string]string{}
		if m.cfg.Summary.HistoryOn() {
			evs, _ := actlog.Load(stateFile(m.cfg, "actions.jsonl"))
			last := map[string][]string{}
			for _, e := range evs {
				var a string
				switch e.Action {
				case actlog.Archive:
					a = summary.Archive
				case actlog.Todo:
					a = summary.Todo
				case actlog.Unsubscribe:
					a = summary.Unsub
				case actlog.Spam:
					a = summary.Spam
				default:
					continue
				}
				if e.From != "" {
					last[e.From] = append(last[e.From], a)
				}
			}
			for from, as := range last {
				if n := len(as); n >= 3 && as[n-1] == as[n-2] && as[n-2] == as[n-3] {
					m.usual[from] = as[n-1]
				}
			}
		}
	}
	return m.usual[strings.ToLower(addr)]
}

// --- needs you ---

// needsYou is the mail whose step is todo or read, not dealt with.
func (m *mailModel) needsYou() []*sumRow {
	var out []*sumRow
	for _, i := range m.sumRowOrder() {
		r := &m.sum.rows[i]
		if r.acted == "" && sumRowReady(r) && (r.action() == summary.Todo || r.action() == summary.Open) {
			out = append(out, r)
		}
	}
	return out
}

// fastKey: the summary view's keys for speed; ok: taken.
func (m *mailModel) fastKey(k string) (tea.Cmd, bool) {
	if k == "u" && m.pending != nil { // else u: unread only, as in the list
		m.undo()
		return nil, true
	}
	if m.reading {
		if m.triage && k == "s" { // skip: the next mail, nothing done
			_, r := m.sumRowIn(m.selected())
			i := -1
			if r != nil {
				for j := range m.sum.rows {
					if &m.sum.rows[j] == r {
						i = j
					}
				}
			}
			m.sumAdvance(i)
			return m.readLater(), true
		}
		return nil, false
	}
	switch k {
	case "T":
		return m.sumTriage(), true
	case "]":
		m.sumGroupStep(1)
		return nil, true
	case "[":
		m.sumGroupStep(-1)
		return nil, true
	case "1", "2", "3", "4", "5":
		m.sumToGroup(sumGroups[k[0]-'1'])
		return nil, true
	}
	if m.sumHead == "" {
		return nil, false
	}
	switch k { // on a group's title
	case " ", "space", "enter", "l", "right", "h", "left":
		if k == "enter" && !m.sumFolded(m.sumHead) {
			m.sumHead = "" // the first mail of the group, opened as usual
			return nil, false
		}
		if m.sumFold == nil {
			m.sumFold = map[string]bool{}
		}
		m.sumFold[m.sumHead] = !m.sumFolded(m.sumHead)
		return nil, true
	case "Y", "y":
		b := m.batch()
		kind := sumGroupKey[m.sumHead]
		if kind == "" {
			m.setFlash(sumStepName[m.sumHead]+" mail is read one by one: enter opens the first, T goes through it", false)
			return nil, true
		}
		if b == nil || b.only(kind).n() == 0 {
			m.setFlash("nothing checked in "+sumStepName[m.sumHead], false)
			return nil, true
		}
		m.sumHead = ""
		return m.sumPend(b.only(kind), true, -1), true
	}
	return nil, false
}

// sumShortTitle is a group title for the list: its name, count, and keys
// when selected or folded.
func (m *mailModel) sumGroupTitle(e sumEntry, w int) string {
	sel := m.sumHead != "" && e.step == m.sumHead
	t := fmt.Sprintf(" %s %d ", e.head, e.n)
	keys := ""
	switch {
	case sel && m.sumFolded(e.step):
		keys = " space: show · Y: take all "
	case sel && sumGroupKey[e.step] != "":
		keys = " Y: take all · space: fold "
	case sel:
		keys = " enter: read the first · space: fold "
	case e.step != "" && m.sumFolded(e.step):
		keys = " folded "
	}
	if sel {
		t = "▸" + t[1:]
		line := t + strings.Repeat("─", max(0, w-ansi.StringWidth(t)-ansi.StringWidth(keys))) + keys
		return muSel.Render(ansi.Truncate(line, w, "…"))
	}
	rule := muSep.Render(strings.Repeat("─", max(0, w-ansi.StringWidth(t)-ansi.StringWidth(keys))))
	return e.st.Render(t) + rule + muRead.Render(keys)
}
