package imapd_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/mail"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/syncer"
	"github.com/drselump14/mailsync/internal/testimap"
)

// box is a synced account with "one", "two" and "three" in INBOX.
type box struct {
	t *testing.T
	c *imapclient.Client
	s *syncer.Syncer
}

func (b *box) dir(folder string) string { return filepath.Join(b.s.Acct.Maildir, folder) }

func (b *box) run(only ...string) error {
	res, err := b.s.Run(context.Background(), only)
	if err == nil {
		err = res.Err()
	}
	return err
}

func (b *box) sync(only ...string) {
	b.t.Helper()
	if err := b.run(only...); err != nil {
		b.t.Fatal(err)
	}
}

func subjectOf(data []byte) string {
	m, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return "?"
	}
	return m.Header.Get("Subject")
}

// file finds the local file with that subject.
func (b *box) file(folder, subject string) string {
	b.t.Helper()
	for _, sub := range []string{"new", "cur"} {
		ents, _ := os.ReadDir(filepath.Join(b.dir(folder), sub))
		for _, e := range ents {
			p := filepath.Join(b.dir(folder), sub, e.Name())
			if data, _ := os.ReadFile(p); subjectOf(data) == subject {
				return p
			}
		}
	}
	b.t.Fatalf("no %q in %s", subject, folder)
	return ""
}

func (b *box) remove(folder, subject string) {
	b.t.Helper()
	if err := os.Remove(b.file(folder, subject)); err != nil {
		b.t.Fatal(err)
	}
}

func (b *box) move(from, subject, to string) {
	b.t.Helper()
	p := b.file(from, subject)
	if err := os.Rename(p, filepath.Join(b.dir(to), "cur", filepath.Base(p))); err != nil {
		b.t.Fatal(err)
	}
}

// server returns the subjects in a server folder, sorted, with flags.
func (b *box) server(folder string) string {
	b.t.Helper()
	if _, err := b.c.Select(folder, &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		b.t.Fatal(err)
	}
	section := &imap.FetchItemBodySection{Peek: true}
	msgs, err := b.c.Fetch(imap.UIDSet{{Start: 1, Stop: 0}}, &imap.FetchOptions{UID: true, Flags: true,
		BodySection: []*imap.FetchItemBodySection{section}}).Collect()
	if err != nil {
		b.t.Fatal(err)
	}
	var out []string
	for _, m := range msgs {
		s := subjectOf(m.FindBodySection(section))
		for _, f := range m.Flags {
			s += strings.ToLower(string(f))
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}

func (b *box) want(folder, subjects string) {
	b.t.Helper()
	if got := b.server(folder); got != subjects {
		b.t.Fatalf("%s on the server: %q, want %q", folder, got, subjects)
	}
}

// settled checks that another sync changes nothing.
func (b *box) settled() {
	b.t.Helper()
	b.sync() // downloads what was moved on the server
	res, err := b.s.Run(context.Background(), nil)
	if err != nil || res.Err() != nil || res.Changed() {
		b.t.Fatalf("not settled: %s %v %v", res.Summary(), err, res.Err())
	}
}

var (
	full    = imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapIMAP4rev2: {}}
	noMove  = imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapUIDPlus: {}}
	minimal = imap.CapSet{imap.CapIMAP4rev1: {}}
	usual   = []string{"Archive", "Work"}
)

