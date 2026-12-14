package archive

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/drselump14/mailsync/internal/testimap"
)

// Archived, synced, put back, synced: in the server's INBOX again, once.
func TestRestore(t *testing.T) {
	for _, gmail := range []bool{false, true} {
		name := map[bool]string{false: "Archive", true: "All Mail"}[gmail]
		t.Run(name, func(t *testing.T) {
			srv := testimap.Start(t, name)
			c := srv.Client()
			m := testimap.Msg("put me back")
			testimap.Append(t, c, "INBOX", m)
			testimap.Append(t, c, name, testimap.Msg("other"))
			if gmail {
				testimap.Append(t, c, name, m)
			}
			cfg, s := cfgFor(t, srv.Addr, gmail)
			if gmail {
				cfg.Accounts[0].Host = "imap.gmail.com"
			}
			sync := func() {
				t.Helper()
				if _, err := s.Run(context.Background(), nil); err != nil {
					t.Fatal(err)
				}
			}
			sync()
			id, at := msgIDOf(t, m), time.Now()
			if _, err := Archive(cfg, id); err != nil {
				t.Fatal(err)
			}
			sync()
			a := &cfg.Accounts[0]
			res, err := Restore(cfg, a, id, at, nil)
			if gmail { // All Mail can be huge: only where the index says, or new
				dir := filepath.Join(a.Maildir, name)
				var known []string
				for _, sub := range []string{"cur", "new"} {
					fs, _ := filepath.Glob(filepath.Join(dir, sub, "*"))
					known = append(known, fs...)
				}
				if err != nil {
					res, err = Restore(cfg, a, id, at, known)
				}
			}
			if err != nil || res.Account != "t" {
				t.Fatal(res, err)
			}
			sync()
			sync()
			want := map[string]uint32{"INBOX": 1, name: 1}
			if gmail {
				want[name] = 2
			}
			for mbox, n := range want {
				st, err := c.Status(mbox, &imap.StatusOptions{NumMessages: true}).Wait()
				if err != nil || *st.NumMessages != n || count(filepath.Join(a.Maildir, mbox)) != int(n) {
					t.Fatalf("%s: server %d, local %d, want %d (%v)", mbox, *st.NumMessages, count(filepath.Join(a.Maildir, mbox)), n, err)
				}
			}
			if _, err := Restore(cfg, a, "<none@x>", at, nil); !errors.Is(err, ErrNotFound) {
				t.Fatal(err)
			}
		})
	}
}
