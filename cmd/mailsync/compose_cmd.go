package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/drselump14/mailsync/internal/compose"
	"github.com/drselump14/mailsync/internal/config"
)

// composeCmd: mailsync compose [MAILTO|ADDRESS], a new mail in this
// terminal, as n in mailsync tui. It is what opens mailto: links.
func composeCmd(ctx context.Context, cfgPath string, args []string) error {
	fs := flag.NewFlagSet("compose", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return errors.New("usage: mailsync compose [mailto:LINK|ADDRESS]")
	}
	link := fs.Arg(0)
	err := func() error {
		cfg, err := config.Load(cfgPath)
		if err != nil {
			return err
		}
		var d compose.Draft
		if link != "" {
			if d, err = compose.Mailto(link); err != nil {
				return err
			}
		}
		userPath()
		w, err := newComposeWin(cfg, d)
		if err != nil {
			return err
		}
		_, err = tea.NewProgram(w, tea.WithAltScreen(), tea.WithContext(ctx)).Run()
		return err
	}()
	if err != nil && link != "" { // opened by a link, the window closes when we exit: keep the error readable
		fmt.Fprintf(os.Stderr, "mailsync: %v\n(press enter)", err)
		fmt.Scanln()
		return nil
	}
	return err
}

// userPath adds where the editor and msmtp usually are to a PATH without
// them: a kitty started by a link has the system's only.
func userPath() {
	path := filepath.SplitList(os.Getenv("PATH"))
	home, _ := os.UserHomeDir()
	for _, d := range []string{filepath.Join(home, ".nix-profile", "bin"), "/opt/homebrew/bin", "/usr/local/bin"} {
		if st, err := os.Stat(d); err == nil && st.IsDir() && !slices.Contains(path, d) {
			path = append(path, d)
		}
	}
	os.Setenv("PATH", strings.Join(path, string(os.PathListSeparator)))
}

// newComposeWin is a window to write d in. What d lacks is asked first (To,
// else the subject), then the editor opens; y sends from the review.
func newComposeWin(cfg *config.Config, d compose.Draft) (*reviewWin, error) {
	m := newMailModel(cfg)
	m.listView = true
	m.startCompose("n")
	c := m.comp
	if c == nil {
		return nil, errors.New(m.flash)
	}
	d.From = c.draft.From
	c.base, c.draft, c.line = d, d, 0
	c.given = d.Subject != "" || d.Body != ""
	switch {
	case d.To == "":
		c.ask, c.in = askTo, nil
	case d.Subject == "":
		c.ask, c.in = askSubject, nil
	default:
		c.ask = askDone
	}
	return &reviewWin{m: m, own: true}, nil
}
