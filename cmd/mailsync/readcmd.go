package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/ctl"
	"github.com/drselump14/mailsync/internal/index"
)

const readHelp = `usage: mailsync read [-n] [-y] query...

Mark every unread message the query matches as read (all of them, in
every folder, not a page), then ask the daemon to push the flags to the
server. Same query syntax as mailsync search, e.g.

  mailsync read account:cakmet folder:archive
  mailsync read before:2026-01-01           # everything older than 2026
  mailsync read from:uber.com
  mailsync read folder:Blocked -n           # only show what would change

It lists how many per folder and asks first (-y: don't ask).
`

func readCmd(ctx context.Context, cfgPath string, args []string) error {
	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	dry := fs.Bool("n", false, "dry run: only show what would be marked read")
	yes := fs.Bool("y", false, "don't ask")
	fs.Usage = func() { fmt.Fprint(os.Stderr, readHelp+"\nflags:\n"); fs.PrintDefaults() }
	if err := fs.Parse(reorderFlags(args)); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	q := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if q == "" {
		fs.Usage()
		return fmt.Errorf("no query (to mark everything read, say so: after:1970-01-01)")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	x, err := index.Open(cfg.Index.Path)
	if err != nil {
		return err
	}
	defer x.Close()
	b, err := findUnread(ctx, x, q)
	if err != nil {
		return err
	}
	if len(b.paths) == 0 {
		fmt.Println("nothing unread matches")
		return nil
	}
	keys := make([]string, 0, len(b.where))
	for k := range b.where {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return b.where[keys[i]] > b.where[keys[j]] })
	fmt.Printf("%d unread messages match:\n", len(b.paths))
	for _, k := range keys {
		fmt.Printf("  %7d  %s\n", b.where[k], k)
	}
	if *dry {
		return nil
	}
	if !*yes {
		fmt.Print("Mark them all read (here and on the server)? [y/N] ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			fmt.Println("cancelled")
			return nil
		}
	}
	n, skipped := setSeen(b.paths)
	fmt.Printf("%d marked read", n)
	if skipped > 0 {
		fmt.Printf(", %d skipped (moved since indexed)", skipped)
	}
	fmt.Println()
	for a := range b.accts {
		if _, err := ctl.Call(cfg.General.Socket, ctl.Request{Cmd: "sync", Target: a}, 3*time.Second); err != nil {
			fmt.Fprintln(os.Stderr, "daemon not reachable; the flags are pushed on the next sync")
			break
		}
	}
	return nil
}

// reorderFlags moves flags after the query to the front (flag stops at the
// first non-flag), so "mailsync read folder:x -n" works.
func reorderFlags(args []string) []string {
	var fl, rest []string
	for _, a := range args {
		if a == "-n" || a == "-y" || a == "-h" || a == "--help" {
			fl = append(fl, a)
		} else {
			rest = append(rest, a)
		}
	}
	return append(fl, rest...)
}
