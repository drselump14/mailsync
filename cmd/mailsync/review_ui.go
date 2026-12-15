package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/drselump14/mailsync/internal/compose"
	"github.com/drselump14/mailsync/internal/config"
)

// outgoing is a mail written for the user (by an AI, through mailsync mcp),
// to be sent only from the window it is reviewed in.
type outgoing struct {
	Draft   compose.Draft
	Orig    string // the mail it answers
	Account string // that mail's
}

// reviewWindow opens the mail in a kitty window of its own.
func reviewWindow(ctx context.Context, cfg *config.Config, cfgPath string, d outgoing) error {
	return kittyWith(ctx, cfg, cfgPath, d, "os-window", "mail to send", "review", "--file")
}

// reviewCmd: mailsync review --file F (internal), the window's side.
func reviewCmd(ctx context.Context, cfgPath string, args []string) error {
	fs := flag.NewFlagSet("review", flag.ContinueOnError)
	file := fs.String("file", "", "the mail to review (deleted)")
	if err := fs.Parse(args); err != nil || *file == "" {
		return errors.Join(err, errors.New("mailsync review is used by mailsync mcp"))
	}
	err := func() error {
		data, err := os.ReadFile(*file)
		os.Remove(*file)
		if err != nil {
			return err
		}
		var d outgoing
		if err := json.Unmarshal(data, &d); err != nil {
			return err
		}
		cfg, err := config.Load(cfgPath)
		if err != nil {
			return err
		}
		w, err := newReviewWin(cfg, d)
		if err != nil {
			return err
		}
		_, err = tea.NewProgram(w, tea.WithAltScreen(), tea.WithContext(ctx)).Run()
		return err
	}()
	if err != nil { // the window closes when we exit: keep the error readable
		fmt.Fprintf(os.Stderr, "mailsync: %v\n(press enter)", err)
		fmt.Scanln()
	}
	return nil
}

// reviewWin is the review of a written mail, as in mailsync tui (y sends,
// e edits, d discards), in a window of its own. It scrolls, and only sends
// once all of it was on screen.
type reviewWin struct {
	m      *mailModel
	scroll int
	seen   int // lines shown so far, from the top
	note   string
	over   bool
	own    bool // written by the user here (mailsync compose), not by an AI
}

type reviewClose struct{}

func newReviewWin(cfg *config.Config, d outgoing) (*reviewWin, error) {
	m := newMailModel(cfg)
	m.listView, m.source = true, "mcp"
	dir := stateFile(cfg, "drafts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	c := &composeState{path: filepath.Join(dir, time.Now().Format("20060102-150405.000")+"-review.eml"),
		base: d.Draft, draft: d.Draft, orig: d.Orig, acct: d.Account, ask: askDone, edited: true}
	if err := os.WriteFile(c.path, []byte(d.Draft.Text()), 0o600); err != nil { // for e
		return nil, err
	}
	c.err = m.check(d.Draft)
	m.comp = c
	return &reviewWin{m: m}, nil
}

func (w *reviewWin) Init() tea.Cmd {
	if c := w.m.comp; c != nil && c.ask == askDone && !c.edited { // nothing to ask: write
		return w.m.openEditor()
	}
	return nil
}

func (w *reviewWin) room() int { return max(1, w.m.height-2) }

func (w *reviewWin) lines() []string { return w.m.compLines(max(20, w.m.width)) }

func (w *reviewWin) look() {
	n := len(w.lines())
	w.scroll = max(0, min(w.scroll, n-w.room()))
	if w.scroll <= w.seen {
		w.seen = max(w.seen, w.scroll+w.room())
	}
}

func (w *reviewWin) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if w.over {
		switch msg.(type) {
		case reviewClose, tea.KeyMsg:
			return w, tea.Quit
		}
		return w, nil
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		w.m.width, w.m.height = msg.Width, msg.Height
		w.seen = 0 // wrapped anew
		w.look()
		return w, nil
	case mailEdited:
		w.seen, w.scroll = 0, 0
	case tea.KeyMsg:
		if w.m.comp.ask < askDone && msg.String() != "ctrl+c" { // typing an address or the subject
			break
		}
		w.note = ""
		switch msg.String() {
		case "j", "down":
			w.scroll++
		case "k", "up":
			w.scroll--
		case " ", "pgdown", "ctrl+d", "N":
			w.scroll += w.room() - 1
		case "pgup", "ctrl+u", "P":
			w.scroll -= w.room() - 1
		case "ctrl+c":
			if !w.m.comp.sending {
				w.m.discard()
				return w, tea.Quit
			}
			return w, nil
		case "y":
			if !w.own && w.seen < len(w.lines()) {
				w.note = "there is more below: read it to the end first (space)"
				return w, nil
			}
		}
		w.look()
	}
	_, cmd := w.m.update(msg)
	if w.m.comp == nil { // sent or discarded: what follows (flags, sync), then close
		w.over = true
		return w, tea.Sequence(cmd, tea.Tick(1200*time.Millisecond, func(time.Time) tea.Msg { return reviewClose{} }))
	}
	if _, ok := msg.(mailEdited); ok {
		w.look()
	}
	return w, cmd
}

func (w *reviewWin) View() string {
	width := max(20, w.m.width)
	bar := func(s string, st lipgloss.Style) string {
		s = ansi.Truncate(" "+s, width, "…")
		return st.Render(s + strings.Repeat(" ", max(0, width-lipgloss.Width(s))))
	}
	if w.over {
		return bar(w.m.flash, muMsg)
	}
	ls := w.lines()
	top := min(w.scroll, max(0, len(ls)-1))
	end := min(len(ls), top+w.room())
	title := "Written by an AI for you to check"
	if w.own {
		title = "New mail"
	}
	out := []string{bar(title, muBar)}
	out = append(out, ls[top:end]...)
	for len(out) < w.room()+1 {
		out = append(out, "")
	}
	foot, bad := w.m.composeFoot()
	if end < len(ls) {
		foot = fmt.Sprintf("%d more lines (space) · ", len(ls)-end) + foot
	}
	if w.note != "" {
		foot, bad = w.note, true
	}
	st := muMsg
	if bad {
		st = muErr
	}
	return strings.Join(append(out, bar(foot, st)), "\n")
}
