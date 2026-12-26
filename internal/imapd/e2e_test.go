package imapd_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/imapd"
	"github.com/drselump14/mailsync/internal/layout"
	"github.com/drselump14/mailsync/internal/spam"
	"github.com/drselump14/mailsync/internal/syncer"
	"github.com/drselump14/mailsync/internal/testimap"
)

func TestNotRunning(t *testing.T) {
	defer imapd.SetStartWait(0)()
	err := imapd.Check(context.Background(), filepath.Join(t.TempDir(), "none.sock"), "a")
	if err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatal(err)
	}
}

// startService runs the real Elixir release for account "a" of cfg. Build it
// first (cd imapd && MIX_ENV=prod mix release) and set MAILSYNC_IMAPD_RELEASE
// to its bin/mailsync_imap.
func startService(t *testing.T, cfg *config.Config, dir string) (stop func()) {
	t.Helper()
	release := os.Getenv("MAILSYNC_IMAPD_RELEASE")
	if release == "" {
		t.Skip("MAILSYNC_IMAPD_RELEASE is not set")
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	bin := filepath.Join(dir, "mailsync")
	real := buildMailsync(t)
	write(t, bin, 0o700, fmt.Sprintf("#!/bin/sh\nexec %s -c %s \"$@\"\n", real, cfgPath))

	cmd := exec.Command(release, "start")
	cmd.Env = append(os.Environ(), "RELEASE_DISTRIBUTION=none", "MAILSYNC_BIN="+bin,
		"MAILSYNC_IMAP_ACCOUNTS=auto", "MAILSYNC_IMAP_MODE=sync",
		"MAILSYNC_IMAP_API=on", "MAILSYNC_IMAP_WRITES=on",
		"MAILSYNC_IMAP_LOG="+dir+"/watch.jsonl")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop = sync.OnceFunc(func() { cmd.Process.Kill(); cmd.Wait() })
	t.Cleanup(stop)

	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		err := imapd.Check(context.Background(), cfg.General.IMAPDSocket, "a")
		if err == nil {
			return stop
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
}

// loadConfig returns a config with account "a" on srv, and its directory.
func loadConfig(t *testing.T, srv *testimap.Server) (*config.Config, string) {
	t.Helper()
	// Short path: unix socket paths are limited to about 100 bytes.
	dir, err := os.MkdirTemp("/tmp", "msi")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	host, port, _ := net.SplitHostPort(srv.Addr)
	cfgPath := filepath.Join(dir, "config.yaml")
	write(t, cfgPath, 0o600, fmt.Sprintf(`general: {state_dir: %[1]s, maildir_root: %[1]s/mail, socket: %[1]s/ctl.sock, notify: false}
index: {enabled: false}
postsync: {notifier: none}
account:
  - {name: a, host: %[2]s, port: %[3]s, tls: none, user: %[4]s, auth: password, password_cmd: "echo %[5]s", imap_backend: elixir, idle: [INBOX], interval: 1h, push_flags: true, push_deletes: true, push_new: true}
`, dir, host, port, testimap.User, testimap.Pass))
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, dir
}

var build struct {
	sync.Once
	dir string
	err error
}

func TestMain(m *testing.M) {
	code := m.Run()
	os.RemoveAll(build.dir)
	os.Exit(code)
}

func buildMailsync(t *testing.T) string {
	t.Helper()
	build.Do(func() {
		if build.dir, build.err = os.MkdirTemp("", "mailsync-build"); build.err != nil {
			return
		}
		out, err := exec.Command("go", "build", "-o", build.dir+"/mailsync", "../../cmd/mailsync").CombinedOutput()
		if err != nil {
			build.err = fmt.Errorf("%v: %s", err, out)
		}
	})
	if build.err != nil {
		t.Fatal(build.err)
	}
	return build.dir + "/mailsync"
}

func TestSpamThroughService(t *testing.T) {
	srv := testimap.Start(t, "Junk")
	c := srv.Client()
	for _, s := range []string{"buy now", "buy more", "keep"} {
		testimap.Append(t, c, "INBOX", testimap.Msg(s))
	}
	cfg, dir := loadConfig(t, srv)
	startService(t, cfg, dir)
	ctx := context.Background()
	a := &cfg.Accounts[0]
	file := func(uid int) string {
		p := filepath.Join(dir, fmt.Sprintf("1_1.1.h,U=%d,FMD5=x:2,", uid))
		write(t, p, 0o600, "x")
		return p
	}
	for uid := 1; uid <= 2; uid++ { // the second one uses the warm connection
		p := file(uid)
		start := time.Now()
		folder, err := spam.Report(ctx, cfg, a, p)
		if err != nil || folder != "Junk" {
			t.Fatalf("uid %d: %q %v", uid, folder, err)
		}
		t.Logf("uid %d moved in %s", uid, time.Since(start))
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatal("local copy kept")
		}
	}

	// A renumbered INBOX: nothing moves and the local file stays.
	lay := cfg.General.Layout(a)
	if err := layout.WriteValidity(lay.RemoteValidityPath(lay.Resolve("INBOX", '/')), 99999); err != nil {
		t.Fatal(err)
	}
	p := file(3)
	if _, err := spam.Report(ctx, cfg, a, p); err == nil || !strings.Contains(err.Error(), "renumbered") {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
	for mb, want := range map[string]uint32{"INBOX": 1, "Junk": 2} {
		st, err := c.Status(mb, &imap.StatusOptions{NumMessages: true}).Wait()
		if err != nil || *st.NumMessages != want {
			t.Fatalf("%s: %v %v", mb, st, err)
		}
	}
}

// TestSyncThroughService syncs the same mailbox with go-imap and through the
// service, and compares the maildirs.
func TestSyncThroughService(t *testing.T) {
	srv := testimap.Start(t, "Work/日本語 & more", "Empty")
	c := srv.Client()
	for i := range 120 { // more than two batches
		flags := [][]imap.Flag{nil, {imap.FlagSeen}, {imap.FlagSeen, imap.FlagFlagged}}[i%3]
		testimap.Append(t, c, "INBOX", testimap.Msg(fmt.Sprint("mail ", i)), flags...)
	}
	big := append(testimap.Msg("big"), bytes.Repeat([]byte("0123456789 {5}\r\n) * OK\r\n"), 200_000)...)
	testimap.Append(t, c, "Work/日本語 & more", big)
	testimap.Append(t, c, "Work/日本語 & more", append(testimap.Msg("8bit"), 0xff, 0xfe, 0x80))
	cfg, dir := loadConfig(t, srv)
	startService(t, cfg, dir)

	run := func(backend string) map[string]string {
		t.Helper()
		gen, acct := cfg.General, cfg.Accounts[0]
		gen.StateDir = filepath.Join(dir, backend, "state")
		acct.Maildir, acct.IMAPBackend = filepath.Join(dir, backend, "mail"), backend
		acct.PushFlags, acct.PushDeletes, acct.PushNew = false, false, false
		s := &syncer.Syncer{Gen: gen, Acct: acct, Log: slog.New(slog.DiscardHandler)}
		start := time.Now()
		res, err := s.Run(context.Background(), nil)
		if err == nil {
			err = res.Err()
		}
		if err != nil {
			t.Fatalf("%s: %v", backend, err)
		}
		t.Logf("%-6s %s (%s)", backend, res.Summary(), time.Since(start).Round(time.Millisecond))
		return mails(t, acct.Maildir)
	}
	compare := func(want int) {
		t.Helper()
		g, e := run("go"), run("elixir")
		if len(g) != want || !maps.Equal(g, e) {
			t.Fatalf("want %d mails; go %d, elixir %d, equal %v", want, len(g), len(e), maps.Equal(g, e))
		}
	}
	compare(122)

	// Changes on the server: read, deleted, new.
	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct {
		set  imap.UIDSet
		flag imap.Flag
	}{{imap.UIDSetNum(1, 4), imap.FlagSeen}, {imap.UIDSetNum(2, 50, 51), imap.FlagDeleted}} {
		if err := c.Store(change.set, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{change.flag}}, nil).Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Expunge().Close(); err != nil {
		t.Fatal(err)
	}
	testimap.Append(t, c, "INBOX", testimap.Msg("new"))
	compare(120)
}

var fileRe = regexp.MustCompile(`(,U=\d+.*)$`)

// mails maps folder, UID, flags and time of each mail file to its hash.
func mails(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(root, filepath.Dir(p))
		out[fmt.Sprintf("%s %s %d", rel, fileRe.FindString(p), info.ModTime().Unix())] = fmt.Sprintf("%x", sha256.Sum256(b))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func write(t *testing.T, path string, mode os.FileMode, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}
