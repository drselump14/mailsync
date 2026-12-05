// Package views maintains cross-account "views" as plain maildirs of hard
// links (e.g. ~/.mail/@Inbox), so a mail client needs no notmuch:
//
//	@Inbox    every account's INBOX
//	@Unread   unread INBOX messages
//	@Flagged  flagged mail (Gmail: the Starred folder)
//	@Sent     every account's sent folder
//	@All      every account's recent mail (opt-in: views.all_mail;
//	          views.all_mail_max_age, default a year)
//
// With views.triage it also writes triage.muttrc: neomutt scores that
// sort important INBOX mail above bulk mail (see newsletter.Classify).
//
// A view entry is a hard link to the account's message file (same inode),
// so the two are matched by inode even after either is renamed. Flag
// changes in either place are merged both ways; deleting an entry in the
// client archives (Inbox/Unread) or unflags (Flagged) the message. Sent
// and All entries come back (deletes there are not pushed).
package views

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/mail"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/msginfo"
	"github.com/drselump14/mailsync/internal/newsletter"
)

type Kind string

const (
	Inbox   Kind = "Inbox"
	Unread  Kind = "Unread"
	Flagged Kind = "Flagged"
	Sent    Kind = "Sent"
	AllMail Kind = "All"
)

// All lists the views that are always on.
var All = []Kind{Inbox, Unread, Flagged, Sent}

// Kinds lists the views the config enables.
func Kinds(cfg *config.Config) []Kind {
	ks := append([]Kind{}, All...)
	if cfg.Views.AllMail {
		ks = append(ks, AllMail)
	}
	return ks
}

// Dir returns the view's maildir.
func Dir(root string, k Kind) string { return filepath.Join(root, "@"+string(k)) }

type entry struct {
	Src   string `json:"src"`
	Acct  string `json:"acct"`
	Flags string `json:"f"` // last agreed flags (view == source)
}

type source struct {
	acct  *config.Account
	path  string
	ino   uint64
	flags string
}

type vfile struct {
	path  string
	ino   uint64
	flags string
	mtime time.Time
}

// Engine reconciles the views.
type Engine struct {
	Cfg       *config.Config
	Root      string
	StatePath string
	Log       *slog.Logger
	// Archive archives an INBOX message (see archive.ArchiveFile).
	Archive func(a *config.Account, path string) error
	// Changed is called for each account whose messages were modified, with
	// the server folders to sync.
	Changed func(account string, folders []string)

	// SendersPath: the per-sender category overrides (views.triage).
	SendersPath string

	state      map[Kind]map[uint64]*entry
	cats       map[uint64]triaged // triage category by inode
	senders    newsletter.Senders
	sendersMod time.Time
	dirty      bool                 // state differs from disk
	dates      map[uint64]time.Time // Date header by inode (@All age cutoff)
}

type Stats struct{ Linked, Unlinked, FlagsToSource, FlagsToView, Archived, Unflagged int }

func (s Stats) Any() bool {
	return s.Linked+s.Unlinked+s.FlagsToSource+s.FlagsToView+s.Archived+s.Unflagged > 0
}

func (s Stats) String() string {
	return fmt.Sprintf("+%d linked, -%d unlinked, %d flags→source, %d flags→view, %d archived, %d unflagged",
		s.Linked, s.Unlinked, s.FlagsToSource, s.FlagsToView, s.Archived, s.Unflagged)
}

func inode(path string) (uint64, bool) {
	ino, _, ok := stat(path)
	return ino, ok
}

func stat(path string) (uint64, time.Time, bool) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, time.Time{}, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, time.Time{}, false
	}
	return uint64(st.Ino), fi.ModTime(), true
}

func scanMaildir(dir string) []vfile {
	var out []vfile
	for _, sub := range []string{"new", "cur"} {
		ents, err := os.ReadDir(filepath.Join(dir, sub))
		if err != nil {
			continue
		}
		for _, e := range ents {
			if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			p := filepath.Join(dir, sub, e.Name())
			if ino, mt, ok := stat(p); ok {
				out = append(out, vfile{path: p, ino: ino, flags: rawFlags(e.Name()), mtime: mt})
			}
		}
	}
	return out
}

// rawFlags keeps T (trashed) so a client's "delete" can be seen.
func rawFlags(name string) string {
	_, f, _ := strings.Cut(name, ":2,")
	return maildir.NormFlags(f)
}

func localDir(cfg *config.Config, a *config.Account, remote string) string {
	lay := cfg.General.Layout(a)
	return lay.MaildirPath(lay.Resolve(remote, '/'))
}

