package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/mail"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/msginfo"
	"github.com/drselump14/mailsync/internal/newsletter"
	"github.com/drselump14/mailsync/internal/views"
)

const triageHelp = `usage:
  mailsync triage [-a]                       INBOX split into important and bulk (unread; -a: all), with why
  mailsync triage important [-d] ADDR|-...   always important: this sender (-d: its whole domain)
  mailsync triage bulk [-d] ADDR|-...        always bulk
  mailsync triage forget [-d] ADDR|-...      back to automatic
  mailsync triage senders                    your overrides

Important mail is what you read one by one; bulk is newsletters,
notifications and automated mail (an unsubscribe link, List-Id,
Precedence: bulk, Auto-Submitted) that you mark read in a batch. With
views: {triage: true} the daemon keeps ~/.mail/@Important and @Bulk.
ADDR "-" reads a message on stdin and uses its From (for neomutt's
<pipe-message>).
`

func triageCmd(ctx context.Context, cfgPath string, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "important", "bulk", "forget":
			return triageSet(cfgPath, args[0], args[1:])
		case "senders":
			return triageSenders(cfgPath)
		}
	}
	fs := flag.NewFlagSet("triage", flag.ContinueOnError)
	all := fs.Bool("a", false, "read mail too")
	fs.Usage = func() { fmt.Fprint(os.Stderr, triageHelp+"\nflags:\n"); fs.PrintDefaults() }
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
	senders, err := newsletter.LoadSenders(sendersFile(cfg))
	if err != nil {
		return err
	}
	type row struct {
		acct, from, subj, why string
		date                  time.Time
		cat                   newsletter.Category
	}
	var rows []row
	for acct, dir := range views.InboxDirs(cfg) {
		for _, sub := range []string{"new", "cur"} {
			ents, _ := os.ReadDir(filepath.Join(dir, sub))
			for _, e := range ents {
				_, flags, _ := strings.Cut(e.Name(), ":2,")
				flags = maildir.NormFlags(flags)
				if e.IsDir() || strings.ContainsRune(flags, 'T') || (!*all && strings.ContainsRune(flags, 'S')) {
					continue
				}
				data, err := os.ReadFile(filepath.Join(dir, sub, e.Name()))
				if err != nil {
					continue
				}
				in := msginfo.ParseAll(data)
				var date time.Time
				if m, err := mail.ReadMessage(bytes.NewReader(data)); err == nil {
					date, _ = m.Header.Date()
				}
				c, why := newsletter.Classify(data, senders)
				rows = append(rows, row{acct, in.From, in.Subject, why, date, c})
			}
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].cat != rows[j].cat {
			return rows[i].cat == newsletter.Important
		}
		return rows[i].date.After(rows[j].date)
	})
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	var n [2]int
	for _, r := range rows {
		k := 0
		if r.cat == newsletter.Bulk {
			k = 1
		}
		n[k]++
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", strings.ToUpper(string(r.cat)), r.date.Local().Format("01-02 15:04"), r.acct,
			clip(r.from, 22), clip(r.subj, 50), r.why)
	}
	tw.Flush()
	what := "unread"
	if *all {
		what = "INBOX"
	}
	fmt.Fprintf(os.Stderr, "%d important, %d bulk (%s) · mailsync triage important|bulk ADDR to override\n", n[0], n[1], what)
	return nil
}

func sendersFile(cfg *config.Config) string { return stateFile(cfg, "senders.json") }

// triageSet records an override for each ADDR ("-": From of the message on stdin).
func triageSet(cfgPath, what string, args []string) error {
	fs := flag.NewFlagSet("triage "+what, flag.ContinueOnError)
	domain := fs.Bool("d", false, "the sender's whole domain (@example.com)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return fmt.Errorf("usage: mailsync triage %s [-d] ADDR|-...", what)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	path := sendersFile(cfg)
	s, err := newsletter.LoadSenders(path)
	if err != nil {
		return err
	}
	for _, a := range fs.Args() {
		if a == "-" {
			data, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
			if err != nil {
				return err
			}
			if a = msginfo.ParseAll(data).Addr; a == "" {
				return fmt.Errorf("no From address in the message on stdin")
			}
		}
		key := triageKey(a, *domain)
		if key == "" {
			return fmt.Errorf("%q: not an address", a)
		}
		if what == "forget" {
			delete(s, key)
			fmt.Printf("%s: automatic\n", key)
		} else {
			s[key] = newsletter.Category(what)
			fmt.Printf("%s: always %s\n", key, what)
		}
	}
	if err := s.Save(path); err != nil {
		return err
	}
	if !cfg.Views.Triage {
		return nil
	}
	// Rewrite the neomutt scores now (the daemon would within a second),
	// so a macro can source them right away.
	e := &views.Engine{Cfg: cfg, SendersPath: path, Log: slog.New(slog.DiscardHandler)}
	return e.WriteTriage()
}

// triageKey: the address, or "@domain" (from an address or a domain).
func triageKey(a string, domain bool) string {
	a, _ = newsletter.Addr(a)
	if a == "" {
		return ""
	}
	if !domain {
		if !strings.Contains(a, "@") {
			return "@" + strings.TrimPrefix(a, "@") // a bare domain given
		}
		return a
	}
	_, d, ok := strings.Cut(a, "@")
	if !ok {
		d = a
	}
	return "@" + d
}

func triageSenders(cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	s, err := newsletter.LoadSenders(sendersFile(cfg))
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(s))
	for k := range s {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if s[keys[i]] != s[keys[j]] {
			return s[keys[i]] == newsletter.Important
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys {
		fmt.Printf("%-10s %s\n", s[k], k)
	}
	if len(keys) == 0 {
		fmt.Fprintln(os.Stderr, "no overrides yet: mailsync triage important|bulk ADDR")
	}
	return nil
}
