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
	"github.com/drselump14/mailsync/internal/testimap"
)

func TestArchiveByNotmuchTag(t *testing.T) {
	tagWatchEvery = 200 * time.Millisecond
	defer func() { tagWatchEvery = 3 * time.Second }()

	srv := testimap.Start(t, "Archive")
	c := srv.Client()
	testimap.Append(t, c, "INBOX", testimap.Msg("archive me"))
	testimap.Append(t, c, "INBOX", testimap.Msg("keep me"))
	host, port, _ := net.SplitHostPort(srv.Addr)
	dir, _ := os.MkdirTemp("/tmp", "ms")
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock, flag, nmLog := filepath.Join(dir, "s"), filepath.Join(dir, "tagged"), filepath.Join(dir, "nm.log")
	nm := filepath.Join(dir, "notmuch")
	// Fake notmuch: `search` returns the files listed in $flag (once).
	os.WriteFile(nm, []byte(fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %s\nif [ \"$1\" = search ] && [ -f %s ]; then cat %s; rm -f %s; fi\n",
		nmLog, flag, flag, flag)), 0o755)
	cfg := fmt.Sprintf(`
general: {maildir_root: %s, state_dir: %s, socket: %s, notify: false}
notmuch: {enabled: true, cmd: %s, archive_tag: archive, debounce: 100ms}
postsync: {notify: false}
index: {enabled: false}
account:
  - name: t
    host: %s
    port: %s
    tls: none
    user: %s
    auth: password
    password_cmd: echo %s
    interval: 1h
    push_flags: true
    push_deletes: true
    push_new: true
    archive_folder: Archive
`, filepath.Join(dir, "Mail"), filepath.Join(dir, "state"), sock, nm, host, port, testimap.User, testimap.Pass)
	cfgPath := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfgPath, []byte(cfg), 0o600)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- New(cfgPath, slog.New(slog.DiscardHandler)).Run(ctx) }()
	defer func() { cancel(); <-done }()

	inbox := filepath.Join(dir, "Mail", "t", "INBOX")
	waitFor(t, "initial sync", func() bool { return count(inbox) == 2 })

	// Reload must not deadlock with the watcher running.
	if r, err := ctl.Call(sock, ctl.Request{Cmd: "reload"}, 5*time.Second); err != nil || !r.OK {
		t.Fatalf("reload: %v %+v", err, r)
	}

	// "User pressed e": notmuch now reports this INBOX file as tagged archive.
	var target string
	for _, sub := range []string{"new", "cur"} {
		ents, _ := os.ReadDir(filepath.Join(inbox, sub))
		for _, e := range ents {
			b, _ := os.ReadFile(filepath.Join(inbox, sub, e.Name()))
			if strings.Contains(string(b), "archive me") {
				target = filepath.Join(inbox, sub, e.Name())
			}
		}
	}
	if target == "" {
		t.Fatal("test message not found locally")
	}
	os.WriteFile(flag, []byte(target+"\n"), 0o600)

	status := func(mbox string) uint32 {
		st, err := c.Status(mbox, &imap.StatusOptions{NumMessages: true}).Wait()
		if err != nil {
			return 999
		}
		return *st.NumMessages
	}
	waitFor(t, "server INBOX=1, Archive=1", func() bool { return status("INBOX") == 1 && status("Archive") == 1 })
	if count(inbox) != 1 {
		t.Fatalf("local INBOX = %d", count(inbox))
	}
	b, _ := os.ReadFile(nmLog)
	if !strings.Contains(string(b), "search --output=files --exclude=false tag:archive and path:/INBOX/") ||
		!strings.Contains(string(b), "new --quiet") {
		t.Fatalf("notmuch calls:\n%s", b)
	}
}
