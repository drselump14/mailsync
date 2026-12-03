// Package syncer synchronises IMAP folders with Maildir using
// offlineimap-compatible state, so either tool can run on the same data.
package syncer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/mail"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/drselump14/mailsync/internal/auth"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/layout"
	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/msginfo"
	"github.com/drselump14/mailsync/internal/otp"
	"github.com/drselump14/mailsync/internal/status"
)

const batchSize = 50

// Mass-deletion guard for push_deletes: refuse when more than this many
// messages AND more than half the folder vanished locally.
const deleteGuardMin = 10

type Syncer struct {
	Gen  config.General
	Acct config.Account
	Log  *slog.Logger

	// OnProgress, if set, is called as the sync advances (from the sync
	// goroutine; keep it cheap).
	OnProgress func(Progress)

	// isArchive overrides Gmail All Mail detection (tests).
	isArchive func(name string) bool

	cur Progress
}

// Progress describes where a running sync is.
type Progress struct {
	Phase       string `json:"phase"`          // connecting|listing|checking|pushing|downloading
	Mode        string `json:"mode,omitempty"` // current folder's sync mode, once known
	Folder      string `json:"folder,omitempty"`
	FolderIndex int    `json:"folder_index,omitempty"` // 1-based
	FolderCount int    `json:"folder_count,omitempty"`
	Done        int    `json:"done,omitempty"` // downloading: messages fetched
	Total       int    `json:"total,omitempty"`
}

func (s *Syncer) progress(phase string, done, total int) {
	if s.OnProgress == nil {
		return
	}
	s.cur.Phase, s.cur.Done, s.cur.Total = phase, done, total
	s.OnProgress(s.cur)
}

// gmailArchive reports whether a folder is Gmail's All Mail: every message
// lives there, other folders are labels. Deleting from a label folder
// (STORE \Deleted + EXPUNGE) only removes that label, i.e. archives the
// message. Deleting from All Mail itself is left local: the message is
// already archived, and pushing it would trash it (or be ignored, depending
// on the account's IMAP settings).
func (s *Syncer) gmailArchive(c *imapclient.Client, mb *imap.ListData) bool {
	if s.isArchive != nil {
		return s.isArchive(mb.Mailbox)
	}
	if !c.Caps().Has("X-GM-EXT-1") {
		return false
	}
	return hasAttr(mb.Attrs, `\All`) || mb.Mailbox == "[Gmail]/All Mail"
}

type FolderResult struct {
	Folder       string
	New          int      // downloaded
	Deleted      int      // removed locally (expunged on server)
	FlagChange   int      // local files renamed
	Pushed       int      // flag changes sent to server
	PushedDel    int      // local deletions sent to server
	KeptArchived int      // Gmail All Mail: deleted locally, kept (archived) on server
	Unseen       []NewMsg // new messages downloaded without \Seen (capped)
	unseenCount  int
	Mode         string // how remote flags were read: Mode* constants
	Uploaded     int    // local-only messages appended to the server (push_new)
	LocalOnly    int    // local messages without UID (not uploaded)
	Err          error
}

func (fr FolderResult) Changed() bool {
	return fr.New+fr.Deleted+fr.FlagChange+fr.Pushed+fr.PushedDel+fr.Uploaded > 0
}

// NewMsg describes a newly downloaded unread message (for notifications).
type NewMsg struct {
	Folder, From, Subject string
	MessageID             string    // for notification dedupe
	Preview               string    // first ~80 chars of the body
	Date                  time.Time // server INTERNALDATE (arrival time)
	OTP                   string    // one-time code found in the message, if any
	Addr, To              string    // sender address; To + Cc
	Path                  string    // maildir file as delivered (flags may change later)
}

// Details are kept for up to this many unread new messages per folder per
// sync (notifications filter them; a big first sync shouldn't hold more).
const maxUnseenInfo = 500

