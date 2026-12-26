package syncer

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/layout"
	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/status"
	"github.com/drselump14/mailsync/internal/testimap"
	"github.com/drselump14/mailsync/internal/utf7"
)

func newSyncer(t *testing.T, addr string) *Syncer {
	host, port, _ := net.SplitHostPort(addr)
	p, _ := strconv.Atoi(port)
	dir := t.TempDir()
	acct := config.Account{
		Name: "test", Host: host, Port: p, TLS: "none", User: testimap.User,
		Auth: "password", PasswordCmd: "echo " + testimap.Pass,
		Interval:           config.Duration{Duration: time.Hour},
		Maildir:            filepath.Join(dir, "Mail"),
		OfflineimapAccount: "test", LocalRepository: "test-Local", RemoteRepository: "test-Remote",
		Sep: ".", ArchiveFolder: "Archive",
	}
	return &Syncer{
		Gen:  config.General{StateDir: filepath.Join(dir, "meta")},
		Acct: acct,
		Log:  slog.New(slog.DiscardHandler),
	}
}

func (s *Syncer) mustRun(t *testing.T, only ...string) Result {
	t.Helper()
	res, err := s.Run(context.Background(), only)
	if err == nil {
		err = res.Err()
	}
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	return res
}

func total(r Result) FolderResult {
	var t FolderResult
	for _, f := range r.Folders {
		t.New += f.New
		t.Deleted += f.Deleted
		t.FlagChange += f.FlagChange
		t.Pushed += f.Pushed
		t.PushedDel += f.PushedDel
		t.Uploaded += f.Uploaded
		t.KeptArchived += f.KeptArchived
		t.LocalOnly += f.LocalOnly
	}
	return t
}

