package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/drselump14/mailsync/internal/actlog"
	"github.com/drselump14/mailsync/internal/qkal"
)

// E: the event a mail is about, read from its invitation or by the
// summary's model, goes to the plugin calendar.run (event_plugin.go). The
// built-in one opens qkal's add screen; "here" shows a box with how qkal reads it:
// enter (y) adds it, e edits the line, esc cancels.

// calFunc is qkal.Add.
type calFunc = func(ctx context.Context, line string, dry bool) (out, warn string, err error)

// stepEvent is the action menu's calendar line (not a step of the summary).
const stepEvent = "event"

type (
	// calAsk is the event waiting to be added.
	calAsk struct {
		id, account string // the mail's
		subject     string
		line        string   // in qkal's quick-add syntax
		shown       string   // how qkal reads it
		warn        []string // to check
		found       []string // of those, what reading the mail gave
		edited      bool     // the line is the reader's
		ev          actlog.Event
		editing     bool
		input       []rune
		pos         int
	}
	mailCal struct { // an event was read (or not)
		ask *calAsk
		err error
	}
	mailCalPlugin struct { // calendar.run was given the event
		subject, out string
		err          error
	}
	mailCalAdded struct { // an event was added (or not)
		ask *calAsk
		out string
		err error
	}
)

// calStart reads the event of the selected mail.
func (m *mailModel) calStart() tea.Cmd {
	it := m.selected()
	if it == nil || (m.sumOn() && m.sumHead != "") {
		m.setFlash("select a mail to add its event", false)
		return nil
	}
	a := &calAsk{id: it.ID, account: it.Account, subject: it.Subject, ev: m.event(it, actlog.Calendar)}
	mail := eventMail{Account: it.Account, MessageID: it.ID, From: it.From, Subject: it.Subject, Path: it.Path}
	run, cfgPath := eventRun(m.cfg), m.cfg.Path
	s, add := m.summarizer(), m.calFn
	m.setFlash("reading the event in: "+it.Subject+"…", false)
	return func() tea.Msg {
		data, err := os.ReadFile(mail.Path)
		if err != nil {
			return mailCal{a, errors.New("the mail moved: try again")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		e, err := s.Event(ctx, data)
		if err != nil {
			return mailCal{a, err}
		}
		msg := newEventMsg(e, mail)
		if run != eventHere {
			out, err := runEventPlugin(context.Background(), cfgPath, run, msg)
			return mailCalPlugin{subject: mail.Subject, out: out, err: err}
		}
		a.line, a.found = msg.Line, msg.Warnings
		return mailCal{a, a.preview(ctx, add)}
	}
}

// preview has qkal read the line. The account's own calendar is used when
// qkal has one of that name, else qkal's default.
func (a *calAsk) preview(ctx context.Context, add calFunc) error {
	out, warn, err := add(ctx, a.line, true)
	if err == nil && strings.Contains(warn, "unknown calendar") && a.shown == "" {
		a.line = withCalendar(a.line, a.account, "")
		out, warn, err = add(ctx, a.line, true)
	}
	a.shown, a.warn = out, append(append([]string{}, a.found...), calWarn(warn)...)
	return err
}

func calWarn(s string) (out []string) {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimPrefix(strings.TrimSpace(l), "warning: "); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// gotCal shows the event read, unless the reader has moved on meanwhile: a
// box popping up then would take keys meant for something else.
func (m *mailModel) gotCal(msg mailCal) {
	if msg.err != nil {
		m.showCal(msg)
		return
	}
	if it := m.selected(); m.comp != nil || it == nil || it.ID != msg.ask.id || it.Account != msg.ask.account {
		m.setFlash("event found in: "+msg.ask.subject+" · E on that mail adds it", false)
		return
	}
	m.showCal(msg)
}

// showCal opens the box; an edited line qkal could not read is kept.
func (m *mailModel) showCal(msg mailCal) {
	m.flash, m.flashErr = "", false
	if msg.err != nil {
		m.setFlash("calendar: "+msg.err.Error(), true)
		if !msg.ask.edited {
			return
		}
		msg.ask.warn = append(msg.ask.warn, msg.err.Error())
	}
	m.cal = msg.ask
}

// gotCalPlugin: the plugin took the event over (or failed).
func (m *mailModel) gotCalPlugin(msg mailCalPlugin) {
	switch {
	case msg.err != nil:
		m.setFlash("calendar: "+msg.err.Error(), true)
	case msg.out != "":
		m.setFlash(msg.out, false)
	default:
		m.setFlash("event handed to the calendar: "+msg.subject, false)
	}
}

func (m *mailModel) calKey(msg tea.KeyMsg) tea.Cmd {
	a, add := m.cal, m.calFn
	if a.editing {
		return m.calEdit(msg)
	}
	switch msg.String() {
	case "enter", "y", "Y":
		m.cal = nil
		m.setFlash("adding to the calendar…", false)
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute) // it syncs too
			defer cancel()
			out, warn, err := add(ctx, a.line, false)
			return mailCalAdded{a, calOut(out, warn), err}
		}
	case "e":
		a.editing, a.input = true, []rune(a.line)
		a.pos = len(a.input)
		if i := strings.Index(a.line, " :: "); i >= 0 { // before the notes: dates and place
			a.pos = len([]rune(a.line[:i]))
		}
	case "n", "N", "q", "esc", "ctrl+c":
		m.cal = nil
		m.setFlash("cancelled", false)
	}
	return nil
}

// calOut is what qkal added, with a failed sync.
func calOut(out, warn string) string {
	if strings.Contains(warn, "created, but") {
		out += " · " + strings.TrimPrefix(warn, "qkal: ")
	}
	return out
}

// calEdit edits the line; enter has qkal read it again.
func (m *mailModel) calEdit(msg tea.KeyMsg) tea.Cmd {
	a, add := m.cal, m.calFn
	put := func(r []rune) {
		a.input = append(a.input[:a.pos:a.pos], append(append([]rune{}, r...), a.input[a.pos:]...)...)
		a.pos += len(r)
	}
	cut := func(from int) {
		a.input = append(a.input[:from:from], a.input[a.pos:]...)
		a.pos = from
	}
	switch msg.Type {
	case tea.KeyEsc, tea.KeyCtrlC:
		a.editing = false
	case tea.KeyEnter:
		next := *a
		next.editing, next.edited, next.line = false, true, strings.TrimSpace(string(a.input))
		if next.line == "" {
			return nil
		}
		m.cal = nil
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			next.found = nil // checked by the reader
			return mailCal{&next, next.preview(ctx, add)}
		}
	case tea.KeyLeft, tea.KeyCtrlB:
		a.pos = max(0, a.pos-1)
	case tea.KeyRight, tea.KeyCtrlF:
		a.pos = min(len(a.input), a.pos+1)
	case tea.KeyHome, tea.KeyCtrlA:
		a.pos = 0
	case tea.KeyEnd, tea.KeyCtrlE:
		a.pos = len(a.input)
	case tea.KeyBackspace:
		cut(max(0, a.pos-1))
	case tea.KeyCtrlW:
		i := a.pos
		for i > 0 && a.input[i-1] == ' ' {
			i--
		}
		for i > 0 && a.input[i-1] != ' ' {
			i--
		}
		cut(i)
	case tea.KeyCtrlU:
		cut(0)
	case tea.KeySpace:
		put([]rune{' '})
	case tea.KeyRunes:
		put([]rune(clean(string(msg.Runes))))
	}
	return nil
}

func (m *mailModel) gotCalAdded(msg mailCalAdded) {
	if msg.err != nil {
		m.setFlash("calendar: "+msg.err.Error(), true)
		return
	}
	m.logAction(msg.ask.ev)
	what, _, _ := strings.Cut(msg.out, " · :: ")
	if strings.Contains(msg.out, "created, but") {
		what = msg.out
	}
	m.setFlash("in the calendar: "+what, false)
}

// calText is the box: the event as qkal reads it, or the line being edited.
func (m *mailModel) calText() (title, body, keys string) {
	a := m.cal
	if a.editing {
		return "Edit the event", string(a.input[:a.pos]) + "█" + string(a.input[a.pos:]), "enter done · esc back"
	}
	// qkal prints one line, its parts joined with " · ".
	head, notes, _ := strings.Cut(a.shown, " · :: ")
	body = strings.ReplaceAll(head, " · ", "\n")
	if notes != "" {
		body += "\n\n" + strings.ReplaceAll(notes, qkal.NoteBreak, "\n")
	}
	if len(a.warn) > 0 {
		body += "\n\n! " + strings.Join(a.warn, "\n! ")
	}
	return "Add to the calendar?", body, "enter add · e edit · esc cancel"
}