// NewUnseen returns unread new messages in the given folders, plus the total
// count of unread new messages in them (which may exceed the list).
func (r Result) NewUnseen(folders []string) ([]NewMsg, int) {
	var out []NewMsg
	n := 0
	for _, fr := range r.Folders {
		if !slices.Contains(folders, fr.Folder) {
			continue
		}
		n += fr.unseenCount
		out = append(out, fr.Unseen...)
	}
	return out, n
}

type Result struct {
	Folders []FolderResult
	Elapsed time.Duration
}

func (r Result) Summary() string {
	var t FolderResult
	e := 0
	for _, fr := range r.Folders {
		t.New += fr.New
		t.Deleted += fr.Deleted
		t.FlagChange += fr.FlagChange
		t.Pushed += fr.Pushed
		t.PushedDel += fr.PushedDel
		t.Uploaded += fr.Uploaded
		t.KeptArchived += fr.KeptArchived
		t.LocalOnly += fr.LocalOnly
		if fr.Err != nil {
			e++
		}
	}
	s := fmt.Sprintf("%d folders, +%d new, -%d deleted, %d flag changes", len(r.Folders), t.New, t.Deleted, t.FlagChange)
	if t.Pushed+t.PushedDel+t.Uploaded > 0 {
		s += fmt.Sprintf(", pushed %d flags/%d deletes/%d uploads", t.Pushed, t.PushedDel, t.Uploaded)
	}
	if t.KeptArchived > 0 {
		s += fmt.Sprintf(", %d deleted locally but kept archived", t.KeptArchived)
	}
	modes := map[string]int{}
	for _, fr := range r.Folders {
		if fr.Mode != "" {
			modes[fr.Mode]++
		}
	}
	var mparts []string
	for _, m := range []string{ModeUnchanged, ModeIncremental, ModeFull, ModeEmpty} {
		if modes[m] > 0 {
			mparts = append(mparts, fmt.Sprintf("%d %s", modes[m], m))
		}
	}
	if len(mparts) > 0 {
		s += " · " + strings.Join(mparts, ", ")
	}
	if t.LocalOnly > 0 {
		s += fmt.Sprintf(", %d local-only", t.LocalOnly)
	}
	return s + fmt.Sprintf(", %d errors (%s)", e, r.Elapsed.Round(time.Millisecond))
}

func (r Result) NewCount() int {
	n := 0
	for _, fr := range r.Folders {
		n += fr.New
	}
	return n
}

func (r Result) Changed() bool {
	for _, fr := range r.Folders {
		if fr.Changed() {
			return true
		}
	}
	return false
}

