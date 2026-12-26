// Command compare is the go-imap side of the watcher comparison: one read-only
// IDLE connection that logs events in the format of the Elixir watcher. It
// never syncs anything. Usage: compare <account> <folder> >> log
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/syncer"
)

const settle = 100 * time.Millisecond // as in the Elixir watcher

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: compare <account> <folder>")
		os.Exit(2)
	}
	cfg, err := config.Load(config.DefaultPath())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	acct, ok := cfg.Account(os.Args[1])
	if !ok {
		fmt.Fprintln(os.Stderr, "unknown account")
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	for ctx.Err() == nil {
		err := watch(ctx, cfg, *acct, os.Args[2])
		if ctx.Err() != nil {
			return
		}
		log(acct.Name, "lost", nil)
		fmt.Fprintln(os.Stderr, err)
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func watch(ctx context.Context, cfg *config.Config, acct config.Account, folder string) error {
	events := make(chan string, 256)
	c, err := syncer.Dial(ctx, cfg.General, acct, &imapclient.Options{
		UnilateralDataHandler: &imapclient.UnilateralDataHandler{
			Mailbox: func(d *imapclient.UnilateralDataMailbox) {
				if d.NumMessages != nil {
					events <- "exists"
				}
			},
			Expunge: func(uint32) { events <- "expunge" },
			Fetch: func(m *imapclient.FetchMessageData) {
				_, _ = m.Collect()
				events <- "flags"
			},
		}})
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err := c.Select(folder, &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		return err
	}
	if _, err := c.Idle(); err != nil {
		return err
	}
	log(acct.Name, "ready", nil)

	var seen []string
	var settled <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.Closed():
			return errors.New("connection closed")
		case e := <-events:
			if len(seen) == 0 {
				settled = time.After(settle)
			}
			seen = append(seen, e)
		case <-settled:
			log(acct.Name, "changed", seen)
			seen, settled = nil, nil
		}
	}
}

func log(account, event string, events []string) {
	line := map[string]any{"at": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), "account": account, "event": event}
	if events != nil {
		line["events"] = events
	}
	_ = json.NewEncoder(os.Stdout).Encode(line)
}
