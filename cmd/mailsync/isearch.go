package main

import (
	"bytes"
	"context"
	"encoding/json"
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
	if !o.inner && o.pane != "none" {
		if kitty, err := exec.LookPath("kitty"); err == nil {
			// The focused kitty window is where the user pressed the key.
			// $KITTY_WINDOW_ID is unreliable: under tmux/dtach, neomutt
			// keeps the id of the window its session was started in.
			to, win := focusedKitty(ctx, kitty)
			isearchLog(cfg, "launch: focused=%s@%s env KITTY_WINDOW_ID=%q", win, to, os.Getenv("KITTY_WINDOW_ID"))
			if win != "" {
				// New kitty windows get kitty's environment, whose PATH
				// lacks the user's (e.g. Homebrew's fzf): pass ours along.
				args := []string{"@", "--to", to, "launch", "--title", "mail search", "--cwd", "current",
					"--next-to", "id:" + win, "--env", "MAILSYNC_NEOMUTT_WINDOW=" + win,
					"--env", "MAILSYNC_KITTY_TO=" + to, "--env", "PATH=" + os.Getenv("PATH")}
				if o.pane == "overlay" {
					args = append(args, "--type", "overlay")
				} else {
					args = append(args, "--type", "window", "--location", o.pane)
				}
				args = append(args, self, "-c", cfgPath, "search", "-i", "--inner", "--maildir", o.maildir)
				if o.query != "" {
					args = append(args, "--", o.query)
				}
				out, err := exec.CommandContext(ctx, kitty, args...).CombinedOutput()
				isearchLog(cfg, "kitty launch: err=%v out=%q", err, bytes.TrimSpace(out))
				if err == nil {
					return nil
				}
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
	logf := shq(stateFile(cfg, "search.log"))
	// The prompt carries the sort order (fzf exports it as $FZF_PROMPT):
	// "mail> " = newest first, "relevance> " = best match first.
	search := "s=date; case \"$FZF_PROMPT\" in *relevance*) s=relevance;; esac; " +
		base + " search --format fzf --limit 300 --sort $s -- {q} 2>>" + logf + " || true"
	reload := "reload(sleep 0.1; " + search + ")"
	toggle := `transform-prompt(printf %s "$FZF_PROMPT" | sed 's/relevance> /mail> /;t;s/mail> /relevance> /')+reload(` + search + ")"
	isearchLog(cfg, "ui start: inner=%v neomutt-window=%q TERM=%q SHELL=%q", o.inner, os.Getenv("MAILSYNC_NEOMUTT_WINDOW"), os.Getenv("TERM"), os.Getenv("SHELL"))
	query := o.query
	prompt := "mail> "
	promptFile := stateFile(cfg, "search.prompt")
	remember := "execute-silent(printf %s \"$FZF_PROMPT\" > " + shq(promptFile) + ")+"
	target := os.Getenv("MAILSYNC_NEOMUTT_WINDOW")
	to := os.Getenv("MAILSYNC_KITTY_TO")
	for {
		args := []string{
			"--ansi", "--disabled", "--no-sort", "--layout=reverse", "--info=inline-right",
			"--delimiter=\t", "--with-nth=2..", "--print-query", "--expect=ctrl-o",
			"--query", query, "--prompt", prompt,
			"--bind", "enter:" + remember + "accept", "--bind", "ctrl-o:" + remember + "accept",
			"--header", "enter: open · ctrl-o: open, keep searching · ctrl-s: newest/relevance · esc: vim normal mode (esc again/q: close) · ≈ similar meaning\n" +
				"from: to: subject: account: folder: is:unread after:YYYY-MM-DD -word \"phrase\"",
			"--bind", "start:" + vimInsert + "+" + reload, "--bind", "change:" + reload, "--bind", "ctrl-s:" + toggle,
			"--preview", base + " show --highlight {q} -- {1}",
			"--preview-window", "down,55%,wrap,border-top"}
		args = append(args, vimBinds()...)
		cmd := exec.CommandContext(ctx, "fzf", args...)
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
		if b, err := os.ReadFile(promptFile); err == nil && len(b) > 0 {
			prompt = string(b)
		}
		if err := chooseResult(ctx, cfg, muttrc, o.maildir, query, path, prompt == "mail> "); err != nil {
			return err
		}
		if target != "" {
			if err := tellNeomutt(ctx, to, target, muttrc); err != nil {
				return err
			}
		}
		if key != "ctrl-o" || target == "" {
			return nil
		}
	}
}

// Vim-style modal editing for the fzf query line. fzf has no modes, so
// normal-mode keys are bound up front and unbound in insert mode (where
// they type text); the prompt shows "[N] " in normal mode.
var vimNormal = [][2]string{
	{"h", "backward-char"}, {"l", "forward-char"}, {"w", "forward-word"}, {"e", "forward-word"},
	{"b", "backward-word"}, {"0", "beginning-of-line"}, {"^", "beginning-of-line"}, {"$", "end-of-line"},
	{"x", "delete-char"}, {"X", "backward-delete-char"}, {"D", "kill-line"},
	{"j", "down"}, {"k", "up"}, {"g", "first"}, {"G", "last"}, {"q", "abort"},
	{"i", "INSERT"}, {"a", "forward-char+INSERT"}, {"A", "end-of-line+INSERT"},
	{"I", "beginning-of-line+INSERT"}, {"s", "delete-char+INSERT"}, {"S", "clear-query+INSERT"},
	{"C", "kill-line+INSERT"},
}

// vimKeys: every key with a normal-mode binding, plus the remaining
// letters/digits (ignored in normal mode instead of typed).
func vimKeys() []string {
	seen := map[string]bool{}
	var keys []string
	for _, b := range vimNormal {
		seen[b[0]] = true
		keys = append(keys, b[0])
	}
	for _, r := range "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ123456789" {
		if k := string(r); !seen[k] {
			keys = append(keys, k)
		}
	}
	return keys
}

var (
	vimInsert = "unbind(" + strings.Join(vimKeys(), ",") + ")+transform-prompt(printf %s \"$FZF_PROMPT\" | sed 's/^\\[N\\] //')"
)

func vimBinds() []string {
	var out []string
	bound := map[string]bool{}
	for _, b := range vimNormal {
		out = append(out, "--bind", b[0]+":"+strings.ReplaceAll(b[1], "INSERT", vimInsert))
		bound[b[0]] = true
	}
	for _, k := range vimKeys() {
		if !bound[k] {
			out = append(out, "--bind", k+":ignore")
		}
	}
	// esc: insert -> normal; normal -> close
	out = append(out, "--bind", `esc:transform:case "$FZF_PROMPT" in "[N] "*) echo abort;; *) echo "rebind(`+
		strings.Join(vimKeys(), ",")+`)+change-prompt([N] $FZF_PROMPT)";; esac`)
	return out
}

// chooseResult writes the full result set as a maildir and a muttrc
// snippet that opens it on the chosen message.
func chooseResult(ctx context.Context, cfg *config.Config, muttrc, dir, query, path string, newest bool) error {
	x, err := index.Open(cfg.Index.Path)
	if err != nil {
		return err
	}
	defer x.Close()
	if m, err := loadEmbedder(cfg); err == nil && m != nil {
		defer m.Close()
		x.Embedder = m
	}
	x.NewestFirst = newest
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

// focusedKitty finds the focused kitty window across running kitty
// instances: (remote-control address, window id), or "" if none.
func focusedKitty(ctx context.Context, kitty string) (string, string) {
	var socks []string
	if l := os.Getenv("KITTY_LISTEN_ON"); l != "" {
		socks = append(socks, l)
		// listen_on unix:/tmp/name gives one socket per instance: /tmp/name-<pid>
		if p := strings.TrimPrefix(l, "unix:"); p != l {
			if i := strings.LastIndex(p, "-"); i > 0 {
				m, _ := filepath.Glob(p[:i] + "-*")
				for _, s := range m {
					if "unix:"+s != l {
						socks = append(socks, "unix:"+s)
					}
				}
			}
		}
	}
	for _, to := range socks {
		c, cancel := context.WithTimeout(ctx, time.Second)
		out, err := exec.CommandContext(c, kitty, "@", "--to", to, "ls").Output()
		cancel()
		if err != nil {
			continue
		}
		var osws []struct {
			Focused bool `json:"is_focused"`
			Tabs    []struct {
				Focused bool `json:"is_focused"`
				Windows []struct {
					ID      int  `json:"id"`
					Focused bool `json:"is_focused"`
				} `json:"windows"`
			} `json:"tabs"`
		}
		if json.Unmarshal(out, &osws) != nil {
			continue
		}
		for _, ow := range osws {
			if !ow.Focused {
				continue
			}
			for _, t := range ow.Tabs {
				for _, w := range t.Windows {
					if w.Focused {
						return to, fmt.Sprint(w.ID)
					}
				}
			}
		}
	}
	return "", ""
}

// isearchLog appends a line to search.log (diagnostics; no mail content).
func isearchLog(cfg *config.Config, format string, a ...any) {
	p := stateFile(cfg, "search.log")
	if fi, err := os.Stat(p); err == nil && fi.Size() > 1<<20 {
		os.Remove(p)
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s "+format+"\n", append([]any{time.Now().Format("15:04:05.000")}, a...)...)
}

// tellNeomutt types ":source <muttrc>" into the neomutt kitty window and
// focuses it.
func tellNeomutt(ctx context.Context, to, window, muttrc string) error {
	rc := []string{"@"}
	if to != "" {
		rc = append(rc, "--to", to)
	}
	send := exec.CommandContext(ctx, "kitty", append(rc, "send-text", "--match", "id:"+window, "--stdin")...)
	send.Stdin = strings.NewReader(":source " + muttrc + "\r")
	if out, err := send.CombinedOutput(); err != nil {
		return fmt.Errorf("kitty send-text: %v: %s", err, bytes.TrimSpace(out))
	}
	_ = exec.CommandContext(ctx, "kitty", append(rc, "focus-window", "--match", "id:"+window)...).Run()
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