func (r Result) Err() error {
	var errs []string
	for _, fr := range r.Folders {
		if fr.Err != nil {
			errs = append(errs, fr.Folder+": "+fr.Err.Error())
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("%s", strings.Join(errs, "; "))
}

// Dial connects and authenticates.
func Dial(ctx context.Context, gen config.General, acct config.Account, opts *imapclient.Options) (*imapclient.Client, error) {
	addr := net.JoinHostPort(acct.Host, strconv.Itoa(acct.Port))
	var (
		c   *imapclient.Client
		err error
	)
	switch acct.TLS {
	case "starttls":
		c, err = imapclient.DialStartTLS(addr, opts)
	case "none":
		c, err = imapclient.DialInsecure(addr, opts)
	default:
		c, err = imapclient.DialTLS(addr, opts)
	}
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", addr, err)
	}
	p := &auth.Provider{Gen: gen, Acct: acct}
	if err := p.Login(ctx, c); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// Run syncs the given folders (server names), or all wanted folders if nil.
func (s *Syncer) Run(ctx context.Context, only []string) (Result, error) {
	start := time.Now()
	var res Result
	lay := s.Gen.Layout(&s.Acct)

	unlock, err := lay.Lock()
	if err != nil {
		return res, err
	}
	defer unlock()
	s.cur = Progress{}
	s.progress("connecting", 0, 0)

	c, err := Dial(ctx, s.Gen, s.Acct, nil)
	if err != nil {
		return res, err
	}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	defer func() {
		_ = c.Logout().Wait()
		c.Close()
	}()

	s.progress("listing", 0, 0)
	list, err := c.List("", "*", nil).Collect()
	if err != nil {
		return res, fmt.Errorf("list: %w", err)
	}
	want := map[string]bool{}
	for _, f := range only {
		want[f] = true
	}
	locals := map[string]string{} // local name -> remote, to catch collisions
	saveFolderCache(lay.FolderCachePath(), list)

	var selected []*imap.ListData
	for _, mb := range list {
		if hasAttr(mb.Attrs, imap.MailboxAttrNoSelect) || hasAttr(mb.Attrs, imap.MailboxAttrNonExistent) {
			continue
		}
		if len(only) > 0 {
			if !want[mb.Mailbox] {
				continue
			}
			delete(want, mb.Mailbox)
		} else if !s.Acct.WantFolder(mb.Mailbox) {
			continue
		}
		selected = append(selected, mb)
	}
	for i, mb := range selected {
		s.cur = Progress{Folder: mb.Mailbox, FolderIndex: i + 1, FolderCount: len(selected)}
		s.progress("checking", 0, 0)
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		f := lay.Resolve(mb.Mailbox, mb.Delim)
		if prev, dup := locals[f.Local]; dup {
			fr := FolderResult{Folder: mb.Mailbox, Err: fmt.Errorf("local folder %q already used by %q; skipped (exclude one of them)", f.Local, prev)}
			res.Folders = append(res.Folders, fr)
			continue
		}
		locals[f.Local] = mb.Mailbox
		fr := s.syncFolder(c, lay, f, s.gmailArchive(c, mb))
		if fr.Err != nil {
			s.Log.Error("folder sync failed", "folder", mb.Mailbox, "err", fr.Err)
		} else if fr.Changed() {
			s.Log.Info("folder synced", "folder", mb.Mailbox, "local", f.Local, "mode", fr.Mode,
				"new", fr.New, "deleted", fr.Deleted, "flags", fr.FlagChange,
				"pushed", fr.Pushed, "pushed_deletes", fr.PushedDel, "uploaded", fr.Uploaded)
		}
		if fr.LocalOnly > 0 {
			s.Log.Warn("local-only messages not uploaded (set push_new = true)",
				"folder", mb.Mailbox, "count", fr.LocalOnly)
		}
		res.Folders = append(res.Folders, fr)
	}
	for f := range want {
		res.Folders = append(res.Folders, FolderResult{Folder: f, Err: fmt.Errorf("no such folder")})
	}
	res.Elapsed = time.Since(start)
	if res.Changed() && s.Acct.PostsyncHook != "" {
		s.runHook(ctx, res)
	}
	return res, ctx.Err()
}

// runHook runs postsync_hook with MAILSYNC_ACCOUNT and MAILSYNC_NEW set.
// saveFolderCache records selectable server folders (for shell completion).
func saveFolderCache(path string, list []*imap.ListData) {
	var names []string
	for _, mb := range list {
		if !hasAttr(mb.Attrs, imap.MailboxAttrNoSelect) && !hasAttr(mb.Attrs, imap.MailboxAttrNonExistent) {
			names = append(names, mb.Mailbox)
		}
	}
	b, _ := json.Marshal(names)
	if os.MkdirAll(filepath.Dir(path), 0o700) == nil && os.WriteFile(path+".tmp", b, 0o600) == nil {
		_ = os.Rename(path+".tmp", path)
	}
}

func (s *Syncer) runHook(ctx context.Context, res Result) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", s.Acct.PostsyncHook)
	cmd.Env = append(os.Environ(), "MAILSYNC_ACCOUNT="+s.Acct.Name, "MAILSYNC_NEW="+strconv.Itoa(res.NewCount()))
	out, err := cmd.CombinedOutput()
	if err != nil {
		s.Log.Warn("postsync hook failed", "err", err, "output", strings.TrimSpace(string(out)))
	}
}

func hasAttr(attrs []imap.MailboxAttr, a imap.MailboxAttr) bool {
	for _, x := range attrs {
		if strings.EqualFold(string(x), string(a)) {
			return true
		}
	}
	return false
}

func (s *Syncer) syncFolder(c *imapclient.Client, lay *layout.Layout, f layout.Folder, archive bool) (fr FolderResult) {
	fr.Folder = f.Remote
	md := maildir.Dir{Path: lay.MaildirPath(f), MD5: f.MD5}
	if err := md.Ensure(); err != nil {
		fr.Err = err
		return
	}
	db, err := status.Open(lay.StatusPath(f))
	if err != nil {
		fr.Err = err
		return
	}
	defer db.Close()
	st, err := db.Load()
	if err != nil {
		fr.Err = fmt.Errorf("load status: %w", err)
		return
	}
	idx, err := md.Scan()
	if err != nil {
		fr.Err = fmt.Errorf("scan maildir: %w", err)
		return
	}
	condstore := c.Caps().Has(imap.CapCondStore)
	sel, err := c.Select(f.Remote, &imap.SelectOptions{ReadOnly: s.Acct.ReadOnly(), CondStore: condstore}).Wait()
	if err != nil {
		fr.Err = fmt.Errorf("select: %w", err)
		return
	}

	// UIDVALIDITY, stored where offlineimap keeps it. A change means UIDs
	// were reassigned; like offlineimap we refuse rather than guess.
	rvp := lay.RemoteValidityPath(f)
	saved, err := layout.ReadValidity(rvp)
	if err != nil {
		fr.Err = err
		return
	}
	if saved != 0 && saved != sel.UIDValidity {
		fr.Err = fmt.Errorf("UIDVALIDITY changed (saved %d, server %d); folder skipped. To re-download: move %s away, delete %s and %s",
			saved, sel.UIDValidity, md.Path, lay.StatusPath(f), rvp)
		return
	}
	if saved == 0 {
		if err := layout.WriteValidity(rvp, sel.UIDValidity); err != nil {
			fr.Err = err
			return
		}
	}
	if v, _ := layout.ReadValidity(lay.LocalValidityPath(f)); v == 0 {
		_ = layout.WriteValidity(lay.LocalValidityPath(f), 42) // offlineimap's maildir magic
	}

	// Upload local-only messages first (mutt moves, drafts), so the flag
	// listing below already includes them under their new UIDs.
	if s.Acct.PushNew && len(idx.Foreign) > 0 {
		if err := s.upload(c, md, idx, f, sel, db, &fr); err != nil {
			fr.Err = err
			fr.LocalOnly = len(idx.Foreign)
			return
		}
		sel.NumMessages += uint32(fr.Uploaded)
	}
	fr.LocalOnly = len(idx.Foreign)

	msp := lay.ModSeqPath(f)
	prev, _ := LoadModState(msp)
	remote, mode, err := RemoteFlags(c, sel, prev, st)
	fr.Mode = mode
	s.cur.Mode = mode
	if err != nil {
		fr.Err = err
		return
	}
	s.progress("checking", 0, 0)
	// Record the SELECT-time state once the folder synced cleanly; changes
	// after SELECT (including our own pushes) are picked up next time.
	defer func() {
		if fr.Err == nil && sel.HighestModSeq > 0 {
			_ = ModState{UIDValidity: sel.UIDValidity, ModSeq: sel.HighestModSeq,
				UIDNext: uint32(sel.UIDNext), Exists: sel.NumMessages}.Save(msp)
		}
	}()

	sets := map[uint32]string{}
	var dels []uint32
	commit := func() {
		if err := db.Apply(sets, dels); err != nil && fr.Err == nil {
			fr.Err = fmt.Errorf("save status: %w", err)
		}
		clear(sets)
		dels = dels[:0]
	}

	// 1. Expunged on server -> delete locally.
	for uid := range st {
		if _, ok := remote[uid]; ok {
			continue
		}
		if err := md.Remove(idx, uid); err != nil {
			fr.Err = err
			return
		}
		dels = append(dels, uid)
		fr.Deleted++
	}

	// 2. Reconcile flags (three-way: status = last agreed state).
	var fresh, gone []uint32
	type push struct{ add, del string }
	pushes := map[push][]uint32{}
	pending := map[uint32]string{}
	for uid, rf := range remote {
		sf, inSt := st[uid]
		rel, inLocal := idx.UIDs[uid]
		switch {
		case !inSt && !inLocal:
			fresh = append(fresh, uid)
		case !inSt && inLocal:
			// File without status row (interrupted run / lost status): adopt,
			// taking the server's flags.
			if err := md.SetFlags(idx, uid, rf); err != nil {
				fr.Err = err
				return
			}
			sets[uid] = rf
		case inSt && !inLocal:
			if archive && s.Acct.PushDeletes {
				// Gmail All Mail: deleted locally, stays archived on the
				// server. Keep the status row so it isn't re-downloaded.
				fr.KeptArchived++
			} else if s.Acct.PushDeletes {
				gone = append(gone, uid)
			} else {
				fresh = append(fresh, uid) // mirror: download again
			}
		default:
			lf := maildir.FlagsOf(rel)
			if !s.Acct.PushFlags || lf == sf {
				// Pull. Without push_flags, local-only edits survive until
				// the server's flags change.
				if rf != sf {
					if err := md.SetFlags(idx, uid, rf); err != nil {
						fr.Err = err
						return
					}
					sets[uid] = rf
					fr.FlagChange++
				}
				continue
			}
			want := MergeFlags(sf, lf, rf)
			if want != rf {
				k := push{add: flagDiff(want, rf), del: flagDiff(rf, want)}
				pushes[k] = append(pushes[k], uid)
				pending[uid] = want
			} else {
				sets[uid] = want
			}
			if lf != want {
				if err := md.SetFlags(idx, uid, want); err != nil {
					fr.Err = err
					return
				}
				fr.FlagChange++
			}
		}
	}

	// 3. Push local flag changes.
	if len(pushes) > 0 || len(gone) > 0 {
		s.progress("pushing", 0, 0)
	}
	for k, uids := range pushes {
		if err := storeFlags(c, uids, k.add, k.del); err != nil {
			fr.Err = fmt.Errorf("push flags: %w", err)
			break
		}
		for _, u := range uids {
			sets[u] = pending[u]
		}
		fr.Pushed += len(uids)
	}
	commit()
	if fr.Err != nil {
		return
	}

	// 4. Push local deletions.
	if len(gone) > 0 {
		if len(gone) > deleteGuardMin && len(gone)*2 > len(st) {
			fr.Err = fmt.Errorf("refusing to delete %d of %d messages on the server: were local files removed by accident? Restore them, or delete %s to re-download",
				len(gone), len(st), lay.StatusPath(f))
			return
		}
		uids := make([]imap.UID, len(gone))
		for i, u := range gone {
			uids[i] = imap.UID(u)
		}
		set := imap.UIDSetNum(uids...)
		err := c.Store(set, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close()
		if err == nil {
			caps := c.Caps()
			if caps.Has(imap.CapUIDPlus) || caps.Has(imap.CapIMAP4rev2) {
				err = c.UIDExpunge(set).Close()
			} else {
				err = c.Expunge().Close()
			}
		}
		if err != nil {
			fr.Err = fmt.Errorf("push deletes: %w", err)
			return
		}
		dels = append(dels, gone...)
		fr.PushedDel = len(gone)
		commit()
	}

	// 5. Download new messages.
	slices.Sort(fresh)
	if len(fresh) > 0 {
		s.progress("downloading", 0, len(fresh))
	}
	section := &imap.FetchItemBodySection{Peek: true}
	for i := 0; i < len(fresh); i += batchSize {
		batch := fresh[i:min(i+batchSize, len(fresh))]
		uids := make([]imap.UID, len(batch))
		for j, u := range batch {
			uids[j] = imap.UID(u)
			if _, ok := idx.UIDs[u]; ok { // stale copy, replace
				_ = md.Remove(idx, u)
			}
		}
		cmd := c.Fetch(imap.UIDSetNum(uids...), &imap.FetchOptions{
			UID: true, Flags: true, InternalDate: true,
			BodySection: []*imap.FetchItemBodySection{section},
		})
		for {
			msg := cmd.Next()
			if msg == nil {
				break
			}
			buf, err := msg.Collect()
			if err != nil {
				fr.Err = err
				break
			}
			body := buf.FindBodySection(section)
			if body == nil {
				continue
			}
			uid := uint32(buf.UID)
			flags := toMaildirFlags(buf.Flags)
			if err := md.Deliver(idx, uid, body, flags, buf.InternalDate); err != nil {
				fr.Err = fmt.Errorf("deliver uid %d: %w", uid, err)
				break
			}
			sets[uid] = flags
			fr.New++
			s.progress("downloading", fr.New, len(fresh))
			if !strings.ContainsRune(flags, 'S') {
				fr.unseenCount++
				if len(fr.Unseen) < maxUnseenInfo {
					in := msginfo.ParseAll(body)
					fr.Unseen = append(fr.Unseen, NewMsg{Folder: f.Remote, From: in.From, Subject: in.Subject,
						MessageID: in.MessageID, Preview: in.Preview, Date: buf.InternalDate,
						OTP:  findOTP(in.Subject, body, buf.InternalDate),
						Addr: in.Addr, To: in.To, Path: filepath.Join(md.Path, idx.UIDs[uid])})
				}
			}
		}
		if err := cmd.Close(); err != nil && fr.Err == nil {
			fr.Err = fmt.Errorf("fetch bodies: %w", err)
		}
		commit()
		if fr.Err != nil {
			return
		}
	}
	return
}

// Mass-upload guard: refuse when more than this many messages AND more than
// half the folder look local-only (e.g. an FMD5/nametrans mismatch would
// otherwise re-upload the whole folder).
const uploadGuardMin = 50

func (s *Syncer) upload(c *imapclient.Client, md maildir.Dir, idx *maildir.Index, f layout.Folder,
	sel *imap.SelectData, db *status.DB, fr *FolderResult) error {
	n := len(idx.Foreign)
	if n > uploadGuardMin && n*2 > n+len(idx.UIDs) {
		return fmt.Errorf("refusing to upload %d of %d local messages: folder identity (FMD5) mismatch? check sep/nametrans settings",
			n, n+len(idx.UIDs))
	}
	uidplus := c.Caps().Has(imap.CapUIDPlus) || c.Caps().Has(imap.CapIMAP4rev2)
	todo := slices.Clone(idx.Foreign)
	for i, rel := range todo {
		s.progress("uploading", i, len(todo))
		flags := maildir.FlagsOf(rel)
		if strings.ContainsRune(flags, 'T') {
			continue // marked deleted locally: don't resurrect it on the server
		}
		path := filepath.Join(md.Path, rel)
		data, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue // the MUA moved it meanwhile
			}
			return err
		}
		cmd := c.Append(f.Remote, int64(len(data)), &imap.AppendOptions{Flags: toIMAPFlags(flags), Time: messageDate(data, path)})
		if _, err := cmd.Write(data); err != nil {
			cmd.Close()
			return fmt.Errorf("append %s: %w", rel, err)
		}
		if err := cmd.Close(); err != nil {
			return fmt.Errorf("append %s: %w", rel, err)
		}
		ad, err := cmd.Wait()
		if err != nil {
			return fmt.Errorf("append %s: %w", rel, err)
		}
		if uidplus && ad != nil && ad.UID != 0 && ad.UIDValidity == sel.UIDValidity {
			uid := uint32(ad.UID)
			if err := md.Adopt(idx, rel, uid, flags); err != nil {
				return err
			}
			// Status row right away: a crash now must not upload it twice.
			if err := db.Apply(map[uint32]string{uid: flags}, nil); err != nil {
				return err
			}
		} else {
			// No APPENDUID: the server copy is downloaded next pass; drop the
			// local one to avoid a duplicate.
			if err := os.Remove(path); err != nil {
				return err
			}
			idx.Foreign = slices.DeleteFunc(idx.Foreign, func(r string) bool { return r == rel })
		}
		fr.Uploaded++
	}
	return nil
}

