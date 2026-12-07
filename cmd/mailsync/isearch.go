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
	"syscall"
	"time"

	"github.com/drselump14/mailsync/internal/ask"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/msginfo"
	"github.com/drselump14/mailsync/internal/searchui"
)

// Interactive search (internal/searchui: vim-style query line, live
// results, preview), ideally in a kitty overlay on neomutt. Choosing a message writes the results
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

// overlayEnv is passed from our environment to the kitty overlay.
var overlayEnv = []string{"PATH", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"}

type isearchOpts struct {
	maildir, pane, query string
	inner                bool
	fromMutt             bool // run by a neomutt/mutt macro (else: from a terminal)
}

// launchedFromMutt reports whether a (neo)mutt process is among our
// nearest ancestors (macros run commands via "sh -c").
func launchedFromMutt() bool {
	pid := os.Getppid()
	for range 4 {
		if pid <= 1 {
			return false
		}
		out, err := exec.Command("ps", "-o", "ppid=,comm=", "-p", fmt.Sprint(pid)).Output()
		if err != nil {
			return false
		}
		f := strings.Fields(string(out))
		if len(f) < 2 {
			return false
		}
		if strings.Contains(filepath.Base(f[1]), "mutt") {
			return true
		}
		fmt.Sscan(f[0], &pid)
	}
	return false
}

// isearch launches the UI: from neomutt in a kitty overlay (when possible)
// or in place; from a terminal in place, then opens neomutt on the choice.
func isearch(ctx context.Context, cfg *config.Config, cfgPath string, o isearchOpts) error {
	muttrc := stateFile(cfg, "search.muttrc")
	if err := os.WriteFile(muttrc, nil, 0o600); err != nil { // nothing to do until a choice is made
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if !o.inner && !o.fromMutt {
		o.fromMutt = launchedFromMutt()
	}
	if !o.inner && o.fromMutt && o.pane != "none" {
		if kitty, err := exec.LookPath("kitty"); err == nil {
			// The focused kitty window is where the user pressed the key.
			// $KITTY_WINDOW_ID is unreliable: under tmux/dtach, neomutt
			// keeps the id of the window its session was started in.
			to, win := focusedKitty(ctx, kitty)
			isearchLog(cfg, "launch: focused=%s@%s env KITTY_WINDOW_ID=%q", win, to, os.Getenv("KITTY_WINDOW_ID"))
			if win != "" {
				// New kitty windows get kitty's environment, not ours: pass
				// along what the tools we run need. PATH finds them; the
				// XDG dirs locate their config (aichat without
				// XDG_CONFIG_HOME reads ~/Library/Application Support,
				// where the ask role doesn't exist).
				args := []string{"@", "--to", to, "launch", "--title", "mail search", "--cwd", "current",
					"--next-to", "id:" + win, "--env", "MAILSYNC_NEOMUTT_WINDOW=" + win,
					"--env", "MAILSYNC_KITTY_TO=" + to}
				for _, k := range overlayEnv {
					if v, ok := os.LookupEnv(k); ok {
						args = append(args, "--env", k+"="+v)
					}
				}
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
	err = isearchLoop(ctx, cfg, muttrc, o)
	if err != nil && o.inner {
		// The window closes when we exit: keep the error readable.
		fmt.Fprintf(os.Stderr, "mailsync search: %v\n(press enter)", err)
		fmt.Scanln()
	}
	return err
}

func isearchLoop(ctx context.Context, cfg *config.Config, muttrc string, o isearchOpts) error {
	isearchLog(cfg, "ui start: inner=%v neomutt-window=%q", o.inner, os.Getenv("MAILSYNC_NEOMUTT_WINDOW"))
	x, err := index.Open(cfg.Index.Path)
	if err != nil {
		return err
	}
	defer x.Close()
	if m, err := loadEmbedder(cfg); err == nil && m != nil {
		defer m.Close()
		x.Embedder = m
	}
	asker := searchAsker(ctx, cfg, x)
	target, to := os.Getenv("MAILSYNC_NEOMUTT_WINDOW"), os.Getenv("MAILSYNC_KITTY_TO")
	terminal := !o.inner && !o.fromMutt // from a shell: open neomutt ourselves
	var chosenID string
	err = searchui.Run(searchui.Options{
		Query: o.query,
		Search: func(ctx context.Context, q string, newest bool) ([]index.Result, error) {
			return x.SearchSorted(ctx, q, 300, newest)
		},
		Open: func(q, path string, newest bool, shown []index.Result) error {
			rs := shown
			if rs == nil {
				var err error
				if rs, err = x.SearchSorted(ctx, q, 500, newest); err != nil {
					return err
				}
			}
			if terminal {
				if err := writeResults(o.maildir, rs, q, 0); err != nil {
					return err
				}
				for _, r := range rs {
					if r.Path == path {
						chosenID = strings.Trim(r.MessageID, "<> ")
					}
				}
				return nil
			}
			if err := chooseResult(muttrc, o.maildir, q, path, rs); err != nil {
				return err
			}
			if target != "" {
				return tellNeomutt(ctx, to, target, muttrc)
			}
			return nil
		},
		Ask:      asker,
		KeepOpen: target != "", // beside neomutt, ctrl-o keeps searching
	})
	if err != nil || !terminal || chosenID == "" {
		return err
	}
	// Replace this process with neomutt on the results, at the message.
	nm, err := exec.LookPath("neomutt")
	if err != nil {
		return err
	}
	dir, _ := filepath.Abs(o.maildir)
	pattern := regexMeta.ReplaceAllString(chosenID, `\$0`)
	push := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `<`, `\<`).Replace(pattern)
	x.Close()
	return syscall.Exec(nm, []string{"neomutt", "-R", "-f", dir, "-e",
		fmt.Sprintf(`push "<first-entry><search>~i %s<enter><display-message>"`, push)}, os.Environ())
}

// chooseResult writes the result set as a maildir and a muttrc snippet
// that opens it on the chosen message.
func chooseResult(muttrc, dir, query, path string, rs []index.Result) error {
	if err := writeResults(dir, rs, query, 0); err != nil {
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

// searchAsker is AI mode (ctrl-s) of the search UI: the LLM (mailsync ask,
// which sees the question only, no mail) writes the searches. It is set
// up once; nil when no LLM is configured.
func searchAsker(ctx context.Context, cfg *config.Config, x *index.Index) searchui.Asker {
	llm, _, err := askLLM(ctx, cfg, "", "")
	if err != nil {
		isearchLog(cfg, "ai mode off: %v", err)
		return nil
	}
	accounts := accountNames(cfg)
	return func(ctx context.Context, question string) ([]string, []index.Result, int, error) {
		f, err := ask.Find(ctx, llm, x, question, accounts, 100, time.Now())
		if err != nil {
			return nil, nil, 0, err
		}
		searches := f.Searches
		if f.Fallback {
			searches = []string{"(as typed) " + question}
		}
		return searches, f.Results, f.Core, nil
	}
}
