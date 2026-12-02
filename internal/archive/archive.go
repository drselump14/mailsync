// Package archive implements `mailsync archive`: archive a message from a
// mail client (e.g. a neomutt macro piping the message) without the client
// having to know how the server archives.
//
//   - Gmail: archiving = dropping the INBOX label. All Mail already holds a
//     local copy, so only the INBOX file is removed; push_deletes then
//     removes the label on the server.
//   - Other servers: the file moves to the account's archive folder;
//     push_new uploads it there and push_deletes removes it from INBOX.
package archive

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"os"
	"path/filepath"
	"strings"

	"github.com/drselump14/mailsync/internal/config"
)

type Result struct {
	Account string
	Action  string // "removed from INBOX" | "moved to <folder>"
	File    string
	Folders []string // server folders to sync now
}

var ErrNotFound = errors.New("message not found in any account's INBOX")

// MessageIDs extracts the Message-ID of each piped message. neomutt pipes
// one message per run with pipe_split; a concatenated mbox-style stream
// ("From " separators) is handled too.
func MessageIDs(r io.Reader) []string {
	data, _ := io.ReadAll(io.LimitReader(r, 64<<20))
	var parts [][]byte
	if bytes.HasPrefix(data, []byte("From ")) {
		for _, p := range bytes.Split(data, []byte("\nFrom ")) {
			if i := bytes.IndexByte(p, '\n'); i >= 0 {
				parts = append(parts, p[i+1:]) // drop the "From " line
			}
		}
	} else {
		parts = [][]byte{data}
	}
	var ids []string
	for _, p := range parts {
		if id := headerID(bytes.NewReader(p)); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func headerID(r io.Reader) string {
	m, err := mail.ReadMessage(bufio.NewReader(io.LimitReader(r, 1<<20)))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(m.Header.Get("Message-Id"))
}

func fileID(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	return headerID(f)
}

// InboxDir is the local INBOX maildir of an account.
func InboxDir(cfg *config.Config, a *config.Account) string {
	lay := cfg.General.Layout(a)
	return lay.MaildirPath(lay.Resolve("INBOX", '/'))
}

// Archive archives every INBOX copy of msgID across accounts.
func Archive(cfg *config.Config, msgID string) ([]Result, error) {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return nil, errors.New("no Message-ID")
	}
	var out []Result
	for i := range cfg.Accounts {
		a := &cfg.Accounts[i]
		lay := cfg.General.Layout(a)
		inbox := lay.MaildirPath(lay.Resolve("INBOX", '/'))
		for _, sub := range []string{"new", "cur"} {
			ents, _ := os.ReadDir(filepath.Join(inbox, sub))
			for _, e := range ents {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				path := filepath.Join(inbox, sub, e.Name())
				if fileID(path) != msgID {
					continue
				}
				r, err := ArchiveFile(cfg, a, path)
				if err != nil {
					return out, fmt.Errorf("%s: %w", a.Name, err)
				}
				out = append(out, r)
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, msgID)
	}
	return out, nil
}

// ArchiveFile archives one INBOX file of account a.
func ArchiveFile(cfg *config.Config, a *config.Account, path string) (Result, error) {
	if !a.PushDeletes {
		return Result{}, errors.New("archive needs push_deletes = true (otherwise the INBOX copy is downloaded again)")
	}
	lay := cfg.General.Layout(a)
	arch := lay.Resolve(a.ArchiveFolder, '/')
	archDir := lay.MaildirPath(arch)
	res := Result{Account: a.Name, File: path, Folders: []string{"INBOX"}}

	_, statErr := os.Stat(filepath.Join(archDir, "cur"))
	if a.Gmail() && statErr == nil {
		// All Mail already has this message locally.
		if err := os.Remove(path); err != nil {
			return res, err
		}
		res.Action = "removed from INBOX (Gmail: stays in All Mail)"
		// Sync All Mail too, so a message archived right after it arrived
		// (All Mail copy not downloaded yet) shows up there at once.
		res.Folders = append(res.Folders, a.ArchiveFolder)
		return res, nil
	}
	if !a.PushNew {
		return res, fmt.Errorf("archive to %q needs push_new = true", a.ArchiveFolder)
	}
	for _, sub := range []string{"cur", "new", "tmp"} {
		if err := os.MkdirAll(filepath.Join(archDir, sub), 0o700); err != nil {
			return res, err
		}
	}
	dst := filepath.Join(archDir, filepath.Base(filepath.Dir(path)), filepath.Base(path))
	if err := os.Rename(path, dst); err != nil {
		return res, err
	}
	res.Action = "moved to " + a.ArchiveFolder
	res.Folders = append(res.Folders, a.ArchiveFolder)
	return res, nil
}
