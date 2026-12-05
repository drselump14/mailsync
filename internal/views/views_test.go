package views

import (
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/newsletter"
)

type fx struct {
	t        *testing.T
	root     string
	cfg      *config.Config
	archived []string
	changed  map[string][]string
}

func setup(t *testing.T) *fx {
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: filepath.Join(root, "state")}, Accounts: []config.Account{
		{Name: "g", Host: "imap.gmail.com", Maildir: filepath.Join(root, "g"), OfflineimapAccount: "g", Sep: ".",
			PushDeletes: true, ArchiveFolder: "[Gmail]/All Mail",
			NameTrans: map[string]string{"[Gmail]/Starred": "flagged", "[Gmail]/Sent Mail": "sent", "[Gmail]/All Mail": "archive"}},
		{Name: "o", Host: "imap.example.com", Maildir: filepath.Join(root, "o"), OfflineimapAccount: "o", Sep: ".",
			PushDeletes: true, PushNew: true, ArchiveFolder: "Archive"},
	}}
	return &fx{t: t, root: root, cfg: cfg, changed: map[string][]string{}}
}

func (f *fx) put(acct, folder, name string) string {
	for _, s := range []string{"cur", "new", "tmp"} {
		os.MkdirAll(filepath.Join(f.root, acct, folder, s), 0o700)
	}
	p := filepath.Join(f.root, acct, folder, "cur", name)
	if err := os.WriteFile(p, []byte("Subject: "+name+"\n\nx\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *fx) engine() *Engine {
	return &Engine{
		Cfg: f.cfg, Root: filepath.Join(f.root, "views"), StatePath: filepath.Join(f.root, "state", "views.json"),
		Log: slog.New(slog.DiscardHandler),
		Archive: func(a *config.Account, path string) error {
			f.archived = append(f.archived, a.Name+":"+filepath.Base(path))
			return os.Remove(path) // Gmail: drop the INBOX copy
		},
		Changed: func(acct string, folders []string) { f.changed[acct] = append(f.changed[acct], folders...) },
	}
}

func (f *fx) run(e *Engine) Stats {
	st, err := e.Reconcile()
	if err != nil {
		f.t.Fatal(err)
	}
	return st
}

// names in a view: "<message>:<flags>" sorted.
func (f *fx) view(k Kind) string {
	var out []string
	for _, v := range scanMaildir(Dir(filepath.Join(f.root, "views"), k)) {
		base := filepath.Base(v.path)
		msg, _, _ := strings.Cut(base, ",")
		out = append(out, msg+":"+v.flags)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func (f *fx) find(acct, folder, prefix string) string {
	for _, sub := range []string{"cur", "new"} {
		ents, _ := os.ReadDir(filepath.Join(f.root, acct, folder, sub))
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), prefix) {
				return filepath.Join(f.root, acct, folder, sub, e.Name())
			}
		}
	}
	return ""
}

func (f *fx) viewFile(k Kind, prefix string) string {
	for _, v := range scanMaildir(Dir(filepath.Join(f.root, "views"), k)) {
		if strings.HasPrefix(filepath.Base(v.path), prefix) {
			return v.path
		}
	}
	f.t.Fatalf("%s not in %s", prefix, k)
	return ""
}

func TestViews(t *testing.T) {
	f := setup(t)
	f.put("g", "INBOX", "a,U=1:2,")
	f.put("g", "INBOX", "b,U=2:2,S")
	f.put("g", "flagged", "c,U=3:2,FS")
	f.put("g", "sent", "d,U=4:2,S")
	f.put("g", "archive", "x,U=9:2,S")
	f.put("o", "INBOX", "e,U=5:2,F")
	f.put("o", "Sent Messages", "s,U=6:2,S")
	f.put("o", "Archive", "z,U=7:2,S")
	e := f.engine()
	f.run(e)
	for k, want := range map[Kind]string{Inbox: "a: b:S e:F", Unread: "a: e:F", Flagged: "c:FS e:F", Sent: "d:S s:S"} {
		if got := f.view(k); got != want {
			t.Fatalf("%s = %q want %q", k, got, want)
		}
	}
	if a, b := mustIno(t, f.find("g", "INBOX", "a")), mustIno(t, f.viewFile(Inbox, "a")); a != b {
		t.Fatal("view entry is not a hard link")
	}

	// Read "a" in @Unread (client renames the link, adding S).
	v := f.viewFile(Unread, "a")
	os.Rename(v, strings.Replace(v, ":2,", ":2,S", 1))
	st := f.run(e)
	if src := f.find("g", "INBOX", "a"); !strings.HasSuffix(src, ":2,S") {
		t.Fatalf("source not marked read: %s", src)
	}
	if f.view(Unread) != "e:F" || f.view(Inbox) != "a:S b:S e:F" || st.FlagsToSource != 1 {
		t.Fatalf("after read: unread=%q inbox=%q %+v", f.view(Unread), f.view(Inbox), st)
	}
	if strings.Join(f.changed["g"], ",") != "INBOX" {
		t.Fatalf("changed = %v", f.changed)
	}

	// Sync changed a source's flags (and renamed it): the view follows.
	b := f.find("g", "INBOX", "b")
	os.Rename(b, strings.Replace(b, ":2,S", ":2,FS", 1))
	f.run(e)
	if f.view(Inbox) != "a:S b:FS e:F" {
		t.Fatalf("source flag change: %q", f.view(Inbox))
	}

	// Delete "e" in @Inbox -> archive (not re-linked).
	os.Remove(f.viewFile(Inbox, "e"))
	f.run(e)
	if strings.Join(f.archived, ",") != "o:e,U=5:2,F" || f.view(Inbox) != "a:S b:FS" || f.view(Unread) != "" {
		t.Fatalf("archive by delete: archived=%v inbox=%q unread=%q", f.archived, f.view(Inbox), f.view(Unread))
	}

	// Trash flag (T) on "b" in @Inbox -> archive too.
	vb := f.viewFile(Inbox, "b")
	os.Rename(vb, strings.Replace(vb, ":2,FS", ":2,FST", 1))
	f.run(e)
	if len(f.archived) != 2 || f.view(Inbox) != "a:S" {
		t.Fatalf("trash: %v %q", f.archived, f.view(Inbox))
	}

	// Delete "c" in @Flagged -> unflag the source, it leaves the view.
	os.Remove(f.viewFile(Flagged, "c"))
	f.run(e)
	if src := f.find("g", "flagged", "c"); !strings.HasSuffix(src, ":2,S") || f.view(Flagged) != "" {
		t.Fatalf("unflag: %s %q", src, f.view(Flagged))
	}

	// Delete in @Sent: comes back, source untouched.
	os.Remove(f.viewFile(Sent, "d"))
	f.run(e)
	if f.view(Sent) != "d:S s:S" || f.find("g", "sent", "d") == "" {
		t.Fatalf("sent delete: %q", f.view(Sent))
	}

	// New mail arrives -> linked; state persists across restarts.
	f.put("o", "INBOX", "n,U=8:2,")
	e2 := f.engine()
	st = f.run(e2)
	if f.view(Unread) != "n:" || st.Linked != 2 { // n into Inbox + Unread (d was re-linked in the delete pass)
		t.Fatalf("new mail: %q %+v", f.view(Unread), st)
	}
	if st := f.run(f.engine()); st.Any() {
		t.Fatalf("not converged: %+v", st)
	}
}

func mustIno(t *testing.T, p string) uint64 {
	i, ok := inode(p)
	if !ok {
		t.Fatalf("no inode for %s", p)
	}
	return i
}

func TestAllMail(t *testing.T) {
	f := setup(t)
	f.put("g", "INBOX", "a,U=1:2,")
	f.put("g", "archive", "x,U=9:2,S")
	f.put("g", "sent", "d,U=4:2,S") // Gmail: also in All Mail, not added twice
	f.put("o", "INBOX", "e,U=5:2,")
	f.put("o", "Sent Messages", "s,U=6:2,S")
	f.put("o", "Archive", "z,U=7:2,S")
	e := f.engine()
	f.run(e)
	if got := f.view(AllMail); got != "" {
		t.Fatalf("@All without all_mail: %q", got)
	}
	if _, err := os.Stat(Dir(e.Root, AllMail)); err == nil {
		t.Fatal("@All created without all_mail")
	}

	f.cfg.Views.AllMail = true
	f.run(e)
	if got := f.view(AllMail); got != "e: s:S x:S z:S" {
		t.Fatalf("@All = %q", got)
	}

	// Read in @All reaches the source; delete there comes back.
	v := f.viewFile(AllMail, "e")
	os.Rename(v, strings.Replace(v, ":2,", ":2,S", 1))
	f.run(e)
	if src := f.find("o", "INBOX", "e"); !strings.HasSuffix(src, ":2,S") || f.view(Inbox) != "a: e:S" {
		t.Fatalf("read in @All: %s inbox=%q", src, f.view(Inbox))
	}
	os.Remove(f.viewFile(AllMail, "z"))
	f.run(e)
	if f.view(AllMail) != "e:S s:S x:S z:S" || len(f.archived) != 0 {
		t.Fatalf("delete in @All: %q archived=%v", f.view(AllMail), f.archived)
	}
	if st := f.run(f.engine()); st.Any() {
		t.Fatalf("not converged: %+v", st)
	}
}

func TestStateSavedOnlyOnChange(t *testing.T) {
	f := setup(t)
	f.put("g", "INBOX", "a,U=1:2,")
	e := f.engine()
	f.run(e)
	fi, err := os.Stat(e.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	os.Chtimes(e.StatePath, fi.ModTime().Add(-time.Hour), fi.ModTime().Add(-time.Hour))
	f.run(e)
	if fi2, _ := os.Stat(e.StatePath); !fi2.ModTime().Before(fi.ModTime()) {
		t.Fatal("state rewritten with nothing changed")
	}
}

func TestAllMailMaxAge(t *testing.T) {
	f := setup(t)
	f.cfg.Views.AllMail = true
	f.cfg.Views.AllMailMaxAge = &config.Duration{Duration: 30 * 24 * time.Hour}
	f.put("g", "archive", "new,U=1:2,S")
	// Downloaded recently (new mtime) but sent long ago: the Date header counts.
	old := f.put("g", "archive", "sent2008,U=2:2,S")
	os.WriteFile(old, []byte("Date: Wed, 24 Sep 2008 21:30:35 +0900\nSubject: x\n\nx\n"), 0o600)
	// Old mtime: skipped without reading.
	stale := f.put("o", "Archive", "stale,U=3:2,S")
	long := time.Now().Add(-60 * 24 * time.Hour)
	os.Chtimes(stale, long, long)
	e := f.engine()
	f.run(e)
	if got := f.view(AllMail); got != "new:S" {
		t.Fatalf("@All = %q", got)
	}
	// Ages out: unlinked.
	n := f.find("g", "archive", "new")
	os.Chtimes(n, long, long)
	f.run(f.engine())
	if got := f.view(AllMail); got != "" {
		t.Fatalf("aged out: %q", got)
	}
}

func TestTriage(t *testing.T) {
	f := setup(t)
	f.cfg.Views.Triage = true
	write := func(name, head string) {
		p := f.put("o", "INBOX", name+",U=1:2,")
		os.WriteFile(p, []byte(head+"Subject: "+name+"\r\n\r\nhi\r\n"), 0o600)
	}
	write("person", "From: Aya <aya@corp.jp>\r\n")
	write("news", "From: News <news@shop.jp>\r\nList-Unsubscribe: <https://shop.jp/u>\r\n")
	e := f.engine()
	e.SendersPath = filepath.Join(f.root, "state", "senders.json")
	f.run(e)
	if got := f.view(ImportantK); got != "person:" {
		t.Fatalf("@Important = %q", got)
	}
	if got := f.view(BulkK); got != "news:" {
		t.Fatalf("@Bulk = %q", got)
	}
	// Reading in @Bulk reaches the source and stays in the view.
	v := f.viewFile(BulkK, "news")
	os.Rename(v, strings.TrimSuffix(v, ":2,")+":2,S")
	f.run(e)
	if src := f.find("o", "INBOX", "news"); !strings.HasSuffix(src, ":2,S") {
		t.Fatalf("source not read: %s", src)
	}
	// An override moves the sender (the file's mtime must change).
	time.Sleep(10 * time.Millisecond)
	if err := (newsletter.Senders{"news@shop.jp": newsletter.Important}).Save(e.SendersPath); err != nil {
		t.Fatal(err)
	}
	f.run(e)
	if got := f.view(ImportantK); got != "news:S person:" {
		t.Fatalf("after override @Important = %q", got)
	}
	if got := f.view(BulkK); got != "" {
		t.Fatalf("after override @Bulk = %q", got)
	}
	// Deleting in @Important archives.
	os.Remove(f.viewFile(ImportantK, "person"))
	f.run(e)
	if len(f.archived) != 1 || f.archived[0] != "o:person,U=1:2," {
		t.Fatalf("archived %v", f.archived)
	}
}
