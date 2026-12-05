package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/newsletter"
)

const newslettersHelp = `usage:
  mailsync newsletters [flags]                   senders you can unsubscribe from, most mail first
  mailsync newsletters -i                        the same, interactive: mark senders and unsubscribe
  mailsync newsletters unsubscribe [-y] ADDR...  unsubscribe from senders (asks first unless -y)

A newsletter is mail that offers a way to unsubscribe: a List-Unsubscribe
header, or unsubscribe wording and link in the body (English, Japanese,
Indonesian). Unsubscribing uses one-click (RFC 8058, no browser) when the
sender supports it, else opens the unsubscribe page or mailto.
`

// newslettersCmd: mailsync newsletters [flags] | unsubscribe ADDR...
func newslettersCmd(ctx context.Context, cfgPath string, args []string) error {
	if len(args) > 0 && args[0] == "unsubscribe" {
		return unsubscribeCmd(ctx, cfgPath, args[1:])
	}
	fs := flag.NewFlagSet("newsletters", flag.ContinueOnError)
	since := fs.Int("days", 180, "look at mail from the last N days")
	account := fs.String("account", "", "only this account")
	n := fs.Int("n", 50, "senders to list (0 = all)")
	asJSON := fs.Bool("json", false, "print JSON")
	interactive := fs.Bool("i", false, "interactive: mark senders (space) and unsubscribe (u)")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, newslettersHelp+"\nflags:\n")
		fs.PrintDefaults()
	}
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
	t0 := time.Now()
	ss, scanned, err := scanNewsletters(ctx, cfg, *since, *account)
	if err != nil {
		return err
	}
	if *interactive {
		return newslettersUI(ctx, cfg, ss)
	}
	if *n > 0 && len(ss) > *n {
		ss = ss[:*n]
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(ss)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "MAILS\tLAST\tSENDER\tADDRESS\tHOW\tSTATUS\tLATEST SUBJECT")
	for _, s := range ss {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", s.Count, s.Last.Format("2006-01-02"), clip(s.Name, 20), s.Addr,
			howLabel(s.Info), statusLabel(s), clip(s.Subject, 50))
	}
	tw.Flush()
	fmt.Fprintf(os.Stderr, "%d senders in %d mails from the last %d days (%s) · mailsync newsletters unsubscribe ADDR, or -i\n",
		len(ss), scanned, *since, time.Since(t0).Round(100*time.Millisecond))
	return nil
}

func howLabel(i newsletter.Info) string {
	if m := i.Method(); m != "" {
		return m
	}
	return "no link"
}

func statusLabel(s newsletter.Sender) string {
	switch {
	case s.Unsubscribed.IsZero():
		return ""
	case s.Since > 0:
		return fmt.Sprintf("still sending (%d since %s)", s.Since, s.Unsubscribed.Format("01-02"))
	}
	return "unsubscribed " + s.Unsubscribed.Format("01-02")
}

// scanNewsletters reads every message of the last days days (from the
// index's list of files) and groups the newsletters by sender. It returns
// the senders and how many messages were read.
func scanNewsletters(ctx context.Context, cfg *config.Config, days int, account string) ([]newsletter.Sender, int, error) {
	x, err := index.Open(cfg.Index.Path)
	if err != nil {
		return nil, 0, err
	}
	defer x.Close()
	q := "after:" + time.Now().AddDate(0, 0, -days).Format("2006-01-02")
	if account != "" {
		q += " account:" + account
	}
	hits, err := x.Matches(ctx, q)
	if err != nil {
		return nil, 0, err
	}
	ids := make([]int64, len(hits))
	for i, h := range hits {
		ids[i] = h.ID
	}
	rs, err := x.Results(ctx, ids, nil)
	if err != nil {
		return nil, 0, err
	}
	ms := make([]newsletter.Mail, len(rs))
	var wg sync.WaitGroup
	work := make(chan int)
	for range runtime.NumCPU() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				r := rs[i]
				m := newsletter.Mail{From: r.From, Account: r.Account, Subject: r.Subject, Path: r.Path, Date: r.Date}
				if data, err := os.ReadFile(r.Path); err == nil {
					m.Info = newsletter.Detect(data)
				}
				ms[i] = m
			}
		}()
	}
	for i := range rs {
		if ctx.Err() != nil {
			break
		}
		work <- i
	}
	close(work)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	done, err := newsletter.LoadUnsubscribed(unsubscribedFile(cfg))
	if err != nil {
		return nil, 0, err
	}
	return newsletter.Group(ms, done), len(rs), nil
}

func unsubscribedFile(cfg *config.Config) string { return stateFile(cfg, "unsubscribed.json") }

// openURL opens a link (or mailto) with the system's handler.
func openURL(u string) error {
	return exec.Command("open", u).Run()
}

// unsubscribe acts on one sender and records it.
func unsubscribe(ctx context.Context, cfg *config.Config, s newsletter.Sender) (string, error) {
	how, err := newsletter.Unsubscribe(ctx, s.Info, openURL, nil)
	if err != nil {
		return "", err
	}
	done, err := newsletter.LoadUnsubscribed(unsubscribedFile(cfg))
	if err != nil {
		return how, err
	}
	done[s.Addr] = newsletter.Done{At: time.Now(), Method: how}
	return how, done.Save(unsubscribedFile(cfg))
}

// unsubscribeCmd: mailsync newsletters unsubscribe [-y] [--days N] ADDR...
func unsubscribeCmd(ctx context.Context, cfgPath string, args []string) error {
	fs := flag.NewFlagSet("unsubscribe", flag.ContinueOnError)
	yes := fs.Bool("y", false, "don't ask")
	days := fs.Int("days", 365, "look for the sender's newest mail in the last N days")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return fmt.Errorf("usage: mailsync newsletters unsubscribe [-y] ADDR...")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	ss, _, err := scanNewsletters(ctx, cfg, *days, "")
	if err != nil {
		return err
	}
	by := map[string]newsletter.Sender{}
	for _, s := range ss {
		by[s.Addr] = s
	}
	in := bufio.NewReader(os.Stdin)
	var failed int
	for _, a := range fs.Args() {
		s, ok := by[strings.ToLower(a)]
		if !ok {
			fmt.Printf("%s: no newsletter from this address in the last %d days\n", a, *days)
			failed++
			continue
		}
		fmt.Printf("%s <%s>: %d mails, last %s, %s\n", s.Name, s.Addr, s.Count, s.Last.Format("2006-01-02"), howLabel(s.Info))
		if s.Info.Method() == "" {
			fmt.Println("  no unsubscribe link found; open the newest mail:", s.Path)
			failed++
			continue
		}
		if !*yes {
			fmt.Print("  unsubscribe? [y/N] ")
			line, _ := in.ReadString('\n')
			if !strings.EqualFold(strings.TrimSpace(line), "y") {
				continue
			}
		}
		how, err := unsubscribe(ctx, cfg, s)
		if err != nil {
			fmt.Println("  failed:", err)
			failed++
			continue
		}
		fmt.Println("  done:", how)
	}
	if failed > 0 {
		return fmt.Errorf("%d sender(s) not unsubscribed", failed)
	}
	return nil
}
