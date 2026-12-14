package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/summary"
)

const actHelp = `mailsync act STEP MESSAGE-ID: do a step on one Inbox mail, as mailsync tui
would (the same Todoist task, sync, history), e.g. from the desktop widget.

steps:
  accept       the step the summary suggests (archive, todo, unsubscribe, spam;
               read: marks it read)
  archive      out of the Inbox
  todo         flag it (and a Todoist task, when set up); on a todo: done
  read         mark read / unread
  unsubscribe  unsubscribe from the sender, then archive
  spam         move to the spam folder on the server
  event        read the event in it and hand it to calendar.run (by default
               qkal's add screen opens; with "here" it is added without asking)
`

// actSteps is each step's key in mailsync tui (the list view).
var actSteps = map[string]string{"archive": "e", "todo": "t", "read": "m", "unsubscribe": "U", "spam": "X", "event": "E"}

// actCmd: mailsync act STEP MESSAGE-ID
func actCmd(cfgPath string, args []string) error {
	fs := flag.NewFlagSet("act", flag.ContinueOnError)
	source := fs.String("source", "widget", "where the step was taken, for the history")
	fs.Usage = func() { fmt.Fprint(fs.Output(), actHelp+"\nflags:\n"); fs.PrintDefaults() }
	if err := fs.Parse(reorderFlags(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 2 {
		fs.Usage()
		return fmt.Errorf("usage: mailsync act STEP MESSAGE-ID")
	}
	step, id := fs.Arg(0), strings.Trim(strings.TrimPrefix(fs.Arg(1), "id:"), "<>")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	m := newMailModel(cfg)
	m.listView, m.source = true, *source
	m.reload()
	return actOn(m, step, id)
}

// actOn is actStep, saying what was done.
func actOn(m *mailModel, step, id string) error {
	said, err := actStep(m, step, id)
	if err == nil && said != "" {
		fmt.Println(said)
	}
	return err
}

// actStep does step on the mail id with the TUI's own model, as a reader
// pressing its key and answering y.
func actStep(m *mailModel, step, id string) (string, error) {
	at := -1
	for i := range m.items {
		if m.items[i].ID == id {
			at = i
		}
	}
	if at < 0 {
		return "", fmt.Errorf("%s: not in the Inbox", id)
	}
	m.move(at - m.cur)
	if step == "accept" {
		_, r := m.sumRowOf(m.selected())
		if r == nil || !sumRowReady(r) {
			return "", fmt.Errorf("no suggestion for this mail yet")
		}
		step = map[string]string{summary.Archive: "archive", summary.Todo: "todo", summary.Open: "read",
			summary.Unsub: "unsubscribe", summary.Spam: "spam"}[r.suggested()]
		m.accepting = true
		if step == "read" && !m.selected().Unread {
			return "", nil // to read, and read already
		}
	}
	k, ok := actSteps[step]
	if !ok {
		return "", fmt.Errorf("unknown step %q (accept, archive, todo, read, unsubscribe, spam, event)", step)
	}
	if why := m.keyOff(k, m.selected()); why != "" {
		return "", errors.New(why)
	}
	drive(m, func() tea.Cmd { _, c := m.key(k); return c }())
	if m.confirm != nil || m.confirmSpam != nil { // unsubscribe, spam: asked first
		drive(m, func() tea.Cmd { _, c := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")}); return c }())
	}
	if m.cal != nil { // event, calendar.run "here"
		for _, w := range m.cal.warn {
			fmt.Fprintln(os.Stderr, "warning:", w)
		}
		drive(m, m.calKey(tea.KeyMsg{Type: tea.KeyEnter}))
	}
	if m.flashErr {
		return "", errors.New(m.flash)
	}
	return m.flash, nil
}

// drive runs cmd and what follows from it to the end, batches one by one.
func drive(m *mailModel, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if b, ok := msg.(tea.BatchMsg); ok {
		for _, c := range b {
			drive(m, c)
		}
		return
	}
	if msg == nil {
		return
	}
	_, next := m.Update(msg)
	drive(m, next)
}