// files returns "sub/name" entries in a maildir folder, sorted.
func files(t *testing.T, md string) []string {
	t.Helper()
	var out []string
	for _, sub := range []string{"new", "cur"} {
		ents, _ := os.ReadDir(filepath.Join(md, sub))
		for _, e := range ents {
			out = append(out, sub+"/"+e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func fileFor(t *testing.T, md string, uid int) string {
	t.Helper()
	tag := ",U=" + strconv.Itoa(uid) + ","
	for _, f := range files(t, md) {
		if strings.Contains(f, tag) {
			return f
		}
	}
	t.Fatalf("no file for uid %d in %v", uid, files(t, md))
	return ""
}

func serverFlags(t *testing.T, c *imapclient.Client, mbox string) map[uint32]string {
	t.Helper()
	if _, err := c.Select(mbox, nil).Wait(); err != nil {
		t.Fatal(err)
	}
	msgs, err := c.Fetch(imap.UIDSet{{Start: 1, Stop: 0}}, &imap.FetchOptions{UID: true, Flags: true}).Collect()
	if err != nil {
		t.Fatal(err)
	}
	out := map[uint32]string{}
	for _, m := range msgs {
		out[uint32(m.UID)] = toMaildirFlags(m.Flags)
	}
	return out
}

func md5hex(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

var oimapName = regexp.MustCompile(`^(new|cur)/\d+_\d+\.\d+\.[^,/]+,U=\d+,FMD5=[0-9a-f]{32}:2,[A-Z]*$`)

func TestPullOfflineimapLayout(t *testing.T) {
	srv := testimap.Start(t, "Archive", "Archive/2026", "Sent Mail")
	c := srv.Client()
	testimap.Append(t, c, "INBOX", testimap.Msg("one"))
	testimap.Append(t, c, "INBOX", testimap.Msg("two"), imap.FlagSeen)
	testimap.Append(t, c, "INBOX", testimap.Msg("three"), imap.FlagSeen, imap.FlagFlagged)
	testimap.Append(t, c, "Archive/2026", testimap.Msg("old"), imap.FlagSeen)
	testimap.Append(t, c, "Sent Mail", testimap.Msg("sent"), imap.FlagSeen)

	s := newSyncer(t, srv.Addr)
	s.Acct.NameTrans = map[string]string{"Sent Mail": "sent"}
	r := total(s.mustRun(t))
	if r.New != 5 {
		t.Fatalf("new = %d", r.New)
	}
	root := s.Acct.Maildir
	inbox := filepath.Join(root, "INBOX")
	got := files(t, inbox)
	if len(got) != 3 {
		t.Fatalf("inbox = %v", got)
	}
	for _, f := range got {
		if !oimapName.MatchString(f) {
			t.Errorf("not offlineimap format: %s", f)
		}
		if !strings.Contains(f, "FMD5="+md5hex("INBOX")) {
			t.Errorf("wrong FMD5: %s", f)
		}
		// offlineimap: S -> cur, else new
		if strings.HasPrefix(f, "cur/") != strings.Contains(maildir.FlagsOf(f), "S") {
			t.Errorf("wrong subdir: %s", f)
		}
	}
	// "/" -> sep ".", nametrans applied, FMD5 = md5(remote name) for translated folders.
	if n := len(files(t, filepath.Join(root, "Archive.2026"))); n != 1 {
		t.Fatalf("Archive.2026 = %d", n)
	}
	sent := files(t, filepath.Join(root, "sent"))
	if len(sent) != 1 || !strings.Contains(sent[0], "FMD5="+md5hex("Sent Mail")) {
		t.Fatalf("sent = %v", sent)
	}

	// Status DB and validity files where offlineimap keeps them.
	meta := s.Gen.StateDir
	db, err := status.Open(filepath.Join(meta, "Account-test", "LocalStatus-sqlite", "INBOX"))
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := db.Load()
	db.Close()
	if len(rows) != 3 || rows[1] != "" || rows[2] != "S" || rows[3] != "FS" {
		t.Fatalf("status rows = %v", rows)
	}
	for _, p := range []string{
		"Repository-test-Remote/FolderValidity/INBOX",
		"Repository-test-Remote/FolderValidity/Archive.2026",
		"Repository-test-Local/FolderValidity/sent",
	} {
		if _, err := os.Stat(filepath.Join(meta, p)); err != nil {
			t.Errorf("missing %s", p)
		}
	}

	// Idempotent.
	if r := total(s.mustRun(t)); r.Changed() {
		t.Fatalf("second run changed %+v", r)
	}

	// Server changes: seen on 1, expunge 2, new message.
	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	c.Store(imap.UIDSetNum(1), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagSeen}}, nil).Close()
	c.Store(imap.UIDSetNum(2), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close()
	if err := c.Expunge().Close(); err != nil {
		t.Fatal(err)
	}
	testimap.Append(t, c, "INBOX", testimap.Msg("four"))
	r = total(s.mustRun(t, "INBOX"))
	if r.New != 1 || r.Deleted != 1 || r.FlagChange != 1 {
		t.Fatalf("result = %+v", r)
	}
	if f := fileFor(t, inbox, 1); !strings.HasPrefix(f, "cur/") || maildir.FlagsOf(f) != "S" {
		t.Fatalf("uid 1 = %s", f)
	}

	// Lost status DB: existing files are adopted, nothing re-downloaded.
	os.RemoveAll(filepath.Join(meta, "Account-test"))
	if r := total(s.mustRun(t, "INBOX")); r.New != 0 {
		t.Fatalf("re-downloaded after status loss: %+v", r)
	}
	if n := len(files(t, inbox)); n != 3 {
		t.Fatalf("inbox after status loss = %d", n)
	}
}

// Files written by offlineimap (other host/pid, P flag) are taken over as-is.
func TestAdoptOfflineimapData(t *testing.T) {
	srv := testimap.Start(t)
	c := srv.Client()
	testimap.Append(t, c, "INBOX", testimap.Msg("a"))
	testimap.Append(t, c, "INBOX", testimap.Msg("b"), imap.FlagSeen)
	sel, _ := c.Select("INBOX", nil).Wait()

	s := newSyncer(t, srv.Addr)
	meta, inbox := s.Gen.StateDir, filepath.Join(s.Acct.Maildir, "INBOX")
	fmd5 := md5hex("INBOX")
	md := maildir.Dir{Path: inbox, MD5: fmd5}
	md.Ensure()
	f1 := "cur/1662399235_0.302.otherhost.local,U=1,FMD5=" + fmd5 + ":2,"   // read locally? no: no S, mutt moved to cur
	f2 := "cur/1662399236_0.302.otherhost.local,U=2,FMD5=" + fmd5 + ":2,PS" // P (passed) set by mutt
	for _, f := range []string{f1, f2} {
		os.WriteFile(filepath.Join(inbox, f), testimap.Msg(f), 0o600)
	}
	layout.WriteValidity(filepath.Join(meta, "Repository-test-Remote", "FolderValidity", "INBOX"), sel.UIDValidity)
	db, _ := status.Open(filepath.Join(meta, "Account-test", "LocalStatus-sqlite", "INBOX"))
	db.Apply(map[uint32]string{1: "", 2: "S"}, nil)
	db.Close()

	r := total(s.mustRun(t))
	if r.Changed() {
		t.Fatalf("adopting offlineimap data changed something: %+v", r)
	}
	if got := files(t, inbox); strings.Join(got, " ") != f1+" "+f2 {
		t.Fatalf("files touched: %v", got)
	}
}

func TestPushFlagsAndDeletes(t *testing.T) {
	srv := testimap.Start(t, "Archive")
	c := srv.Client()
	for i := 0; i < 4; i++ {
		testimap.Append(t, c, "INBOX", testimap.Msg("m"+strconv.Itoa(i)))
	}
	s := newSyncer(t, srv.Addr)
	s.Acct.PushFlags, s.Acct.PushDeletes = true, true
	s.mustRun(t)
	inbox := filepath.Join(s.Acct.Maildir, "INBOX")
	rename := func(uid int, flags string) {
		f := fileFor(t, inbox, uid)
		prefix, _, _ := strings.Cut(f[4:], ":2,")
		if err := os.Rename(filepath.Join(inbox, f), filepath.Join(inbox, "cur", prefix+":2,"+flags)); err != nil {
			t.Fatal(err)
		}
	}

	// Local: read 1, flag 2. Conflict on 3: local adds F, server adds S -> FS.
	rename(1, "S")
	rename(2, "F")
	rename(3, "F")
	c.Select("INBOX", nil).Wait()
	c.Store(imap.UIDSetNum(3), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagSeen}}, nil).Close()
	// Local delete of 4.
	os.Remove(filepath.Join(inbox, fileFor(t, inbox, 4)))

	r := total(s.mustRun(t))
	if r.Pushed != 3 || r.PushedDel != 1 {
		t.Fatalf("result = %+v", r)
	}
	sf := serverFlags(t, c, "INBOX")
	if sf[1] != "S" || sf[2] != "F" || sf[3] != "FS" {
		t.Fatalf("server flags = %v", sf)
	}
	if _, ok := sf[4]; ok {
		t.Fatal("uid 4 not deleted on server")
	}
	if n := len(serverFlags(t, c, "Archive")); n != 1 {
		t.Fatalf("uid 4 not archived: %d", n)
	}
	s.mustRun(t) // downloads the archived message
	if f := maildir.FlagsOf(fileFor(t, inbox, 3)); f != "FS" {
		t.Fatalf("local uid 3 = %s", f)
	}
	if r := total(s.mustRun(t)); r.Changed() {
		t.Fatalf("not converged: %+v", r)
	}

	// Removal on one side wins: local unflags 2.
	rename(2, "")
	s.mustRun(t)
	if sf := serverFlags(t, c, "INBOX"); sf[2] != "" {
		t.Fatalf("unflag not pushed: %v", sf)
	}
}

func TestDeleteGuard(t *testing.T) {
	srv := testimap.Start(t)
	c := srv.Client()
	for i := 0; i < 12; i++ {
		testimap.Append(t, c, "INBOX", testimap.Msg("m"))
	}
	s := newSyncer(t, srv.Addr)
	s.Acct.PushDeletes = true
	s.mustRun(t)
	inbox := filepath.Join(s.Acct.Maildir, "INBOX")
	for _, f := range files(t, inbox) {
		os.Remove(filepath.Join(inbox, f))
	}
	res, _ := s.Run(context.Background(), nil)
	if res.Err() == nil || !strings.Contains(res.Err().Error(), "refusing") {
		t.Fatalf("expected guard error, got %v", res.Err())
	}
	if n := len(serverFlags(t, c, "INBOX")); n != 12 {
		t.Fatalf("server lost messages: %d", n)
	}
}

func TestReadOnlyDefault(t *testing.T) {
	srv := testimap.Start(t)
	c := srv.Client()
	testimap.Append(t, c, "INBOX", testimap.Msg("x"))
	s := newSyncer(t, srv.Addr)
	s.mustRun(t)
	inbox := filepath.Join(s.Acct.Maildir, "INBOX")
	f := fileFor(t, inbox, 1)
	prefix, _, _ := strings.Cut(f[4:], ":2,")
	os.Rename(filepath.Join(inbox, f), filepath.Join(inbox, "cur", prefix+":2,S"))
	os.Remove(filepath.Join(inbox, "cur", prefix+":2,S"))
	r := total(s.mustRun(t))
	if r.Pushed+r.PushedDel != 0 || r.New != 1 {
		t.Fatalf("read-only mode should re-download, not push: %+v", r)
	}
	if sf := serverFlags(t, c, "INBOX"); sf[1] != "" {
		t.Fatalf("server modified: %v", sf)
	}
}

func TestLockAndValidityAndForeign(t *testing.T) {
	srv := testimap.Start(t)
	c := srv.Client()
	testimap.Append(t, c, "INBOX", testimap.Msg("x"))
	s := newSyncer(t, srv.Addr)

	unlock, err := s.Gen.Layout(&s.Acct).Lock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(context.Background(), nil); !errors.Is(err, layout.ErrLocked) {
		t.Fatalf("expected ErrLocked, got %v", err)
	}
	unlock()
	s.mustRun(t)

	// Message moved in from another folder by the MUA: left alone, reported.
	inbox := filepath.Join(s.Acct.Maildir, "INBOX")
	foreign := "cur/123_0.1.h,U=9,FMD5=" + md5hex("Other") + ":2,S"
	os.WriteFile(filepath.Join(inbox, foreign), []byte("x"), 0o600)
	if r := total(s.mustRun(t)); r.LocalOnly != 1 || r.Changed() {
		t.Fatalf("foreign: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(inbox, foreign)); err != nil {
		t.Fatal("foreign file touched")
	}

	// UIDVALIDITY mismatch: folder skipped, files untouched.
	vp := filepath.Join(s.Gen.StateDir, "Repository-test-Remote", "FolderValidity", "INBOX")
	layout.WriteValidity(vp, 987654321)
	before := files(t, inbox)
	res, _ := s.Run(context.Background(), nil)
	if res.Err() == nil || !strings.Contains(res.Err().Error(), "UIDVALIDITY") {
		t.Fatalf("expected UIDVALIDITY error, got %v", res.Err())
	}
	if strings.Join(files(t, inbox), " ") != strings.Join(before, " ") {
		t.Fatal("files changed on UIDVALIDITY error")
	}
}

func TestMergeFlags(t *testing.T) {
	for _, tc := range []struct{ base, l, r, want string }{
		{"", "S", "", "S"},
		{"", "S", "F", "FS"},
		{"S", "", "S", ""},
		{"FS", "S", "FRS", "RS"},
		{"S", "S", "S", "S"},
	} {
		if got := MergeFlags(tc.base, tc.l, tc.r); got != tc.want {
			t.Errorf("Merge(%q,%q,%q)=%q want %q", tc.base, tc.l, tc.r, got, tc.want)
		}
	}
}

func TestResolveMatchesOfflineimap(t *testing.T) {
	// Values observed in a real offlineimap 8.0.3 maildir.
	l := &layout.Layout{Sep: ".", NameTrans: map[string]string{"[Gmail]/Starred": "flagged"}}
	if f := l.Resolve("[Gmail]/Starred", '/'); f.Local != "flagged" || f.MD5 != "650836de11dcd46f0ee1e34984b3bc72" {
		t.Fatalf("flagged: %+v", f)
	}
	if f := l.Resolve("INBOX", '/'); f.MD5 != "7e33429f656f1e6e9d79b29c3f82c57e" {
		t.Fatalf("INBOX: %+v", f)
	}
	if f := l.Resolve("転職gree", '/'); f.Local != "&juKAdw-gree" {
		t.Fatalf("utf7: %+v", f)
	}
	if f := l.Resolve("a/b", '/'); f.Local != "a.b" || f.MD5 != md5hex("a.b") {
		t.Fatalf("nested: %+v", f)
	}
	for in, want := range map[string]string{"✔": "&JxQ-", "✔✔": "&JxQnFA-", "a&b": "a&-b", "plain": "plain"} {
		if got := utf7.Encode(in); got != want {
			t.Errorf("utf7(%q)=%q want %q", in, got, want)
		}
	}
}

// Gmail: deleting in All Mail stays local (message remains archived); deleting
// in a label folder (INBOX) is pushed, which on Gmail just removes the label.
func TestGmailAllMailDeleteStaysLocal(t *testing.T) {
	srv := testimap.Start(t, "All Mail")
	c := srv.Client()
	testimap.Append(t, c, "INBOX", testimap.Msg("inbox"))
	testimap.Append(t, c, "All Mail", testimap.Msg("a1"))
	testimap.Append(t, c, "All Mail", testimap.Msg("a2"))
	s := newSyncer(t, srv.Addr)
	s.Acct.PushFlags, s.Acct.PushDeletes = true, true
	s.isArchive = func(name string) bool { return name == "All Mail" }
	s.mustRun(t)

	root := s.Acct.Maildir
	inbox, all := filepath.Join(root, "INBOX"), filepath.Join(root, "All Mail")
	os.Remove(filepath.Join(inbox, fileFor(t, inbox, 1)))
	os.Remove(filepath.Join(all, fileFor(t, all, 1)))

	for i := 0; i < 3; i++ {
		r := total(s.mustRun(t))
		if i == 0 && (r.PushedDel != 1 || r.KeptArchived != 1) {
			t.Fatalf("run %d: %+v", i, r)
		}
		if r.New != 0 {
			t.Fatalf("run %d re-downloaded: %+v", i, r)
		}
	}
	if n := len(serverFlags(t, c, "All Mail")); n != 2 {
		t.Fatalf("All Mail on server = %d, want 2 (kept archived)", n)
	}
	if sf := serverFlags(t, c, "All Mail"); sf[1] != "" {
		t.Fatalf("All Mail msg got flags %q", sf[1])
	}
	if n := len(serverFlags(t, c, "INBOX")); n != 0 {
		t.Fatalf("INBOX delete not pushed: %d", n)
	}
	if n := len(files(t, all)); n != 1 {
		t.Fatalf("local All Mail = %d, want 1", n)
	}
}

func TestProgressEvents(t *testing.T) {
	srv := testimap.Start(t, "Archive")
	c := srv.Client()
	for i := 0; i < 3; i++ {
		testimap.Append(t, c, "INBOX", testimap.Msg("m"))
	}
	s := newSyncer(t, srv.Addr)
	var evs []Progress
	s.OnProgress = func(p Progress) { evs = append(evs, p) }
	s.mustRun(t)
	var phases []string
	for _, p := range evs {
		if len(phases) == 0 || phases[len(phases)-1] != p.Phase+p.Folder {
			phases = append(phases, p.Phase+p.Folder)
		}
	}
	want := "connecting listing checkingArchive checkingINBOX downloadingINBOX"
	if got := strings.Join(phases, " "); got != want {
		t.Fatalf("phases = %q, want %q", got, want)
	}
	last := evs[len(evs)-1]
	if last.Done != 3 || last.Total != 3 || last.FolderIndex != 2 || last.FolderCount != 2 {
		t.Fatalf("last progress = %+v", last)
	}
}

func TestSyncModeReported(t *testing.T) {
	srv := testimap.Start(t, "Archive") // memserver: no CONDSTORE
	c := srv.Client()
	testimap.Append(t, c, "INBOX", testimap.Msg("m"))
	s := newSyncer(t, srv.Addr)
	var modes []string
	s.OnProgress = func(p Progress) {
		if p.Mode != "" && (len(modes) == 0 || modes[len(modes)-1] != p.Folder+"="+p.Mode) {
			modes = append(modes, p.Folder+"="+p.Mode)
		}
	}
	res := s.mustRun(t)
	got := map[string]string{}
	for _, f := range res.Folders {
		got[f.Folder] = f.Mode
	}
	if got["INBOX"] != ModeFull || got["Archive"] != ModeEmpty {
		t.Fatalf("modes = %v", got)
	}
	if !strings.Contains(res.Summary(), " · 1 full, 1 empty") {
		t.Fatalf("summary = %q", res.Summary())
	}
	if strings.Join(modes, " ") != "Archive=empty INBOX=full" {
		t.Fatalf("progress modes = %v", modes)
	}
}

func TestUploadLocalOnly(t *testing.T) {
	srv := testimap.Start(t, "Archive")
	c := srv.Client()
	testimap.Append(t, c, "INBOX", testimap.Msg("keep"))
	testimap.Append(t, c, "INBOX", testimap.Msg("to-archive"), imap.FlagSeen)
	s := newSyncer(t, srv.Addr)
	s.Acct.PushFlags, s.Acct.PushDeletes, s.Acct.PushNew = true, true, true
	s.mustRun(t)
	root := s.Acct.Maildir
	inbox, archive := filepath.Join(root, "INBOX"), filepath.Join(root, "Archive")

	// mutt "move to Archive": the file keeps INBOX's U=/FMD5 in its name.
	moved := fileFor(t, inbox, 2)
	if err := os.Rename(filepath.Join(inbox, moved), filepath.Join(archive, moved)); err != nil {
		t.Fatal(err)
	}
	// A draft written locally (no U=, in new/ without info suffix).
	draft := []byte("From: me@example.com\r\nSubject: draft\r\nDate: Mon, 02 Jan 2006 15:04:05 +0000\r\n\r\nhi\r\n")
	os.WriteFile(filepath.Join(archive, "new", "1700000000.draft.host"), draft, 0o600)
	// A local-only message marked deleted: must not be uploaded.
	os.WriteFile(filepath.Join(archive, "cur", "1700000001.x.host:2,ST"), testimap.Msg("trashed"), 0o600)

	r := total(s.mustRun(t))
	if r.Uploaded != 2 || r.PushedDel != 1 || r.LocalOnly != 1 {
		t.Fatalf("result = %+v", r)
	}
	if sf := serverFlags(t, c, "INBOX"); len(sf) != 1 {
		t.Fatalf("INBOX on server = %v", sf)
	}
	af := serverFlags(t, c, "Archive")
	seen := 0
	for _, f := range af {
		if f == "S" {
			seen++
		}
	}
	if len(af) != 2 || seen != 1 {
		t.Fatalf("Archive on server = %v", af)
	}
	got := files(t, archive)
	ok := 0
	for _, f := range got {
		if strings.Contains(f, "FMD5="+md5hex("Archive")) && oimapName.MatchString(f) {
			ok++
		}
	}
	if ok != 2 || len(got) != 3 {
		t.Fatalf("archive files = %v", got)
	}
	if r := total(s.mustRun(t)); r.Changed() {
		t.Fatalf("not converged: %+v", r)
	}
	if n := len(serverFlags(t, c, "Archive")); n != 2 {
		t.Fatalf("duplicates on server: %d", n)
	}
	c.Select("Archive", nil).Wait()
	msgs, _ := c.Fetch(imap.UIDSetNum(1), &imap.FetchOptions{InternalDate: true}).Collect() // draft: new/ scanned first
	if len(msgs) != 1 || msgs[0].InternalDate.Year() != 2006 {
		t.Fatalf("internal date = %+v", msgs)
	}
}

func TestUploadGuard(t *testing.T) {
	srv := testimap.Start(t)
	c := srv.Client()
	testimap.Append(t, c, "INBOX", testimap.Msg("x"))
	s := newSyncer(t, srv.Addr)
	s.Acct.PushNew = true
	s.mustRun(t)
	inbox := filepath.Join(s.Acct.Maildir, "INBOX")
	for i := 0; i < 60; i++ {
		os.WriteFile(filepath.Join(inbox, "cur", "1700000000."+strconv.Itoa(i)+".h,U=9,FMD5=wrong:2,S"), testimap.Msg("m"), 0o600)
	}
	res, _ := s.Run(context.Background(), nil)
	if res.Err() == nil || !strings.Contains(res.Err().Error(), "refusing to upload") {
		t.Fatalf("expected guard, got %v", res.Err())
	}
	if n := len(serverFlags(t, c, "INBOX")); n != 1 {
		t.Fatalf("server got uploads: %d", n)
	}
}