// sentFolder: the account's sent folder (local dir), "" if none.
func sentFolder(cfg *config.Config, a *config.Account) string {
	cands := []string{"Sent Messages", "Sent"}
	if a.Gmail() {
		cands = []string{"[Gmail]/Sent Mail"}
	}
	for _, r := range cands {
		if d := localDir(cfg, a, r); exists(filepath.Join(d, "cur")) {
			return d
		}
	}
	return ""
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// members lists the source messages that belong to a view.
func (e *Engine) members(k Kind) map[uint64]source {
	out := map[uint64]source{}
	var cutoff time.Time // @All: skip mail sent before this
	if k == AllMail {
		if d := e.Cfg.Views.AllMailMaxAge; d != nil && d.Duration > 0 {
			cutoff = time.Now().Add(-d.Duration)
		}
	}
	add := func(a *config.Account, dir string, keep func(flags string) bool) {
		for _, f := range scanMaildir(dir) {
			if strings.ContainsRune(f.flags, 'T') || !keep(f.flags) {
				continue
			}
			if !cutoff.IsZero() && e.sentDate(f).Before(cutoff) {
				continue
			}
			if _, dup := out[f.ino]; !dup {
				out[f.ino] = source{acct: a, path: f.path, ino: f.ino, flags: f.flags}
			}
		}
	}
	all := func(string) bool { return true }
	for i := range e.Cfg.Accounts {
		a := &e.Cfg.Accounts[i]
		inbox := localDir(e.Cfg, a, "INBOX")
		switch k {
		case Inbox:
			add(a, inbox, all)
		case Unread:
			add(a, inbox, func(f string) bool { return !strings.ContainsRune(f, 'S') })
		case Flagged:
			flagged := func(f string) bool { return strings.ContainsRune(f, 'F') }
			if a.Gmail() {
				add(a, localDir(e.Cfg, a, "[Gmail]/Starred"), flagged)
			} else {
				add(a, inbox, flagged)
				add(a, localDir(e.Cfg, a, a.ArchiveFolder), flagged)
			}
		case Sent:
			if d := sentFolder(e.Cfg, a); d != "" {
				add(a, d, all)
			}
		case AllMail:
			// Gmail's All Mail already holds inbox and sent mail.
			add(a, localDir(e.Cfg, a, a.ArchiveFolder), all)
			if !a.Gmail() {
				add(a, inbox, all)
				if d := sentFolder(e.Cfg, a); d != "" {
					add(a, d, all)
				}
			}
		}
	}
	return out
}

// sentDate is a message's Date header (its mtime if unreadable). The mtime
// (arrival or download time) bounds it, so old files are never read.
func (e *Engine) sentDate(f vfile) time.Time {
	if d, ok := e.dates[f.ino]; ok {
		return d
	}
	if e.Cfg.Views.AllMailMaxAge != nil && f.mtime.Before(time.Now().Add(-e.Cfg.Views.AllMailMaxAge.Duration)) {
		return f.mtime // too old already: skip reading
	}
	d := f.mtime
	if fh, err := os.Open(f.path); err == nil {
		if m, err := mail.ReadMessage(bufio.NewReader(io.LimitReader(fh, 64<<10))); err == nil {
			if t, err := m.Header.Date(); err == nil && t.Before(d) {
				d = t
			}
		}
		fh.Close()
	}
	if e.dates == nil {
		e.dates = map[uint64]time.Time{}
	}
	e.dates[f.ino] = d
	return d
}

func (e *Engine) load() {
	if e.state != nil {
		return
	}
	e.state = map[Kind]map[uint64]*entry{}
	if b, err := os.ReadFile(e.StatePath); err == nil {
		var disk map[Kind]map[string]*entry
		if json.Unmarshal(b, &disk) == nil {
			for k, m := range disk {
				e.state[k] = map[uint64]*entry{}
				for s, v := range m {
					var ino uint64
					fmt.Sscan(s, &ino)
					e.state[k][ino] = v
				}
			}
		}
	}
}

func (e *Engine) save() error {
	disk := map[Kind]map[string]*entry{}
	for k, m := range e.state {
		disk[k] = map[string]*entry{}
		for ino, v := range m {
			disk[k][fmt.Sprint(ino)] = v
		}
	}
	b, _ := json.Marshal(disk)
	if err := os.MkdirAll(filepath.Dir(e.StatePath), 0o700); err != nil {
		return err
	}
	tmp := e.StatePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, e.StatePath)
}