func TestLocalRemovals(t *testing.T) {
	for name, tc := range map[string]struct {
		caps    imap.CapSet
		folders []string
		do      func(b *box)
	}{
		"the only copy is archived": {full, usual, func(b *box) {
			b.remove("INBOX", "two")
			b.sync()
			b.want("INBOX", "one,three")
			b.want("Archive", "two")
			b.settled()
		}},
		"the only copy is archived without MOVE": {noMove, usual, func(b *box) {
			b.remove("INBOX", "two")
			b.sync()
			b.want("INBOX", "one,three")
			b.want("Archive", "two")
			b.settled()
		}},
		"archiving uploads before it removes": {full, usual, func(b *box) {
			b.move("INBOX", "one", "Archive")
			b.sync("INBOX") // Archive is not synced: too early to remove it
			b.want("INBOX", "one,three,two")
			b.sync()
			b.want("INBOX", "three,two")
			b.want("Archive", "one")
			b.settled()
			b.want("Archive", "one")
		}},
		"a move to another folder leaves nothing in the archive": {noMove, usual, func(b *box) {
			b.move("INBOX", "one", "Work")
			b.sync()
			b.want("INBOX", "three,two")
			b.want("Work", "one")
			b.want("Archive", "")
			b.settled()
		}},
		"the archive keeps what is deleted locally, and gives back what is restored": {full, usual, func(b *box) {
			b.move("INBOX", "one", "Archive")
			b.move("INBOX", "two", "Archive")
			b.sync()
			b.want("Archive", "one,two")
			b.remove("Archive", "one")
			b.move("Archive", "two", "INBOX")
			b.sync()
			b.want("INBOX", "three,two")
			b.want("Archive", "one")
			b.settled()
			b.want("Archive", "one")
		}},
		"a message without Message-ID is archived": {noMove, usual, func(b *box) {
			testimap.Append(b.t, b.c, "INBOX", []byte("Subject: bare\r\n\r\nx\r\n"))
			b.sync()
			b.remove("INBOX", "bare")
			b.sync()
			b.want("Archive", "bare")
			b.want("INBOX", "one,three,two")
		}},
		"no archive folder: nothing is removed": {full, nil, func(b *box) {
			b.remove("INBOX", "one")
			if err := b.run(); err == nil || !strings.Contains(err.Error(), "no archive folder") {
				b.t.Fatal(err)
			}
			b.want("INBOX", "one,three,two")
		}},
		"no UIDPLUS: nothing is removed": {minimal, usual, func(b *box) {
			// Marked as deleted by another program.
			b.c.Select("INBOX", nil).Wait()
			b.c.Store(imap.UIDSetNum(3), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close()
			b.remove("INBOX", "one")
			if err := b.run(); err == nil || !strings.Contains(err.Error(), "UIDPLUS") {
				b.t.Fatal(err)
			}
			b.want("INBOX", `one,three\deleted,two`)
		}},
		"flags go both ways": {full, usual, func(b *box) {
			if _, err := maildir.RenameFlags(b.file("INBOX", "one"), "FS"); err != nil {
				b.t.Fatal(err)
			}
			b.sync()
			b.want("INBOX", `one\flagged\seen,three,two`)
			if _, err := maildir.RenameFlags(b.file("INBOX", "one"), "S"); err != nil {
				b.t.Fatal(err)
			}
			b.sync()
			b.want("INBOX", `one\seen,three,two`)
			b.settled()
		}},
		"uploads keep every byte": {full, usual, func(b *box) {
			data := append(testimap.Msg("big"), bytes.Repeat([]byte("{9}\r\n\x00\xff) * BYE\r\n"), 300_000)...)
			write(b.t, filepath.Join(b.dir("Work"), "new", "1.1.h:2,"), 0o600, string(data))
			b.sync()
			b.remove("Work", "big") // the copy that was uploaded ...
			b.sync()                // ... is archived and downloaded
			b.sync()
			got, err := os.ReadFile(b.file("Archive", "big"))
			if err != nil || !bytes.Equal(got, data) {
				b.t.Fatalf("%d bytes, want %d (%v)", len(got), len(data), err)
			}
		}},
	} {
		for _, backend := range []string{"go", "elixir"} {
			t.Run(name+"/"+backend, func(t *testing.T) {
				t.Parallel()
				srv := testimap.StartCaps(t, tc.caps, tc.folders...)
				c := srv.Client()
				for _, s := range []string{"one", "two", "three"} {
					testimap.Append(t, c, "INBOX", testimap.Msg(s))
				}
				cfg, dir := loadConfig(t, srv)
				if backend == "elixir" {
					startService(t, cfg, dir)
				}
				acct := cfg.Accounts[0]
				acct.IMAPBackend, acct.Maildir = backend, filepath.Join(dir, "mail")
				acct.PushFlags, acct.PushDeletes, acct.PushNew = true, true, true
				b := &box{t, c, &syncer.Syncer{Gen: cfg.General, Acct: acct,
					Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
				b.sync()
				tc.do(b)
			})
		}
	}
}

// go-imap's own fallback for MOVE loses the message here.
func TestFailedCopyKeepsTheMessage(t *testing.T) {
	srv := testimap.StartCaps(t, noMove)
	c := srv.Client()
	testimap.Append(t, c, "INBOX", testimap.Msg("one"))
	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	if err := syncer.MoveUIDs(c, []uint32{1}, "Nowhere"); err == nil {
		t.Fatal("moved to a folder that does not exist")
	}
	b := &box{t: t, c: c}
	b.want("INBOX", "one")
}
