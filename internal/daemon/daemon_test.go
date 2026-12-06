package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/drselump14/mailsync/internal/ctl"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/testimap"
)

func count(dir string) int {
	n := 0
	for _, sub := range []string{"new", "cur"} {
		ents, _ := os.ReadDir(filepath.Join(dir, sub))
		n += len(ents)
	}
	return n
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func init() {
	indexStartDelay = 200 * time.Millisecond
	summarizeDelay, summarizeDebounce = time.Hour, time.Hour // no local model in tests
}

func TestDaemonIdleAndCtl(t *testing.T) {
	srv := testimap.Start(t, "Other")
	c := srv.Client()
	testimap.Append(t, c, "INBOX", testimap.Msg("first"))

	host, port, _ := net.SplitHostPort(srv.Addr)
	nmLog := filepath.Join(t.TempDir(), "notmuch.log")
	nmCmd := filepath.Join(t.TempDir(), "notmuch")
	os.WriteFile(nmCmd, []byte("#!/bin/sh\necho \"$*|$MAILSYNC_ACCOUNTS|$MAILSYNC_NEW\" >> "+nmLog+"\n"), 0o755)
	// Fake notifier: never pop real notifications from tests.
	tnLog := filepath.Join(t.TempDir(), "notify.log")
	tnCmd := filepath.Join(t.TempDir(), "tn")
	os.WriteFile(tnCmd, []byte("#!/bin/sh\nprintf '%s|' \"$@\" >> "+tnLog+"\necho >> "+tnLog+"\n"), 0o755)
	// Unix socket paths are length-limited on macOS; keep it short.
	dir, err := os.MkdirTemp("/tmp", "ms")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	cfgPath := filepath.Join(dir, "config.toml")
	cfg := fmt.Sprintf(`
[general]
maildir_root = %q
state_dir = %q
socket = %q

[index]
path = %q

[notmuch]
enabled = true
cmd = %q
debounce = "300ms"

[postsync]
notifier = %q
sound = "none"

[[account]]
name = "t"
host = %q
port = %s
tls = "none"
user = %q
auth = "password"
password_cmd = "echo %s"
interval = "1h"
idle = ["INBOX"]
`, filepath.Join(dir, "Mail"), filepath.Join(dir, "state"), sock, filepath.Join(dir, "index.db"), nmCmd, tnCmd, host, port, testimap.User, testimap.Pass)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- New(cfgPath, slog.New(slog.DiscardHandler)).Run(ctx) }()
	defer func() { cancel(); <-done }()

	inbox := filepath.Join(dir, "Mail", "t", "INBOX")
	other := filepath.Join(dir, "Mail", "t", "Other")
	waitFor(t, "initial sync", func() bool { return count(inbox) == 1 })
	nmCalls := func() []string {
		b, _ := os.ReadFile(nmLog)
		var out []string // only `notmuch new` runs (startup check also calls `config get`)
		for _, l := range strings.Fields(strings.ReplaceAll(strings.TrimSpace(string(b)), " ", "_")) {
			if strings.HasPrefix(l, "new_") {
				out = append(out, l)
			}
		}
		return out
	}
	waitFor(t, "notmuch after initial sync", func() bool { return len(nmCalls()) == 1 })

	// The daemon builds the search index in the background.
	waitFor(t, "search index", func() bool {
		x, err := index.Open(filepath.Join(dir, "index.db"))
		if err != nil {
			return false
		}
		defer x.Close()
		rs, _ := x.Search(context.Background(), "subject:first", 0)
		return len(rs) == 1
	})
	if c := nmCalls()[0]; c != "new_--quiet|t|1" {
		t.Fatalf("notmuch call = %q", c)
	}

	// IDLE push: new INBOX mail arrives without any ctl command.
	time.Sleep(500 * time.Millisecond) // let the watcher enter IDLE
	pushed := testimap.Msg("pushed")
	testimap.Append(t, c, "INBOX", pushed)
	waitFor(t, "idle-triggered sync", func() bool { return count(inbox) == 2 })
	waitFor(t, "notmuch after idle sync", func() bool { return len(nmCalls()) == 2 })
	waitFor(t, "new-mail notification", func() bool {
		b, _ := os.ReadFile(tnLog)
		return strings.Contains(string(b), "-title|a@example.com · t|-message|body of pushed|-subtitle|pushed|-group|mailsync-t|")
	})
	if b, _ := os.ReadFile(tnLog); strings.Count(string(b), "-title|") != 2 { // initial "first" + "pushed"
		t.Fatalf("notifications:\n%s", b)
	}

	// Archive + restore: the same message leaves INBOX and comes back under a
	// new UID. It is downloaded again but must not notify again.
	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	if err := c.Store(imap.UIDSetNum(2), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Expunge().Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "expunge mirrored", func() bool { return count(inbox) == 1 })
	testimap.Append(t, c, "INBOX", pushed)
	waitFor(t, "restored message re-downloaded", func() bool { return count(inbox) == 2 })
	waitFor(t, "postsync after restore", func() bool { return len(nmCalls()) >= 4 })
	time.Sleep(500 * time.Millisecond) // notify runs after notmuch in the same pipeline
	if b, _ := os.ReadFile(tnLog); strings.Count(string(b), "-title|") != 2 {
		t.Fatalf("restored message notified again:\n%s", b)
	}

	// Event log over ctl.
	ev, err := ctl.Call(sock, ctl.Request{Cmd: "events"}, time.Second)
	if err != nil || !ev.OK || len(ev.Events) == 0 {
		t.Fatalf("events: %v %+v", err, ev)
	}
	var sawSync bool
	for _, e := range ev.Events {
		if e.Account == "t" && strings.HasPrefix(e.Msg, "sync ok") {
			sawSync = true
		}
	}
	if !sawSync {
		t.Fatalf("no 'sync ok' event for t: %+v", ev.Events)
	}
	last := ev.Events[len(ev.Events)-1].Seq
	if ev2, _ := ctl.Call(sock, ctl.Request{Cmd: "events", Since: last}, time.Second); len(ev2.Events) != 0 {
		t.Fatalf("since filter: %+v", ev2.Events)
	}

	// Non-idled folder only updates via ctl.
	testimap.Append(t, c, "Other", testimap.Msg("other"))
	resp, err := ctl.Call(sock, ctl.Request{Cmd: "sync", Target: "t/Other", Wait: true}, 10*time.Second)
	if err != nil || !resp.OK {
		t.Fatalf("ctl sync: %v %+v", err, resp)
	}
	if count(other) != 1 {
		t.Fatalf("Other = %d", count(other))
	}

	// Pause blocks sync; resume allows it.
	if r, _ := ctl.Call(sock, ctl.Request{Cmd: "pause", Target: "t"}, time.Second); !r.OK {
		t.Fatal(r.Error)
	}
	r, _ := ctl.Call(sock, ctl.Request{Cmd: "sync", Target: "t", Wait: true}, 10*time.Second)
	if r.OK {
		t.Fatal("sync while paused should fail")
	}
	st, _ := ctl.Call(sock, ctl.Request{Cmd: "status"}, time.Second)
	if len(st.Status) != 1 || st.Status[0].State != "paused" {
		t.Fatalf("status = %+v", st.Status)
	}
	ctl.Call(sock, ctl.Request{Cmd: "resume", Target: "t"}, time.Second)

	// Reload keeps working.
	if r, err := ctl.Call(sock, ctl.Request{Cmd: "reload"}, 10*time.Second); err != nil || !r.OK {
		t.Fatalf("reload: %v %+v", err, r)
	}
	testimap.Append(t, c, "INBOX", testimap.Msg("after-reload"))
	waitFor(t, "idle after reload", func() bool { return count(inbox) == 3 })

	if r, _ := ctl.Call(sock, ctl.Request{Cmd: "sync", Target: "nope"}, time.Second); r.OK {
		t.Fatal("unknown account should fail")
	}
}