// messageDate: the Date header (like offlineimap), else the file mtime.
func messageDate(data []byte, path string) time.Time {
	if m, err := mail.ReadMessage(bytes.NewReader(data)); err == nil {
		if t, err := m.Header.Date(); err == nil {
			return t
		}
	}
	if st, err := os.Stat(path); err == nil {
		return st.ModTime()
	}
	return time.Time{}
}

// MergeFlags does a three-way merge: changes made on either side since the
// last agreed state (base) are applied.
func MergeFlags(base, local, remote string) string {
	in := func(s string, c byte) bool { return strings.IndexByte(s, c) >= 0 }
	var out []byte
	for _, c := range []byte("DFRST") {
		inB, inL, inR := in(base, c), in(local, c), in(remote, c)
		var keep bool
		if inB {
			keep = inL && inR // removed on either side -> removed
		} else {
			keep = inL || inR // added on either side -> added
		}
		if keep {
			out = append(out, c)
		}
	}
	return string(out)
}

func flagDiff(a, b string) string {
	var out []byte
	for i := 0; i < len(a); i++ {
		if strings.IndexByte(b, a[i]) < 0 {
			out = append(out, a[i])
		}
	}
	return string(out)
}

var letterToFlag = map[byte]imap.Flag{
	'D': imap.FlagDraft, 'F': imap.FlagFlagged, 'R': imap.FlagAnswered,
	'S': imap.FlagSeen, 'T': imap.FlagDeleted,
}

