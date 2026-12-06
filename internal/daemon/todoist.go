package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/todoist"
)

var todoistFirst = time.Minute

// watchTodoist completes the mail of tasks completed in Todoist: every
// todoist.poll, each linked task is looked up; a done one unstars its mail
// (synced first), archives it, and drops the link.
func (d *Daemon) watchTodoist(ctx context.Context, cfg *config.Config, workers map[string]*worker) {
	every := cfg.Todoist.Poll.Duration
	if every <= 0 {
		every = 5 * time.Minute
	}
	links := &todoist.Links{Path: todoist.LinksPath(cfg)}
	wait := func(acct string, folders []string) error {
		w := workers[acct]
		if w == nil {
			return fmt.Errorf("no account %s", acct)
		}
		done := make(chan error, 1)
		select {
		case w.reqs <- syncReq{folders: folders, done: done}:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	timer := time.NewTimer(todoistFirst)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		d.todoistPass(ctx, cfg, links, wait)
		timer.Reset(every)
	}
}

func (d *Daemon) todoistPass(ctx context.Context, cfg *config.Config, links *todoist.Links, wait todoist.SyncWait) {
	all := links.All()
	if len(all) == 0 {
		return
	}
	c, err := todoist.New(cfg.Todoist)
	if err != nil {
		d.log.Warn("todoist", "err", err)
		return
	}
	for _, l := range all {
		if ctx.Err() != nil {
			return
		}
		done, err := c.Done(ctx, l.TaskID)
		if err != nil {
			d.log.Warn("todoist: look up task", "err", err)
			return // offline, or the token: next time
		}
		if !done {
			continue
		}
		found, err := todoist.CompleteMail(ctx, cfg, l.Account, l.MessageID, wait)
		if err != nil {
			d.log.Warn("todoist: complete mail", "account", l.Account, "err", err)
			continue
		}
		links.Delete(l.Account, l.MessageID)
		d.log.Info("todoist: task done, mail completed", "account", l.Account, "found", found)
	}
}
