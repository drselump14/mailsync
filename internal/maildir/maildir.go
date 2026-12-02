// Package maildir writes Maildir folders using offlineimap's file naming:
//
//	<unixtime>_<seq>.<pid>.<hostname>,U=<uid>,FMD5=<foldermd5>:2,<flags>
//
// Messages with the S flag live in cur/, others in new/ (as offlineimap does).
// A file whose FMD5 doesn't match the folder is "foreign": offlineimap treats
// it as a new local message (e.g. moved in from another folder by the MUA).
package maildir

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Dir struct {
	Path string
	MD5  string // folder FMD5
}

var (
	hostname = func() string {
		h, _ := os.Hostname()
		if h == "" {
			h = "localhost"
		}
		return h
	}()
	uidRe = regexp.MustCompile(`,U=(\d+)`)

	seqMu    sync.Mutex
	seqTime  int64
	seqCount int
)

// timeseq mirrors offlineimap's _gettimeseq: a per-second counter.
func timeseq() (int64, int) {
	seqMu.Lock()
	defer seqMu.Unlock()
	now := time.Now().Unix()
	if now == seqTime {
		seqCount++
	} else {
		seqTime, seqCount = now, 0
	}
	return seqTime, seqCount
}

func (d Dir) Ensure() error {
	for _, sub := range []string{"cur", "new", "tmp"} {
		if err := os.MkdirAll(filepath.Join(d.Path, sub), 0o700); err != nil {
			return err
		}
	}
	return nil
}

type Index struct {
	UIDs    map[uint32]string // uid -> "cur/name" or "new/name"
	Foreign []string          // local-only messages (no UID for this folder)
}

func (d Dir) Scan() (*Index, error) {
	idx := &Index{UIDs: map[uint32]string{}}
	tag := ",FMD5=" + d.MD5
	for _, sub := range []string{"new", "cur"} {
		ents, err := os.ReadDir(filepath.Join(d.Path, sub))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		for _, e := range ents {
			name := e.Name()
			if e.IsDir() || strings.HasPrefix(name, ".") {
				continue
			}
			rel := sub + "/" + name
			if !strings.Contains(name, tag) {
				idx.Foreign = append(idx.Foreign, rel)
				continue
			}
			m := uidRe.FindStringSubmatch(name)
			if m == nil {
				idx.Foreign = append(idx.Foreign, rel)
				continue
			}
			u, err := strconv.ParseUint(m[1], 10, 32)
			if err != nil || u == 0 {
				idx.Foreign = append(idx.Foreign, rel)
				continue
			}
			idx.UIDs[uint32(u)] = rel
		}
	}
	return idx, nil
}

// FlagsOf returns the maildir flags in a file name ("" if none).
func FlagsOf(rel string) string {
	if _, f, ok := strings.Cut(rel, ":2,"); ok {
		return NormFlags(f)
	}
	return ""
}

func subdir(flags string) string {
	if strings.ContainsRune(flags, 'S') {
		return "cur"
	}
	return "new"
}

func (d Dir) newName(uid uint32, flags string) string {
	tv, seq := timeseq()
	name := fmt.Sprintf("%d_%d.%d.%s,U=%d,FMD5=%s:2,%s", tv, seq, os.Getpid(), hostname, uid, d.MD5, flags)
	return strings.ReplaceAll(name, "/", "-")
}

// Adopt gives a local-only message (rel, from idx.Foreign) its server UID,
// renaming it in place like offlineimap's change_message_uid.
func (d Dir) Adopt(idx *Index, rel string, uid uint32, flags string) error {
	sub, _, _ := strings.Cut(rel, "/")
	newRel := sub + "/" + d.newName(uid, flags)
	if err := os.Rename(filepath.Join(d.Path, rel), filepath.Join(d.Path, newRel)); err != nil {
		return err
	}
	idx.UIDs[uid] = newRel
	idx.Foreign = slices.DeleteFunc(idx.Foreign, func(r string) bool { return r == rel })
	return nil
}

// Deliver writes data atomically via tmp/ and records it in idx.
func (d Dir) Deliver(idx *Index, uid uint32, data []byte, flags string, mtime time.Time) error {
	name := d.newName(uid, flags)
	tmp := filepath.Join(d.Path, "tmp", name)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(tmp)
		return werr
	}
	if !mtime.IsZero() {
		_ = os.Chtimes(tmp, mtime, mtime)
	}
	rel := subdir(flags) + "/" + name
	if err := os.Rename(tmp, filepath.Join(d.Path, rel)); err != nil {
		os.Remove(tmp)
		return err
	}
	idx.UIDs[uid] = rel
	return nil
}

// SetFlags renames the file for uid to carry flags (moving new<->cur on S).
func (d Dir) SetFlags(idx *Index, uid uint32, flags string) error {
	cur, ok := idx.UIDs[uid]
	if !ok {
		return nil
	}
	name := cur[strings.IndexByte(cur, '/')+1:]
	prefix, old, _ := strings.Cut(name, ":2,")
	// Keep letters with no IMAP equivalent (e.g. P=passed) set by the MUA.
	suffix := []byte(flags)
	for i := 0; i < len(old); i++ {
		if strings.IndexByte(imapFlags, old[i]) < 0 {
			suffix = append(suffix, old[i])
		}
	}
	slices.Sort(suffix)
	rel := subdir(flags) + "/" + prefix + ":2," + string(slices.Compact(suffix))
	if rel == cur {
		return nil
	}
	if err := os.Rename(filepath.Join(d.Path, cur), filepath.Join(d.Path, rel)); err != nil {
		return err
	}
	idx.UIDs[uid] = rel
	return nil
}

func (d Dir) Remove(idx *Index, uid uint32) error {
	rel, ok := idx.UIDs[uid]
	if !ok {
		return nil
	}
	if err := os.Remove(filepath.Join(d.Path, rel)); err != nil && !os.IsNotExist(err) {
		return err
	}
	delete(idx.UIDs, uid)
	return nil
}

// imapFlags are the maildir letters that map to IMAP system flags.
const imapFlags = "DFRST"

// RenameFlags renames the message file at path to carry flags (keeping
// letters with no IMAP meaning), moving between new/ and cur/ like
// offlineimap: S -> cur; no flags stays where it is. Returns the new path.
func RenameFlags(path, flags string) (string, error) {
	dir := filepath.Dir(path)
	sub, md := filepath.Base(dir), filepath.Dir(dir)
	name := filepath.Base(path)
	prefix, old, _ := strings.Cut(name, ":2,")
	suffix := []byte(flags)
	for i := 0; i < len(old); i++ {
		if strings.IndexByte(imapFlags, old[i]) < 0 {
			suffix = append(suffix, old[i])
		}
	}
	slices.Sort(suffix)
	newSub := "cur" // unseen mail already in new/ stays there
	if sub == "new" && !strings.ContainsRune(flags, 'S') {
		newSub = "new"
	}
	np := filepath.Join(md, newSub, prefix+":2,"+string(slices.Compact(suffix)))
	if np == path {
		return path, nil
	}
	return np, os.Rename(path, np)
}

// NormFlags sorts and dedups maildir flag letters, keeping only DFRST.
func NormFlags(f string) string {
	b := []byte{}
	for i := 0; i < len(f); i++ {
		if strings.IndexByte(imapFlags, f[i]) >= 0 {
			b = append(b, f[i])
		}
	}
	slices.Sort(b)
	return string(slices.Compact(b))
}
