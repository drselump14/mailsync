package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/daemon"
	"github.com/drselump14/mailsync/internal/inbox"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/summary"
	"github.com/drselump14/mailsync/internal/views"
)

// inboxCmd: mailsync inbox [--unread] [--limit N] [--json|--alfred|--count] [-i]
func inboxCmd(cfgPath string, args []string) error {
	fs := flag.NewFlagSet("inbox", flag.ContinueOnError)
	unread := fs.Bool("unread", false, "only unread messages")
	limit := fs.Int("limit", 0, "show at most N messages (0 = all)")
	asJSON := fs.Bool("json", false, "JSON: {count, unread, overview, messages[]} (e.g. Übersicht widget)")
	alfred := fs.Bool("alfred", false, "Alfred Script Filter JSON (arg = Message-ID)")
	count := fs.Bool("count", false, "print only the number of messages (e.g. sketchybar)")
	interactive := fs.Bool("i", false, "then ask which message to open in neomutt")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	all := inbox.Messages(cfg)
	nUnread := 0
	var msgs []inbox.Message
	for _, m := range all {
		if m.Unread {
			nUnread++
		}
		if !*unread || m.Unread {
			msgs = append(msgs, m)
		}
	}
	total := len(msgs)
	if *limit > 0 && len(msgs) > *limit {
		msgs = msgs[:*limit]
	}
	switch {
	case *count:
		fmt.Println(total)
		return nil
	case *asJSON:
		// The summaries the daemon made (cache only, no model asked).
		type jsonMsg struct {
			inbox.Message
			Summary string `json:"summary,omitempty"`
			Action  string `json:"action,omitempty"`
		}
		z := summary.New(cfg.Summary, summary.CachePath(cfg))
		out := []jsonMsg{}
		for _, m := range msgs {
			j := jsonMsg{Message: m}
			if l, ok := z.Cached(m.ID); ok && m.ID != "" {
				j.Summary, j.Action = l.Text, l.Action
			}
			out = append(out, j)
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"count": len(all), "unread": nUnread, "messages": out,
			"overview": daemon.CachedOverview(cfg, z)})
	case *alfred:
		items := []map[string]string{}
		for _, m := range msgs {
			t := m.Subject
			if t == "" {
				t = "(no subject)"
			}
			items = append(items, map[string]string{"title": t, "subtitle": m.From + " — " + m.DateRelative + " · " + m.Account, "arg": m.ID})
		}
		if len(items) == 0 {
			items = append(items, map[string]string{"title": "Inbox zero 🎉", "valid": "false"})
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"items": items})
	}
	// Terminal view.
	fmt.Printf("\x1b[31m✉️  %d\x1b[0m in Inbox · \x1b[31m%d\x1b[0m unread\n", len(all), nUnread)
	if len(msgs) == 0 {
		fmt.Println("   Inbox zero 🎉")
		return nil
	}
	for i, m := range msgs {
		dot := " "
		if m.Unread {
			dot = "\x1b[33m●\x1b[0m"
		}
		fmt.Printf("%3d %s %-11s \x1b[90m%-12s\x1b[0m \x1b[90m%-20s\x1b[0m %s\n", i+1, dot, m.Date.Format("01-02 15:04"),
			clip(m.Account, 12), clip(fromName(m.From), 20), clip(m.Subject, 70))
	}
	if !*interactive {
		return nil
	}
	fmt.Print("open #: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || n < 1 || n > len(msgs) {
		return nil
	}
	return openMessage(cfg, msgs[n-1].ID, msgs[n-1].Path)
}

// openCmd: mailsync open <message-id>
func openCmd(cfgPath string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: mailsync open <message-id>")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	id := strings.Trim(strings.TrimPrefix(args[0], "id:"), "<>")
	for _, m := range inbox.Messages(cfg) {
		if m.ID == id {
			return openMessage(cfg, id, m.Path)
		}
	}
	// Not in an INBOX: look it up in the search index.
	if x, err := index.Open(cfg.Index.Path); err == nil {
		defer x.Close()
		if p := x.PathOf(id); p != "" {
			return openMessage(cfg, id, p)
		}
	}
	return fmt.Errorf("message <%s> not found", id)
}

var regexMeta = regexp.MustCompile(`[\\.^$|?*+()\[\]{}]`)

// openMessage replaces this process with neomutt, opened on the message's
// folder (the @Inbox view for INBOX mail) and positioned on the message.
func openMessage(cfg *config.Config, id, path string) error {
	nm, err := exec.LookPath("neomutt")
	if err != nil {
		return fmt.Errorf("neomutt not found in PATH")
	}
	return syscall.Exec(nm, neomuttArgs(cfg, id, path), os.Environ())
}

// neomuttArgs: open the message's folder (the @Inbox view for INBOX mail)
// positioned on the message (~i = Message-ID regex).
func neomuttArgs(cfg *config.Config, id, path string) []string {
	folder := filepath.Dir(filepath.Dir(path))
	for i := range cfg.Accounts {
		if folder == inbox.Dir(cfg, &cfg.Accounts[i]) && cfg.Views.Enabled {
			folder = views.Dir(cfg.Views.Root, views.Inbox)
		}
	}
	pattern := regexMeta.ReplaceAllString(id, `\$0`)
	push := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `<`, `\<`).Replace(pattern)
	return []string{"neomutt", "-f", folder, "-e",
		fmt.Sprintf(`push "<first-entry><search>~i %s<enter><display-message>"`, push)}
}