// Reconcile brings every view in line with the accounts' maildirs and
// applies changes made in the views to the source messages.
func (e *Engine) Reconcile() (Stats, error) {
	e.load()
	var st Stats
	changed := map[string]map[string]bool{} // account -> folders to sync
	mark := func(a *config.Account, folder string) {
		if changed[a.Name] == nil {
			changed[a.Name] = map[string]bool{}
		}
		changed[a.Name][folder] = true
	}
	var errs []string
	// Triage first: a pass over @All takes a while, new mail shouldn't wait.
	if e.Cfg.Views.Triage && e.SendersPath != "" {
		if err := e.WriteTriage(); err != nil {
			errs = append(errs, "triage: "+err.Error())
		}
	}
	// A change made in one view (e.g. read in @Unread) alters the source,
	// which other views processed earlier in the pass must reflect: repeat
	// while sources change.
	for pass := 0; pass < 3; pass++ {
		var ps Stats
		for _, k := range Kinds(e.Cfg) {
			if err := e.reconcile(k, &ps, mark); err != nil {
				errs = append(errs, string(k)+": "+err.Error())
			}
		}
		st.Linked += ps.Linked
		st.Unlinked += ps.Unlinked
		st.FlagsToSource += ps.FlagsToSource
		st.FlagsToView += ps.FlagsToView
		st.Archived += ps.Archived
		st.Unflagged += ps.Unflagged
		if ps.FlagsToSource+ps.Archived+ps.Unflagged == 0 || len(errs) > 0 {
			break
		}
	}
	if e.dirty {
		if err := e.save(); err != nil {
			errs = append(errs, "save state: "+err.Error())
		} else {
			e.dirty = false
		}
	}
	if e.Changed != nil {
		for acct, fs := range changed {
			var folders []string
			for f := range fs {
				folders = append(folders, f)
			}
			sort.Strings(folders)
			e.Changed(acct, folders)
		}
	}
	if len(errs) > 0 {
		return st, errors.New(strings.Join(errs, "; "))
	}
	return st, nil
}

// remoteOf maps a source file back to its server folder name.
func (e *Engine) remoteOf(a *config.Account, path string) string {
	local := filepath.Base(filepath.Dir(filepath.Dir(path)))
	for remote, l := range a.NameTrans {
		if l == local {
			return remote
		}
	}
	if a.Sep != "" && a.Sep != "/" {
		return strings.ReplaceAll(local, a.Sep, "/")
	}
	return local
}

func (e *Engine) reconcile(k Kind, st *Stats, mark func(*config.Account, string)) error {
	dir := Dir(e.Root, k)
	for _, sub := range []string{"cur", "new", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return err
		}
	}
	want := e.members(k)
	if e.state[k] == nil {
		e.state[k] = map[uint64]*entry{}
	}
	known := e.state[k]
	have := map[uint64]vfile{}
	for _, f := range scanMaildir(dir) {
		have[f.ino] = f
	}
	acctByName := map[string]*config.Account{}
	for i := range e.Cfg.Accounts {
		acctByName[e.Cfg.Accounts[i].Name] = &e.Cfg.Accounts[i]
	}
	skip := map[uint64]bool{} // don't re-link these this pass

	// Entries deleted or trashed in the client.
	deleted := func(ino uint64, en *entry) {
		a := acctByName[en.Acct]
		src, ok := want[ino]
		if a == nil || !ok {
			return // source already gone/left the view
		}
		switch k {
		case Inbox, Unread:
			if e.Archive == nil {
				return
			}
			if err := e.Archive(a, src.path); err != nil {
				e.Log.Warn("view delete: archive failed", "view", k, "account", a.Name, "err", err)
				return
			}
			st.Archived++
			mark(a, "INBOX")
			mark(a, a.ArchiveFolder)
			skip[ino] = true
		case Flagged:
			np, err := maildir.RenameFlags(src.path, strings.ReplaceAll(src.flags, "F", ""))
			if err != nil {
				e.Log.Warn("view delete: unflag failed", "account", a.Name, "err", err)
				return
			}
			st.Unflagged++
			mark(a, e.remoteOf(a, np))
			skip[ino] = true
		}
	}
	for ino, en := range known {
		v, ok := have[ino]
		if !ok || strings.ContainsRune(v.flags, 'T') {
			deleted(ino, en)
			if ok {
				os.Remove(v.path)
				delete(have, ino)
				st.Unlinked++
			}
			delete(known, ino)
			e.dirty = true
		}
	}

	for ino, v := range have {
		en := known[ino]
		src, member := want[ino]
		if en == nil {
			if !member {
				os.Remove(v.path) // stray/stale link
				st.Unlinked++
				continue
			}
			en = &entry{Src: src.path, Acct: src.acct.Name, Flags: src.flags}
			known[ino] = en
			e.dirty = true
		}
		// Merge flags both ways (base = last agreed).
		srcFlags := ""
		srcPath := en.Src
		if member {
			srcFlags, srcPath = src.flags, src.path
		} else if _, ok := inode(en.Src); ok {
			srcFlags = rawFlags(filepath.Base(en.Src))
		} else {
			// Source gone (archived/expunged elsewhere): drop the entry.
			os.Remove(v.path)
			delete(known, ino)
			e.dirty = true
			st.Unlinked++
			continue
		}
		merged := maildir.NormFlags(strings.ReplaceAll(mergeFlags(en.Flags, v.flags, srcFlags), "T", ""))
		if merged != srcFlags {
			np, err := maildir.RenameFlags(srcPath, merged)
			if err == nil {
				st.FlagsToSource++
				srcPath = np
				if a := acctByName[en.Acct]; a != nil {
					mark(a, e.remoteOf(a, np))
				}
			}
		}
		if merged != v.flags {
			if np, err := maildir.RenameFlags(v.path, merged); err == nil {
				st.FlagsToView++
				v.path = np
			}
		}
		if en.Flags != merged || en.Src != srcPath {
			en.Flags, en.Src = merged, srcPath
			e.dirty = true
		}
		// Left the view (e.g. read in @Unread, unflagged): unlink.
		stillMember := member
		switch k {
		case Unread:
			stillMember = member && !strings.ContainsRune(merged, 'S')
		case Flagged:
			stillMember = member && strings.ContainsRune(merged, 'F')
		}
		if !stillMember {
			os.Remove(v.path)
			delete(known, ino)
			e.dirty = true
			st.Unlinked++
			skip[ino] = true
		}
	}

	// New members: link them in.
	for ino, src := range want {
		if _, ok := known[ino]; ok || skip[ino] {
			continue
		}
		sub := filepath.Base(filepath.Dir(src.path))
		lp := filepath.Join(dir, sub, filepath.Base(src.path))
		if err := os.Link(src.path, lp); err != nil {
			if !os.IsExist(err) {
				e.Log.Warn("view link failed", "view", k, "err", err)
			}
			continue
		}
		known[ino] = &entry{Src: src.path, Acct: src.acct.Name, Flags: src.flags}
		e.dirty = true
		st.Linked++
	}
	return nil
}

