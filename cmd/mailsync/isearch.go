package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/msginfo"
)

// Interactive search: fzf with live results and a preview, ideally in a
// kitty split next to neomutt. Choosing a message writes the results
// maildir plus a muttrc snippet that opens it, and (in a kitty split)
// types ":source <snippet>" into the neomutt window.
//
// neomutt macro (works with and without kitty):
//
//	macro index,pager \\ "<shell-escape>mailsync search -i<enter><enter-command>source ~/.local/state/mailsync/search.muttrc<enter>"

const (
	ansiReset  = "\x1b[0m"
	ansiDim    = "\x1b[2m"
	ansiBold   = "\x1b[1m"
	ansiCyan   = "\x1b[36m"
	ansiYellow = "\x1b[33m"
	ansiMark   = "\x1b[1;33m"
)

func stateFile(cfg *config.Config, name string) string {
	return filepath.Join(filepath.Dir(cfg.Index.Path), name)
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

type isearchOpts struct {
	maildir, pane, query string
	inner                bool
}

// isearch launches the UI in a kitty split (when possible) or runs it here.
func isearch(ctx context.Context, cfg *config.Config, cfgPath string, o isearchOpts) error {
	muttrc := stateFile(cfg, "search.muttrc")
	if err := os.WriteFile(muttrc, nil, 0o600); err != nil { // nothing to do until a choice is made
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if _, err := exec.LookPath("fzf"); err != nil {
		err = fmt.Errorf("interactive search needs fzf on PATH (brew install fzf)")
		if o.inner {
			fmt.Fprintf(os.Stderr, "mailsync search: %v\n(press enter)", err)
			fmt.Scanln()
		}
		return err
	}
	win := os.Getenv("KITTY_WINDOW_ID")
	if !o.inner && o.pane != "none" && win != "" {
		if kitty, err := exec.LookPath("kitty"); err == nil {
			// New kitty windows get kitty's environment, whose PATH lacks
			// the user's (e.g. Homebrew's fzf): pass ours along.
			args := []string{"@", "launch", "--title", "mail search", "--cwd", "current",
				"--next-to", "id:" + win, "--env", "MAILSYNC_NEOMUTT_WINDOW=" + win,
				"--env", "PATH=" + os.Getenv("PATH")}
			if o.pane == "overlay" {
				args = append(args, "--type", "overlay")
			} else {
				args = append(args, "--type", "window", "--location", o.pane)
			}
			args = append(args, self, "-c", cfgPath, "search", "-i", "--inner", "--maildir", o.maildir)
			if o.query != "" {
				args = append(args, "--", o.query)
			}
			if out, err := exec.CommandContext(ctx, kitty, args...).CombinedOutput(); err == nil {
				return nil
			} else {
				fmt.Fprintf(os.Stderr, "kitty launch failed (%v: %s); searching here\n", err, bytes.TrimSpace(out))
			}
		}
	}
	err = isearchLoop(ctx, cfg, cfgPath, self, muttrc, o)
	if err != nil && o.inner {
		// The window closes when we exit: keep the error readable.
		fmt.Fprintf(os.Stderr, "mailsync search: %v\n(press enter)", err)
		fmt.Scanln()
	}
	return err
}

func isearchLoop(ctx context.Context, cfg *config.Config, cfgPath, self, muttrc string, o isearchOpts) error {
	base := shq(self) + " -c " + shq(cfgPath)
	reload := "reload(sleep 0.1; " + base + " search --format fzf --limit 300 -- {q} 2>/dev/null || true)"
	query := o.query
	target := os.Getenv("MAILSYNC_NEOMUTT_WINDOW")
	for {
		cmd := exec.CommandContext(ctx, "fzf",
			"--ansi", "--disabled", "--no-sort", "--layout=reverse", "--info=inline-right",
			"--delimiter=\t", "--with-nth=2..", "--print-query", "--expect=ctrl-o",
			"--query", query, "--prompt", "mail> ",
			"--header", "enter: open · ctrl-o: open, keep searching · esc: close · ≈ similar meaning\n"+
				"from: to: subject: account: folder: is:unread after:YYYY-MM-DD -word \"phrase\"",
			"--bind", "start:"+reload, "--bind", "change:"+reload,
			"--preview", base+" show --highlight {q} -- {1}",
			"--preview-window", "down,55%,wrap,border-top")
		cmd.Stdin, cmd.Stderr = os.Stdin, os.Stderr
		out, err := cmd.Output()
		if err != nil { // esc / ctrl-c / no selection
			return nil
		}
		lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
		if len(lines) < 3 {
			return nil
		}
		query, key, sel := lines[0], lines[1], lines[2]
		path, _, _ := strings.Cut(sel, "\t")
		if err := chooseResult(ctx, cfg, muttrc, o.maildir, query, path); err != nil {
			return err
		}
		if target != "" {
			if err := tellNeomutt(ctx, target, muttrc); err != nil {
				return err
			}
		}
		if key != "ctrl-o" || target == "" {
			return nil
		}
	}
}

// chooseResult writes the full result set as a maildir and a muttrc
// snippet that opens it on the chosen message.
func chooseResult(ctx context.Context, cfg *config.Config, muttrc, dir, query, path string) error {
	x, err := index.Open(cfg.Index.Path)
	if err != nil {
		return err
	}
	defer x.Close()
	if m, err := loadEmbedder(cfg); err == nil && m != nil {
		defer m.Close()
		x.Embedder = m
	}
	t0 := time.Now()
	rs, err := x.Search(ctx, query, 500)
	if err != nil {
		return err
	}
	if err := writeResults(dir, rs, query, time.Since(t0)); err != nil {
		return err
	}
	var id string
	for _, r := range rs {
		if r.Path == path {
			id = r.MessageID
		}
	}
	dir, _ = filepath.Abs(dir)
	cmd := "<change-folder-readonly>" + dir + "<enter><first-entry>"
	if id = strings.Trim(id, "<> "); id != "" {
		cmd += "<search>~i " + regexMeta.ReplaceAllString(id, `\$0`) + "<enter><display-message>"
	}
	push := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(cmd)
	return os.WriteFile(muttrc, []byte(`push "`+push+`"`+"\n"), 0o600)
}

// tellNeomutt types ":source <muttrc>" into the neomutt kitty window and
// focuses it.
func tellNeomutt(ctx context.Context, window, muttrc string) error {
	send := exec.CommandContext(ctx, "kitty", "@", "send-text", "--match", "id:"+window, "--stdin")
	send.Stdin = strings.NewReader(":source " + muttrc + "\r")
	if out, err := send.CombinedOutput(); err != nil {
		return fmt.Errorf("kitty send-text: %v: %s", err, bytes.TrimSpace(out))
	}
	_ = exec.CommandContext(ctx, "kitty", "@", "focus-window", "--match", "id:"+window).Run()
	return nil
}

var snippetMark = strings.NewReplacer("[", ansiMark, "]", ansiReset+ansiDim)

// printFzf prints results as fzf lines: path<TAB>colored summary.
func printFzf(rs []index.Result) {
	for _, r := range rs {
		mark := "  "
		if r.Semantic {
			mark = ansiCyan + "≈ " + ansiReset
		}
		unread := ""
		if !strings.Contains(r.Flags, "S") {
			unread = ansiBold
		}
		snip := strings.ReplaceAll(r.Snippet, "\t", " ")
		if !r.Semantic {
			snip = snippetMark.Replace(snip)
		}
		fmt.Printf("%s\t%s%s %s%-10s%s %s%-20s%s %s%s  %s%s%s\n",
			r.Path, mark, ansiDim+r.Date.Format("2006-01-02")+ansiReset,
			ansiCyan, clip(r.Account, 10), ansiReset,
			unread, clip(fromName(r.From), 20), ansiReset,
			unread, clip(strings.ReplaceAll(r.Subject, "\t", " "), 70)+ansiReset,
			ansiDim, clip(snip, 120), ansiReset)
	}
}

// showCmd: mailsync show [--highlight QUERY] PATH  (readable message)
func showCmd(args []string) error {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	hl := fs.String("highlight", "", "highlight this query's terms")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: mailsync show [--highlight query] <file>")
	}
	data, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	d, names := msginfo.Readable(data, 64<<10)
	var re *regexp.Regexp
	if terms := index.Terms(*hl); len(terms) > 0 {
		var parts []string
		for _, t := range terms {
			parts = append(parts, regexp.QuoteMeta(t))
		}
		re = regexp.MustCompile("(?i)" + strings.Join(parts, "|"))
	}
	mark := func(s string) string {
		if re == nil {
			return s
		}
		return re.ReplaceAllStringFunc(s, func(m string) string { return ansiMark + m + ansiReset })
	}
	date := ""
	if d.Date > 0 {
		date = time.Unix(d.Date, 0).Format("2006-01-02 15:04")
	}
	fmt.Printf("%sFrom:%s    %s\n", ansiDim, ansiReset, mark(d.From))
	if d.To != "" {
		fmt.Printf("%sTo:%s      %s\n", ansiDim, ansiReset, clip(d.To, 200))
	}
	fmt.Printf("%sDate:%s    %s\n", ansiDim, ansiReset, date)
	fmt.Printf("%sSubject:%s %s%s%s\n", ansiDim, ansiReset, ansiBold, mark(d.Subject), ansiReset)
	if len(names) > 0 {
		fmt.Printf("%sFiles:%s   %s\n", ansiDim, ansiReset, strings.Join(names, ", "))
	}
	fmt.Println()
	fmt.Println(mark(d.Body))
	return nil
}