func toIMAPFlags(s string) []imap.Flag {
	var out []imap.Flag
	for i := 0; i < len(s); i++ {
		if f, ok := letterToFlag[s[i]]; ok {
			out = append(out, f)
		}
	}
	return out
}

func storeFlags(c *imapclient.Client, uids []uint32, add, del string) error {
	ids := make([]imap.UID, len(uids))
	for i, u := range uids {
		ids[i] = imap.UID(u)
	}
	set := imap.UIDSetNum(ids...)
	if add != "" {
		if err := c.Store(set, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: toIMAPFlags(add)}, nil).Close(); err != nil {
			return err
		}
	}
	if del != "" {
		if err := c.Store(set, &imap.StoreFlags{Op: imap.StoreFlagsDel, Silent: true, Flags: toIMAPFlags(del)}, nil).Close(); err != nil {
			return err
		}
	}
	return nil
}

func toMaildirFlags(flags []imap.Flag) string {
	var b strings.Builder
	for _, f := range flags {
		switch strings.ToLower(string(f)) {
		case `\draft`:
			b.WriteByte('D')
		case `\flagged`:
			b.WriteByte('F')
		case `\answered`:
			b.WriteByte('R')
		case `\seen`:
			b.WriteByte('S')
		case `\deleted`:
			b.WriteByte('T')
		}
	}
	return maildir.NormFlags(b.String())
}

// findOTP looks for a one-time code in recent mail (codes expire; old mail
// from a first sync isn't worth decoding again).
func findOTP(subject string, body []byte, arrived time.Time) string {
	if !arrived.IsZero() && time.Since(arrived) > 24*time.Hour {
		return ""
	}
	return otp.Find(subject, msginfo.Extract(body, 16<<10).Body)
}
