// Package layout reproduces offlineimap's on-disk layout so mailsync and
// offlineimap can take turns on the same maildir and metadata directory:
//
//	<metadata>/<account>.lock                                  lockf() account lock
//	<metadata>/Account-<account>/LocalStatus-sqlite/<local>    per-folder status DB
//	<metadata>/Repository-<remote>/FolderValidity/<remote>     remote UIDVALIDITY
//	<metadata>/Repository-<local>/FolderValidity/<local>       always "42"
//	<root>/<local>/{cur,new,tmp}/<ts>_<seq>.<pid>.<host>,U=<uid>,FMD5=<md5>:2,<flags>
//
// Folder names are raw modified UTF-7; the remote delimiter becomes Sep; the
// nametrans map renames remote folders (e.g. "[Gmail]/Sent Mail" -> "sent").
package layout

import (
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/drselump14/mailsync/internal/utf7"
)

type Layout struct {
	MetaDir    string
	Account    string
	LocalRepo  string
	RemoteRepo string
	Root       string
	Sep        string
	NameTrans  map[string]string // remote (UTF-8 or raw) -> local

	reverse map[string]string
}

// Folder is one server folder resolved to its local identity.
type Folder struct {
	Remote    string // server name as go-imap reports it (UTF-8)
	RemoteRaw string // modified UTF-7, as offlineimap sees it
	Local     string // local folder name
	MD5       string // FMD5 tag used in file names
}

func (l *Layout) init() {
	if l.reverse != nil {
		return
	}
	l.reverse = map[string]string{}
	for r, loc := range l.NameTrans {
		l.reverse[loc] = utf7.Encode(r)
	}
}

func (l *Layout) Resolve(remote string, delim rune) Folder {
	l.init()
	raw := utf7.Encode(remote)
	local, ok := l.NameTrans[remote]
	if !ok {
		local, ok = l.NameTrans[raw]
	}
	if ok {
		local = utf7.Encode(local)
	} else {
		local = raw
		if delim != 0 && string(delim) != l.Sep {
			local = strings.ReplaceAll(local, string(delim), l.Sep)
		}
	}
	// offlineimap: md5 of the local folder's visible name, i.e. the local
	// nametrans (inverse map) applied to the local name.
	vis := local
	if r, ok := l.reverse[local]; ok {
		vis = r
	}
	sum := md5.Sum([]byte(vis))
	return Folder{Remote: remote, RemoteRaw: raw, Local: local, MD5: hex.EncodeToString(sum[:])}
}

func basename(name string) string {
	if name == "" {
		return "."
	}
	return strings.ReplaceAll(name, "/", ".")
}

func (l *Layout) MaildirPath(f Folder) string {
	return filepath.Join(l.Root, filepath.FromSlash(f.Local))
}

func (l *Layout) StatusPath(f Folder) string {
	return filepath.Join(l.MetaDir, "Account-"+l.Account, "LocalStatus-sqlite", basename(f.Local))
}

func (l *Layout) RemoteValidityPath(f Folder) string {
	return filepath.Join(l.MetaDir, "Repository-"+l.RemoteRepo, "FolderValidity", basename(f.RemoteRaw))
}

func (l *Layout) LocalValidityPath(f Folder) string {
	return filepath.Join(l.MetaDir, "Repository-"+l.LocalRepo, "FolderValidity", basename(f.Local))
}

// ModSeqPath is mailsync's own CONDSTORE cache. offlineimap has no column
// for it and ignores this directory.
func (l *Layout) ModSeqPath(f Folder) string {
	return filepath.Join(l.MetaDir, "mailsync-condstore", "Account-"+l.Account, basename(f.Local)+".json")
}

// FolderCachePath: server folder names from the last LIST (shell completion).
func (l *Layout) FolderCachePath() string {
	return filepath.Join(l.MetaDir, "mailsync-folders", l.Account+".json")
}

// ReadValidity returns 0 if no value has been saved.
func ReadValidity(p string) (uint32, error) {
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var v uint32
	if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &v); err != nil {
		return 0, fmt.Errorf("parse %s: %w", p, err)
	}
	return v, nil
}

func WriteValidity(p string, v uint32) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(fmt.Sprintf("%d\n", v)), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

var ErrLocked = errors.New("account is locked by another process (offlineimap running?)")

// Lock takes the same lockf()/fcntl lock offlineimap uses. offlineimap
// deletes the file on unlock, so we do too.
func (l *Layout) Lock() (func(), error) {
	if err := os.MkdirAll(l.MetaDir, 0o700); err != nil {
		return nil, err
	}
	p := filepath.Join(l.MetaDir, l.Account+".lock")
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	// offlineimap uses portalocker (flock) when installed, else lockf
	// (fcntl). On Linux the two are independent, so take both; on macOS/BSD
	// they share one lock, so flock alone covers both (and a second fcntl
	// lock on the same file would conflict with our own flock).
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, err
	}
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0, Start: 0, Len: 0}
	if runtime.GOOS != "linux" {
		// covered by flock
	} else if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk); err != nil {
		f.Close()
		if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EACCES) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return func() {
		os.Remove(p)
		f.Close() // releases the lock
	}, nil
}
