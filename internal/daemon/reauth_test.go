package daemon

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drselump14/mailsync/internal/auth"
	"github.com/drselump14/mailsync/internal/ctl"
	"github.com/drselump14/mailsync/internal/testimap"
)

func TestAutoReauth(t *testing.T) {
	srv := testimap.Start(t)
	host, port, _ := net.SplitHostPort(srv.Addr)
	t.Setenv("XDG_STATE_HOME", t.TempDir()) // empty oama store: "not authorized"
	dir, _ := os.MkdirTemp("/tmp", "ms")
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	cfg := fmt.Sprintf(`
general:
  maildir_root: %s
  state_dir: %s
  socket: %s
  notify: false
postsync:
  notify: false
index:
  enabled: false
oauth:
  encryption: {tag: GPG, contents: FAKEKEY}
  services:
    google: {client_id: cid, client_secret: sec}
account:
  - name: g
    host: %s
    port: %s
    tls: none
    user: me@example.com
    auth: oauth2
    oama_service: google
    interval: 1h
`, filepath.Join(dir, "Mail"), filepath.Join(dir, "state"), sock, host, port)
	cfgPath := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfgPath, []byte(cfg), 0o600)

	var calls atomic.Int32
	authorized := make(chan struct{}, 4)
	authorizeFunc = func(ctx context.Context, p *auth.Provider, out io.Writer) error {
		calls.Add(1)
		fmt.Fprintln(out, "Visit http://localhost:1234/start in your browser ...")
		authorized <- struct{}{}
		return nil // pretend the user approved (no token is stored, so login still fails)
	}
	defer func() {
		authorizeFunc = func(ctx context.Context, p *auth.Provider, out io.Writer) error { return p.Authorize(ctx, out) }
	}()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- New(cfgPath, slog.New(slog.DiscardHandler)).Run(ctx) }()
	defer func() { cancel(); <-done }()

	select {
	case <-authorized:
	case <-time.After(10 * time.Second):
		t.Fatal("authorization was not started")
	}
	// Success triggers a sync; it fails again, but the cooldown (30m) must
	// prevent opening the browser again.
	ctl.Call(sock, ctl.Request{Cmd: "sync", Target: "g", Wait: true}, 10*time.Second)
	ctl.Call(sock, ctl.Request{Cmd: "sync", Target: "g", Wait: true}, 10*time.Second)
	if n := calls.Load(); n != 1 {
		t.Fatalf("authorize called %d times, want 1 (cooldown)", n)
	}
	st, _ := ctl.Call(sock, ctl.Request{Cmd: "status"}, time.Second)
	if st.Status[0].State != "needs-reauth" {
		t.Fatalf("state = %q", st.Status[0].State)
	}
	ev, _ := ctl.Call(sock, ctl.Request{Cmd: "events"}, time.Second)
	var sawStart, sawVisit bool
	for _, e := range ev.Events {
		sawStart = sawStart || e.Msg == "OAuth grant revoked or missing; starting browser re-authorization  timeout=10m"
		sawVisit = sawVisit || e.Msg == "reauth: Visit http://localhost:1234/start in your browser ..."
	}
	if !sawStart || !sawVisit {
		t.Fatalf("events missing reauth lines: %+v", ev.Events)
	}
}
