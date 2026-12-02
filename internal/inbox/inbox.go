// Package inbox lists INBOX mail across accounts (newest first, merged by
// Message-ID) for the CLI, widgets and the HTTP API.
package inbox

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/msginfo"
)

type Message struct {
	ID           string    `json:"id"`
	Subject      string    `json:"subject"`
	From         string    `json:"from"`
	Date         time.Time `json:"date"`
	DateRelative string    `json:"date_relative"`
	Account      string    `json:"account"`
	Unread       bool      `json:"unread"`
	Path         string    `json:"path,omitempty"`
}

func Dir(cfg *config.Config, a *config.Account) string {
	lay := cfg.General.Layout(a)
	return lay.MaildirPath(lay.Resolve("INBOX", '/'))
}

// inboxMessages lists every account's INBOX, newest first, merged by
// Message-ID.
func Messages(cfg *config.Config) []Message {
	seen := map[string]bool{}
	var out []Message
	for i := range cfg.Accounts {
		a := &cfg.Accounts[i]
		dir := Dir(cfg, a)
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
				m := Message{ID: strings.Trim(d.MessageID, "<>"), Subject: d.Subject, From: from,
					Account: a.Name, Unread: !strings.ContainsRune(flags, 'S'), Path: p}
				if d.Date > 0 {
					m.Date = time.Unix(d.Date, 0)
				} else if fi, err := os.Stat(p); err == nil {
					m.Date = fi.ModTime()
				}
				m.DateRelative = RelTime(m.Date)
				out = append(out, m)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date.After(out[j].Date) })
	return out
}

func RelTime(t time.Time) string {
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

// Summary is the inbox at a glance.
type Summary struct {
	Count    int       `json:"count"`
	Unread   int       `json:"unread"`
	Messages []Message `json:"messages"`
}

// Summarize lists the inbox; unreadOnly filters messages (counts cover
// the whole inbox); limit caps messages (0 = all).
func Summarize(cfg *config.Config, unreadOnly bool, limit int) Summary {
	all := Messages(cfg)
	s := Summary{Count: len(all), Messages: []Message{}}
	for _, m := range all {
		if m.Unread {
			s.Unread++
		}
		if (!unreadOnly || m.Unread) && (limit <= 0 || len(s.Messages) < limit) {
			s.Messages = append(s.Messages, m)
		}
	}
	return s
}