// mergeFlags is a three-way merge over maildir letters (incl. T).
func mergeFlags(base, a, b string) string {
	in := func(s string, c byte) bool { return strings.IndexByte(s, c) >= 0 }
	var out []byte
	for _, c := range []byte("DFRST") {
		ib, ia, ibb := in(base, c), in(a, c), in(b, c)
		keep := ia || ibb
		if ib {
			keep = ia && ibb
		}
		if keep {
			out = append(out, c)
		}
	}
	return string(out)
}

type triaged struct {
	cat newsletter.Category
	id  string // Message-ID
}

// TriageMuttrc is where triage scores go (next to the overrides file).
func (e *Engine) TriageMuttrc() string {
	return filepath.Join(filepath.Dir(e.SendersPath), "triage.muttrc")
}

// WriteTriage classifies every INBOX message and writes the neomutt
// scores when they changed.
func (e *Engine) WriteTriage() error {
	e.loadSenders()
	known := map[string]newsletter.Category{}
	seen := map[uint64]bool{}
	for _, dir := range InboxDirs(e.Cfg) {
		for _, f := range scanMaildir(dir) {
			if strings.ContainsRune(f.flags, 'T') {
				continue
			}
			t := e.category(f)
			seen[f.ino] = true
			if t.id != "" {
				known[t.id] = t.cat
			}
		}
	}
	for ino := range e.cats { // forget mail that left INBOX
		if !seen[ino] {
			delete(e.cats, ino)
		}
	}
	m := newsletter.Muttrc(e.senders, known)
	path := e.TriageMuttrc()
	if old, err := os.ReadFile(path); err == nil && string(old) == m {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(m), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return nil
}

// category classifies a message once per inode (and again when the
// sender overrides change).
func (e *Engine) category(f vfile) triaged {
	if t, ok := e.cats[f.ino]; ok {
		return t
	}
	t := triaged{cat: newsletter.Important}
	if data, err := os.ReadFile(f.path); err == nil {
		t.cat, _ = newsletter.Classify(data, e.senders)
		t.id = msginfo.ParseAll(data).MessageID
	}
	if e.cats == nil {
		e.cats = map[uint64]triaged{}
	}
	e.cats[f.ino] = t
	return t
}

// loadSenders rereads the overrides when the file changed, which
// reclassifies everything.
func (e *Engine) loadSenders() {
	var mod time.Time
	if fi, err := os.Stat(e.SendersPath); err == nil {
		mod = fi.ModTime()
	}
	if e.senders != nil && mod.Equal(e.sendersMod) {
		return
	}
	s, err := newsletter.LoadSenders(e.SendersPath)
	if err != nil {
		e.Log.Warn("triage senders", "err", err)
		s = newsletter.Senders{}
	}
	e.senders, e.sendersMod, e.cats = s, mod, nil
}

// InboxDirs lists each account's local INBOX maildir.
func InboxDirs(cfg *config.Config) map[string]string {
	out := map[string]string{}
	for i := range cfg.Accounts {
		a := &cfg.Accounts[i]
		out[a.Name] = localDir(cfg, a, "INBOX")
	}
	return out
}
