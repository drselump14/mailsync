package todoist

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/drselump14/mailsync/internal/archive"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/inbox"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/maildir"
)

// SyncWait syncs folders of an account (nil: all) and waits for it.
type SyncWait func(account string, folders []string) error

// CompleteMail completes a todo mail: unstarred (synced first, so the
// server drops the star), then archived when it is in the Inbox. A copy
// outside the Inbox (archived since) is unstarred where the index finds
// it. It returns whether a mail was found.
func CompleteMail(ctx context.Context, cfg *config.Config, account, msgid string, sync SyncWait) (bool, error) {
	id := strings.Trim(msgid, "<>")
	var acct *config.Account
	for i := range cfg.Accounts {
		if cfg.Accounts[i].Name == account {
			acct = &cfg.Accounts[i]
		}
	}
	if acct == nil {
		return false, errors.New("no account " + account)
	}
	for _, m := range inbox.Messages(cfg) {
		if m.Account != account || strings.Trim(m.ID, "<>") != id {
			continue
		}
		np, err := unflag(m.Path)
		if err != nil {
			return true, err
		}
		if err := sync(account, []string{"INBOX"}); err != nil {
			return true, err
		}
		res, err := archive.ArchiveFile(cfg, acct, np)
		if err != nil {
			return true, err
		}
		return true, sync(account, res.Folders)
	}
	// Not in the Inbox: unstar the copies the index knows of.
	x, err := index.Open(cfg.Index.Path)
	if err != nil {
		return false, err
	}
	copies, err := x.Copies(ctx, id)
	x.Close()
	if err != nil {
		return false, err
	}
	found := false
	for _, c := range copies {
		if c.Account != account || !strings.ContainsRune(c.Flags, 'F') {
			continue
		}
		p := locate(c.Path)
		if p == "" {
			continue
		}
		if _, err := unflag(p); err != nil {
			return true, err
		}
		found = true
	}
	if !found {
		return false, nil
	}
	return true, sync(account, nil)
}

// unflag drops the F flag of a file and returns its new path.
func unflag(p string) (string, error) {
	flags := maildir.FlagsOf(filepath.Base(p))
	if !strings.ContainsRune(flags, 'F') {
		return p, nil
	}
	return maildir.RenameFlags(p, maildir.NormFlags(strings.ReplaceAll(flags, "F", "")))
}

// locate finds a file the index knows by an older name (its flags have
// changed since): same unique part, in cur/ or new/.
func locate(p string) string {
	if _, err := os.Stat(p); err == nil {
		return p
	}
	base, _, _ := strings.Cut(filepath.Base(p), ":2,")
	md := filepath.Dir(filepath.Dir(p))
	for _, sub := range []string{"cur", "new"} {
		if m, _ := filepath.Glob(filepath.Join(md, sub, globEscape(base)+"*")); len(m) > 0 {
			return m[0]
		}
	}
	return ""
}

func globEscape(s string) string {
	r := strings.NewReplacer(`*`, `\*`, `?`, `\?`, `[`, `\[`, `\`, `\\`)
	return r.Replace(s)
}
