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
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/msginfo"
	"github.com/drselump14/mailsync/internal/views"
)

type inboxMsg struct {
	ID           string    `json:"id"`
	Subject      string    `json:"subject"`
	From         string    `json:"from"`
	Date         time.Time `json:"date"`
	DateRelative string    `json:"date_relative"`
	Account      string    `json:"account"`
	Unread       bool      `json:"unread"`
	Path         string    `json:"path"`
}

func inboxDir(cfg *config.Config, a *config.Account) string {
	lay := cfg.General.Layout(a)
	return lay.MaildirPath(lay.Resolve("INBOX", '/'))
}

// inboxMessages lists every account's INBOX, newest first, merged by
// Message-ID.
func inboxMessages(cfg *config.Config) []inboxMsg {
	seen := map[string]bool{}
	var out []inboxMsg
	for i := range cfg.Accounts {
		a := &cfg.Accounts[i]
		dir := inboxDir(cfg, a)
		for _, sub := range []string{"new", "cur"} {
			ents, _ := os.ReadDir(filepath.Join(dir, sub))
			for _, e := range ents {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				flags := maildir.FlagsOf(e.Name())
				if strings.ContainsRune(flags, 'T') {
					continue
				}
				p := filepath.Join(dir, sub, e.Name())
				data, err := os.ReadFile(p)
				if err != nil {
					continue
				}
				d := msginfo.Extract(data, 0)
				from, _ := msginfo.Parse(data)
				key := d.MessageID
				if key == "" {
					key = p
				}
				if seen[key] {
					continue
				}
				seen[key] = true
				m := inboxMsg{ID: strings.Trim(d.MessageID, "<>"), Subject: d.Subject, From: from,
					Account: a.Name, Unread: !strings.ContainsRune(flags, 'S'), Path: p}
				if d.Date > 0 {
					m.Date = time.Unix(d.Date, 0)
				} else if fi, err := os.Stat(p); err == nil {
					m.Date = fi.ModTime()
				}
				m.DateRelative = relTime(m.Date)
				out = append(out, m)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date.After(out[j].Date) })
	return out
}

func relTime(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
	return t.Format("2006-01-02")
}

// inboxCmd: mailsync inbox [--unread] [--limit N] [--json|--alfred|--count] [-i]
func inboxCmd(cfgPath string, args []string) error {
	fs := flag.NewFlagSet("inbox", flag.ContinueOnError)
	unread := fs.Bool("unread", false, "only unread messages")
	limit := fs.Int("limit", 0, "show at most N messages (0 = all)")
	asJSON := fs.Bool("json", false, "JSON: {count, unread, messages[]} (e.g. Übersicht widget)")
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
	all := inboxMessages(cfg)
	nUnread := 0
	var msgs []inboxMsg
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
		if msgs == nil {
			msgs = []inboxMsg{}
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"count": len(all), "unread": nUnread, "messages": msgs})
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
	for _, m := range inboxMessages(cfg) {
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
		if folder == inboxDir(cfg, &cfg.Accounts[i]) && cfg.Views.Enabled {
			folder = views.Dir(cfg.Views.Root, views.Inbox)
		}
	}
	pattern := regexMeta.ReplaceAllString(id, `\$0`)
	push := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `<`, `\<`).Replace(pattern)
	return []string{"neomutt", "-f", folder, "-e",
		fmt.Sprintf(`push "<first-entry><search>~i %s<enter><display-message>"`, push)}
}
