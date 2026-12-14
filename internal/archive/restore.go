package archive

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/maildir"
)

// Restore puts a message archived since back in account a's INBOX, the
// reverse of ArchiveFile. known are files that may be the archived copy
// (from the index). Sync the result's folders before too: an archiving
// still being pushed would take the message out again.
//
// The INBOX file gets a name without a UID, so push_new uploads it. On
// Gmail that only adds the INBOX label; elsewhere the message moves.
func Restore(cfg *config.Config, a *config.Account, msgID string, since time.Time, known []string) (Result, error) {
	if !a.PushNew || !a.PushDeletes {
		return Result{}, errors.New("putting mail back needs push_new and push_deletes = true")
	}
	msgID = "<" + strings.Trim(strings.TrimSpace(msgID), "<>") + ">"
	lay := cfg.General.Layout(a)
	dir := lay.MaildirPath(lay.Resolve(a.ArchiveFolder, '/'))
	src := findArchived(dir, msgID, since, known, !a.Gmail())
	if src == "" {
		return Result{}, fmt.Errorf("%w: not in %s", ErrNotFound, a.ArchiveFolder)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return Result{}, err
	}
	st, err := os.Stat(src)
	if err != nil {
		return Result{}, err
	}
	inbox := InboxDir(cfg, a)
	flags := maildir.FlagsOf(filepath.Base(src))
	now := time.Now()
	name := fmt.Sprintf("%d_%d.%d.restored:2,%s", now.Unix(), now.Nanosecond(), os.Getpid(), flags)
	sub := "new"
	if strings.ContainsRune(flags, 'S') {
		sub = "cur"
	}
	for _, d := range []string{"cur", "new", "tmp"} {
		if err := os.MkdirAll(filepath.Join(inbox, d), 0o700); err != nil {
			return Result{}, err
		}
	}
	tmp, dst := filepath.Join(inbox, "tmp", name), filepath.Join(inbox, sub, name)
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		os.Remove(tmp)
		return Result{}, err
	}
	_ = os.Chtimes(tmp, st.ModTime(), st.ModTime())
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return Result{}, err
	}
	res := Result{Account: a.Name, Action: "back in INBOX", File: dst, Folders: []string{"INBOX"}}
	if !a.Gmail() { // a move; on Gmail All Mail keeps it
		if err := os.Remove(src); err != nil {
			return res, err
		}
		res.Folders = append(res.Folders, a.ArchiveFolder)
	}
	return res, nil
}

// findArchived finds the copy in the archive folder: where the index says,
// else among files named since (a sync renames what it uploads), else, when
// all is set, anywhere in it.
func findArchived(dir, msgID string, since time.Time, known []string, all bool) string {
	for _, p := range known {
		if filepath.Dir(filepath.Dir(p)) == dir && fileID(p) == msgID {
			return p
		}
	}
	var rest []string
	for _, sub := range []string{"cur", "new"} {
		ents, _ := os.ReadDir(filepath.Join(dir, sub))
		for _, e := range ents {
			if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			p := filepath.Join(dir, sub, e.Name())
			at, _, _ := strings.Cut(e.Name(), "_")
			if n, err := strconv.ParseInt(at, 10, 64); err != nil || n < since.Unix()-5 {
				rest = append(rest, p)
				continue
			}
			if fileID(p) == msgID {
				return p
			}
		}
	}
	if all {
		for _, p := range rest {
			if fileID(p) == msgID {
				return p
			}
		}
	}
	return ""
}
