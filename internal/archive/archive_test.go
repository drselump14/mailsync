package archive

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/syncer"
	"github.com/drselump14/mailsync/internal/testimap"
)

func TestMessageIDs(t *testing.T) {
	one := "Message-ID: <a@x>\r\nSubject: s\r\n\r\nbody\r\n"
	if ids := MessageIDs(strings.NewReader(one)); len(ids) != 1 || ids[0] != "<a@x>" {
		t.Fatal(ids)
	}
	mbox := "From a@x Mon Jan  1 00:00:00 2026\nMessage-Id: <1@x>\n\nb1\n\nFrom b@x Mon Jan  1 00:00:00 2026\nMessage-ID: <2@x>\n\nb2\n"
	if ids := MessageIDs(strings.NewReader(mbox)); strings.Join(ids, " ") != "<1@x> <2@x>" {
		t.Fatal(ids)
	}
	if ids := MessageIDs(strings.NewReader("no headers here")); len(ids) != 0 {
		t.Fatal(ids)
	}
}

func cfgFor(t *testing.T, addr string, gmail bool) (*config.Config, *syncer.Syncer) {
	host, port, _ := net.SplitHostPort(addr)
	p, _ := strconv.Atoi(port)
	dir := t.TempDir()
	a := config.Account{Name: "t", Host: host, Port: p, TLS: "none", User: testimap.User, Auth: "password",
		PasswordCmd: "echo " + testimap.Pass, Interval: config.Duration{Duration: time.Hour},
		Maildir: filepath.Join(dir, "Mail"), OfflineimapAccount: "t", LocalRepository: "t-Local",
		RemoteRepository: "t-Remote", Sep: ".", PushFlags: true, PushDeletes: true, PushNew: true, ArchiveFolder: "Archive"}
	if gmail {
		a.ArchiveFolder = "All Mail"
	}
	cfg := &config.Config{General: config.General{StateDir: filepath.Join(dir, "meta")}, Accounts: []config.Account{a}}
	return cfg, &syncer.Syncer{Gen: cfg.General, Acct: a, Log: slog.New(slog.DiscardHandler)}
}

func count(dir string) int {
	n := 0
	for _, s := range []string{"new", "cur"} {
		e, _ := os.ReadDir(filepath.Join(dir, s))
		n += len(e)
	}
	return n
}

func msgIDOf(t *testing.T, raw []byte) string {
	return headerID(strings.NewReader(string(raw)))
}

func TestArchiveMovesOnGenericServer(t *testing.T) {
	srv := testimap.Start(t, "Archive")
	c := srv.Client()
	m := testimap.Msg("archive me")
	testimap.Append(t, c, "INBOX", m)
	testimap.Append(t, c, "INBOX", testimap.Msg("stay"))
	cfg, s := cfgFor(t, srv.Addr, false)
	ctx := context.Background()
	if _, err := s.Run(ctx, nil); err != nil {
		t.Fatal(err)
	}
	res, err := Archive(cfg, msgIDOf(t, m))
	if err != nil || len(res) != 1 || !strings.HasPrefix(res[0].Action, "moved to Archive") {
		t.Fatalf("%v %+v", err, res)
	}
	inbox, arch := filepath.Join(cfg.Accounts[0].Maildir, "INBOX"), filepath.Join(cfg.Accounts[0].Maildir, "Archive")
	if count(inbox) != 1 || count(arch) != 1 {
		t.Fatalf("local inbox=%d archive=%d", count(inbox), count(arch))
	}
	if _, err := s.Run(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for mbox, want := range map[string]uint32{"INBOX": 1, "Archive": 1} {
		st, err := c.Status(mbox, &imap.StatusOptions{NumMessages: true}).Wait()
		if err != nil || *st.NumMessages != want {
			t.Fatalf("server %s = %v (%v)", mbox, *st.NumMessages, err)
		}
	}
	res2, _ := s.Run(ctx, nil)
	for _, f := range res2.Folders {
		if f.Changed() || f.LocalOnly != 0 {
			t.Fatalf("not converged: %+v", f)
		}
	}
	if _, err := Archive(cfg, msgIDOf(t, m)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second archive: %v", err)
	}
}

func TestArchiveGmailDropsInboxCopy(t *testing.T) {
	srv := testimap.Start(t, "All Mail")
	c := srv.Client()
	m := testimap.Msg("gmail archive")
	testimap.Append(t, c, "INBOX", m)
	testimap.Append(t, c, "All Mail", m) // Gmail: every INBOX message is also in All Mail
	cfg, s := cfgFor(t, srv.Addr, true)
	// Archive sees a Gmail account; the syncer keeps its own copy pointing
	// at the test server.
	cfg.Accounts[0].Host = "imap.gmail.com"
	if _, err := s.Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	res, err := Archive(cfg, msgIDOf(t, m))
	if err != nil || len(res) != 1 || !strings.Contains(res[0].Action, "removed from INBOX") || len(res[0].Folders) != 2 {
		t.Fatalf("%v %+v", err, res)
	}
	all := filepath.Join(cfg.Accounts[0].Maildir, "All Mail")
	if count(filepath.Join(cfg.Accounts[0].Maildir, "INBOX")) != 0 || count(all) != 1 {
		t.Fatal("expected INBOX copy removed, All Mail copy kept")
	}
	if _, err := s.Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	st, _ := c.Status("INBOX", &imap.StatusOptions{NumMessages: true}).Wait()
	if *st.NumMessages != 0 {
		t.Fatalf("server INBOX still has %d", *st.NumMessages)
	}
}

func TestArchiveNeedsPushOptions(t *testing.T) {
	srv := testimap.Start(t, "Archive")
	c := srv.Client()
	m := testimap.Msg("x")
	testimap.Append(t, c, "INBOX", m)
	cfg, s := cfgFor(t, srv.Addr, false)
	s.Run(context.Background(), nil)
	cfg.Accounts[0].PushNew = false
	if _, err := Archive(cfg, msgIDOf(t, m)); err == nil || !strings.Contains(err.Error(), "push_new") {
		t.Fatalf("want push_new error, got %v", err)
	}
	cfg.Accounts[0].PushDeletes = false
	if _, err := Archive(cfg, msgIDOf(t, m)); err == nil || !strings.Contains(err.Error(), "push_deletes") {
		t.Fatalf("want push_deletes error, got %v", err)
	}
	if count(filepath.Join(cfg.Accounts[0].Maildir, "INBOX")) != 1 {
		t.Fatal("file touched despite error")
	}
}
