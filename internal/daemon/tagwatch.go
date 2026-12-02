package daemon

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/archive"
	"github.com/drselump14/mailsync/internal/config"
)

// tagWatchEvery is how often notmuch is asked for newly archived messages.
var tagWatchEvery = 3 * time.Second

// watchArchiveTag archives INBOX messages that got notmuch.archive_tag in the
// mail client (a native, instant action there), then syncs right away.
// workers is a snapshot taken at start (never touches d.mu: reload holds it
// while waiting for this goroutine to stop).
func (d *Daemon) watchArchiveTag(ctx context.Context, cfg *config.Config, workers map[string]*worker, run func(context.Context) error) {
	nm := cfg.Notmuch
	query := "tag:" + nm.ArchiveTag + " and path:/INBOX/"
	t := time.NewTicker(tagWatchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		cmd := exec.CommandContext(ctx, nm.Cmd, "search", "--output=files", "--exclude=false", query)
		if nm.Config != "" {
			cmd.Env = append(os.Environ(), "NOTMUCH_CONFIG="+nm.Config)
		}
		out, err := cmd.Output()
		if err != nil || len(bytes.TrimSpace(out)) == 0 {
			continue
		}
		archived := map[string]map[string]bool{} // account -> folders to sync
		for _, file := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			for i := range cfg.Accounts {
				a := &cfg.Accounts[i]
				inbox := archive.InboxDir(cfg, a) + string(filepath.Separator)
				if !strings.HasPrefix(file, inbox) {
					continue
				}
				if _, err := os.Stat(file); err != nil {
					break // already gone; notmuch catches up on the next `new`
				}
				res, err := archive.ArchiveFile(cfg, a, file)
				if err != nil {
					d.log.Warn("archive by tag failed", "account", a.Name, "err", err)
					break
				}
				d.log.Info("archived by tag", "account", a.Name, "action", res.Action)
				if archived[a.Name] == nil {
					archived[a.Name] = map[string]bool{}
				}
				for _, f := range res.Folders {
					archived[a.Name][f] = true
				}
				break
			}
		}
		if len(archived) == 0 {
			continue
		}
		// Index the change now (the client's view updates) and push it.
		if err := run(ctx); err != nil {
			d.log.Warn("notmuch after archive", "err", err)
		}
		for name, fs := range archived {
			w := workers[name]
			if w == nil {
				continue
			}
			var folders []string
			for f := range fs {
				folders = append(folders, f)
			}
			select {
			case w.reqs <- syncReq{folders: folders}:
			default:
			}
		}
	}
}
