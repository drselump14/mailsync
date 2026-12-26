// Package daemon runs per-account sync workers, IDLE watchers and the control
// socket.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/drselump14/mailsync/internal/auth"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/ctl"
	"github.com/drselump14/mailsync/internal/hooks"
	"github.com/drselump14/mailsync/internal/layout"
	"github.com/drselump14/mailsync/internal/syncer"
)

type Daemon struct {
	cfgPath string
	log     *slog.Logger
	events  *ring

	mu      sync.Mutex
	cfg     *config.Config
	workers map[string]*worker
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

func New(cfgPath string, log *slog.Logger) *Daemon {
	ev := &ring{max: 500}
	return &Daemon{cfgPath: cfgPath, events: ev, log: slog.New(&teeHandler{next: log.Handler(), ring: ev})}
}

// Run blocks until ctx is cancelled.
func (d *Daemon) Run(ctx context.Context) error {
	cfg, err := config.Load(d.cfgPath)
	if err != nil {
		return err
	}
	ln, err := listen(cfg.General.Socket)
	if err != nil {
		return err
	}
	defer os.Remove(cfg.General.Socket)
	context.AfterFunc(ctx, func() { ln.Close() })

	d.mu.Lock()
	d.start(ctx, cfg)
	d.mu.Unlock()
	d.log.Info("daemon started", "accounts", len(cfg.Accounts), "socket", cfg.General.Socket)
	if cfg.API.Listen != "" {
		d.startAPI(ctx, cfg)
	}

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			d.log.Error("accept", "err", err)
			continue
		}
		go d.handle(ctx, conn)
	}
	d.mu.Lock()
	d.stop()
	d.mu.Unlock()
	d.log.Info("daemon stopped")
	return nil
}

func listen(sock string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		return nil, err
	}
	if c, err := net.Dial("unix", sock); err == nil {
		c.Close()
		return nil, fmt.Errorf("daemon already running on %s", sock)
	}
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(sock, 0o600)
	return ln, nil
}

// start launches workers; caller holds d.mu.
func (d *Daemon) start(parent context.Context, cfg *config.Config) {
	ctx, cancel := context.WithCancel(parent)
	d.cfg, d.cancel = cfg, cancel
	d.workers = map[string]*worker{}

	nm := hooks.New(cfg.Notmuch, cfg.Postsync, cfg.General.StateDir, d.log.With("hook", "postsync"))
	if err := nm.SetRules(cfg); err != nil {
		d.log.Error("on_new_mail rules", "err", err)
	}
	if nm.Enabled() {
		maildirs := map[string]string{}
		for _, a := range cfg.Accounts {
			maildirs[a.Name] = a.Maildir
		}
		for _, w := range nm.Check(ctx, maildirs) {
			d.log.Warn("postsync: " + w)
		}
		d.wg.Add(1)
		go func() { defer d.wg.Done(); nm.Start(ctx) }()
	}

	var ix *indexer
	if cfg.Index.On() {
		ix = &indexer{cfg: cfg, d: d, trig: make(chan string, 16)}
		d.wg.Add(1)
		go func() { defer d.wg.Done(); ix.run(ctx) }()
	}

	var sz *summarizer
	if cfg.Summary.AutoOn() {
		sz = newSummarizer(cfg, d)
		d.wg.Add(1)
		go func() { defer d.wg.Done(); sz.run(ctx) }()
	}

	for _, a := range cfg.Accounts {
		w := &worker{
			ix:   ix,
			sum:  sz,
			gen:  cfg.General,
			acct: a,
			log:  d.log.With("account", a.Name),
			reqs: make(chan syncReq, 32),
			nm:   nm,
		}
		w.st = ctl.Status{Account: a.Name, State: "idle", Watching: a.Idle}
		d.workers[a.Name] = w
		d.wg.Add(1)
		go func() { defer d.wg.Done(); w.run(ctx) }()
		if a.IMAPBackend == "elixir" {
			continue // the service watches these, and asks for a sync over the ctl socket
		}
		for _, f := range a.Idle {
			d.wg.Add(1)
			go func() { defer d.wg.Done(); w.watch(ctx, f) }()
		}
	}
	snapshot := make(map[string]*worker, len(d.workers))
	for k, v := range d.workers {
		snapshot[k] = v
	}
	if cfg.Notmuch.Enabled && cfg.Notmuch.ArchiveTag != "" {
		d.wg.Add(1)
		go func() { defer d.wg.Done(); d.watchArchiveTag(ctx, cfg, snapshot, nm.NotmuchNow) }()
	}
	if cfg.Views.Enabled {
		d.wg.Add(1)
		go func() { defer d.wg.Done(); d.watchViews(ctx, cfg, snapshot) }()
	}
	if cfg.Todoist.Enabled {
		d.wg.Add(1)
		go func() { defer d.wg.Done(); d.watchTodoist(ctx, cfg, snapshot) }()
	}
}

// stop cancels workers and waits; caller holds d.mu.
func (d *Daemon) stop() {
	if d.cancel != nil {
		d.cancel()
	}
	d.wg.Wait()
}

func (d *Daemon) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var req ctl.Request
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	resp := d.dispatch(ctx, req)
	_ = json.NewEncoder(conn).Encode(resp)
}

func fail(err error) ctl.Response { return ctl.Response{Error: err.Error()} }

// targets resolves "", "acct" or "acct/folder".
func (d *Daemon) targets(target string) ([]*worker, []string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if target == "" {
		ws := make([]*worker, 0, len(d.workers))
		for _, a := range d.cfg.Accounts {
			ws = append(ws, d.workers[a.Name])
		}
		return ws, nil, nil
	}
	name, folder, _ := strings.Cut(target, "/")
	w, ok := d.workers[name]
	if !ok {
		return nil, nil, fmt.Errorf("unknown account %q", name)
	}
	if folder != "" {
		return []*worker{w}, []string{folder}, nil
	}
	return []*worker{w}, nil, nil
}

func (d *Daemon) dispatch(ctx context.Context, req ctl.Request) ctl.Response {
	switch req.Cmd {
	case "ping":
		return ctl.Response{OK: true, Msg: "pong"}

	case "events":
		return ctl.Response{OK: true, Events: d.events.since(req.Since)}

	case "status":
		ws, _, err := d.targets(req.Target)
		if err != nil {
			return fail(err)
		}
		var out []ctl.Status
		for _, w := range ws {
			out = append(out, w.status())
		}
		return ctl.Response{OK: true, Status: out}

	case "sync":
		ws, folders, err := d.targets(req.Target)
		if err != nil {
			return fail(err)
		}
		var dones []chan error
		for _, w := range ws {
			r := syncReq{folders: folders}
			if req.Wait {
				r.done = make(chan error, 1)
				dones = append(dones, r.done)
			}
			select {
			case w.reqs <- r:
			default:
				return fail(fmt.Errorf("%s: sync queue full", w.acct.Name))
			}
		}
		if !req.Wait {
			return ctl.Response{OK: true, Msg: fmt.Sprintf("sync queued for %d account(s)", len(ws))}
		}
		var errs []string
		for i, ch := range dones {
			select {
			case err := <-ch:
				if err != nil {
					errs = append(errs, ws[i].acct.Name+": "+err.Error())
				}
			case <-ctx.Done():
				return fail(ctx.Err())
			}
		}
		var res []ctl.Status
		for _, w := range ws {
			res = append(res, w.status())
		}
		if len(errs) > 0 {
			return ctl.Response{Error: strings.Join(errs, "; "), Status: res}
		}
		return ctl.Response{OK: true, Msg: "sync done", Status: res}

	case "pause", "resume":
		ws, _, err := d.targets(req.Target)
		if err != nil {
			return fail(err)
		}
		for _, w := range ws {
			w.setPaused(req.Cmd == "pause")
			if req.Cmd == "resume" {
				select {
				case w.reqs <- syncReq{}:
				default:
				}
			}
		}
		return ctl.Response{OK: true, Msg: fmt.Sprintf("%sd %d account(s)", req.Cmd, len(ws))}

	case "renew":
		ws, _, err := d.targets(req.Target)
		if err != nil {
			return fail(err)
		}
		var msgs []string
		for _, w := range ws {
			if w.acct.Auth != "oauth2" {
				continue
			}
			p := &auth.Provider{Gen: w.gen, Acct: w.acct}
			if err := p.Renew(ctx); err != nil {
				msgs = append(msgs, w.acct.Name+": "+err.Error())
				continue
			}
			msgs = append(msgs, w.acct.Name+": token renewed")
			select {
			case w.reqs <- syncReq{}:
			default:
			}
		}
		return ctl.Response{OK: true, Msg: strings.Join(msgs, "\n")}

	case "reload":
		cfg, err := config.Load(d.cfgPath)
		if err != nil {
			return fail(err)
		}
		d.mu.Lock()
		d.stop()
		d.start(ctx, cfg)
		d.mu.Unlock()
		d.log.Info("config reloaded", "accounts", len(cfg.Accounts))
		return ctl.Response{OK: true, Msg: fmt.Sprintf("reloaded, %d account(s)", len(cfg.Accounts))}
	}
	return fail(fmt.Errorf("unknown command %q", req.Cmd))
}

// ---- worker ----

type syncReq struct {
	folders []string // nil = all
	done    chan error
}

var errPaused = errors.New("account is paused")

type worker struct {
	gen  config.General
	acct config.Account
	log  *slog.Logger
	reqs chan syncReq
	nm   *hooks.Runner
	ix   *indexer    // nil when the search index is off
	sum  *summarizer // nil when summary.auto is off

	mu           sync.Mutex
	st           ctl.Status
	authNotified bool

	reauthMu      sync.Mutex
	reauthRunning bool
	lastReauth    time.Time
}

// authorizeFunc runs the interactive authorization (replaced in tests).
var authorizeFunc = func(ctx context.Context, p *auth.Provider, out io.Writer) error {
	return p.Authorize(ctx, out)
}

// logWriter turns authorization progress text into log lines.
type logWriter struct{ log *slog.Logger }

func (l logWriter) Write(b []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			l.log.Info("reauth: " + line)
		}
	}
	return len(b), nil
}

// maybeReauth starts the browser authorization when the account's OAuth
// grant is gone, at most once per cooldown and one at a time.
func (w *worker) maybeReauth(ctx context.Context, err error) bool {
	if w.acct.Auth != "oauth2" || !w.gen.AutoReauthEnabled() || !auth.NeedsAuthorize(err) {
		return false
	}
	w.reauthMu.Lock()
	if w.reauthRunning || (!w.lastReauth.IsZero() && time.Since(w.lastReauth) < w.gen.ReauthCooldown.Duration) {
		w.reauthMu.Unlock()
		return false
	}
	w.reauthRunning, w.lastReauth = true, time.Now()
	w.reauthMu.Unlock()

	go func() {
		defer func() {
			w.reauthMu.Lock()
			w.reauthRunning = false
			w.reauthMu.Unlock()
		}()
		w.notify(w.acct.Name + ": sign-in expired — approve access in the browser window that just opened")
		w.log.Warn("OAuth grant revoked or missing; starting browser re-authorization", "timeout", "10m")
		actx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		p := &auth.Provider{Gen: w.gen, Acct: w.acct}
		if err := authorizeFunc(actx, p, logWriter{w.log}); err != nil {
			w.log.Error("re-authorization failed", "err", err, "retry_after", w.gen.ReauthCooldown.Duration)
			w.mu.Lock()
			w.st.State, w.st.LastError = "needs-reauth", "re-authorization failed: "+err.Error()
			w.mu.Unlock()
			return
		}
		w.log.Info("re-authorized; syncing")
		w.notify(w.acct.Name + ": re-authorized, syncing")
		select {
		case w.reqs <- syncReq{}:
		default:
		}
	}()
	return true
}

func (w *worker) status() ctl.Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.st
}

func (w *worker) setPaused(p bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.st.Paused = p
	if p {
		w.st.State = "paused"
	} else if w.st.State == "paused" {
		w.st.State = "idle"
	}
}

func (w *worker) run(ctx context.Context) {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	w.mu.Lock()
	w.st.NextSync = time.Now().Add(time.Second)
	w.mu.Unlock()

	resetTimer := func() {
		timer.Reset(w.acct.Interval.Duration)
		w.mu.Lock()
		w.st.NextSync = time.Now().Add(w.acct.Interval.Duration)
		w.mu.Unlock()
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			_ = w.sync(ctx, nil)
			resetTimer()
		case r := <-w.reqs:
			// Coalesce bursts (IDLE often sends several updates at once).
			select {
			case <-ctx.Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
			pending := []syncReq{r}
		drain:
			for {
				select {
				case r2 := <-w.reqs:
					pending = append(pending, r2)
				default:
					break drain
				}
			}
			folders := mergeFolders(pending)
			err := w.sync(ctx, folders)
			for _, p := range pending {
				if p.done != nil {
					p.done <- err
				}
			}
			if folders == nil {
				resetTimer()
			}
		}
	}
}

func mergeFolders(reqs []syncReq) []string {
	set := map[string]bool{}
	for _, r := range reqs {
		if r.folders == nil {
			return nil
		}
		for _, f := range r.folders {
			set[f] = true
		}
	}
	out := make([]string, 0, len(set))
	for f := range set {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

func (w *worker) sync(ctx context.Context, folders []string) error {
	w.mu.Lock()
	if w.st.Paused {
		w.mu.Unlock()
		return errPaused
	}
	w.st.State = "syncing"
	w.st.Started = time.Now()
	w.st.Progress = &ctl.Progress{Phase: "starting"}
	w.mu.Unlock()

	s := &syncer.Syncer{Gen: w.gen, Acct: w.acct, Log: w.log}
	s.OnProgress = func(p syncer.Progress) {
		cp := ctl.Progress(p)
		w.mu.Lock()
		w.st.Progress = &cp
		w.mu.Unlock()
	}
	res, err := s.Run(ctx, folders)
	if err == nil {
		err = res.Err()
	}
	if res.Changed() { // index whatever did change, even on partial failure
		w.nm.Notify(w.nm.ChangeFrom(w.acct.Name, res))
		if w.ix != nil {
			w.ix.notify(w.acct.Name)
		}
		if w.sum != nil {
			w.sum.notify()
		}
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	w.st.Progress = nil
	w.st.LastSync = time.Now()
	w.st.LastResult = res.Summary()
	if folders != nil {
		w.st.LastResult = strings.Join(folders, ",") + ": " + w.st.LastResult
	}
	switch {
	case err == nil:
		w.st.State, w.st.LastError = "idle", ""
		w.authNotified = false
		w.log.Info("sync ok", "result", w.st.LastResult)
	case errors.Is(err, layout.ErrLocked):
		w.st.State, w.st.LastError = "locked", err.Error()
		w.log.Info("skipped: account locked (offlineimap running?)")
	case errors.Is(err, auth.ErrAuth):
		w.st.State, w.st.LastError = "needs-reauth", err.Error()
		w.log.Error("auth failed", "err", err)
		if w.maybeReauth(ctx, err) {
			w.st.State = "reauthorizing"
			w.authNotified = true // the reauth flow notifies
		}
		if !w.authNotified {
			w.authNotified = true
			hint := "run: mailsync auth " + w.acct.Name
			w.notify(fmt.Sprintf("%s: login failed — %s", w.acct.Name, hint))
		}
	default:
		w.st.State, w.st.LastError = "error", err.Error()
		w.log.Error("sync failed", "err", err)
	}
	if w.st.Paused {
		w.st.State = "paused"
	}
	return err
}

func (w *worker) notify(msg string) {
	if !w.gen.Notify {
		return
	}
	_ = w.nm.Note(context.Background(), hooks.Note{Title: "mailsync", Message: msg, Group: "mailsync-alert-" + w.acct.Name})
}

// watch keeps an IDLE connection on folder and requests a folder sync when
// the server reports changes.
func (w *worker) watch(ctx context.Context, folder string) {
	backoff := 5 * time.Second
	for ctx.Err() == nil {
		started := time.Now()
		err := w.idleOnce(ctx, folder)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > 2*time.Minute {
			backoff = 5 * time.Second
		}
		wait := backoff
		if errors.Is(err, auth.ErrAuth) {
			wait = 10 * time.Minute
		}
		w.log.Warn("idle watcher stopped, reconnecting", "folder", folder, "err", err, "in", wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		backoff = min(backoff*2, 5*time.Minute)
	}
}

func (w *worker) idleOnce(ctx context.Context, folder string) error {
	kick := func() {
		select {
		case w.reqs <- syncReq{folders: []string{folder}}:
		default:
		}
	}
	opts := &imapclient.Options{UnilateralDataHandler: &imapclient.UnilateralDataHandler{
		Mailbox: func(d *imapclient.UnilateralDataMailbox) {
			if d.NumMessages != nil {
				kick()
			}
		},
		Expunge: func(uint32) { kick() },
		Fetch: func(m *imapclient.FetchMessageData) {
			_, _ = m.Collect()
			kick()
		},
	}}
	c, err := syncer.Dial(ctx, w.gen, w.acct, opts)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err := c.Select(folder, &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		return fmt.Errorf("select %s: %w", folder, err)
	}
	idle, err := c.Idle()
	if err != nil {
		return fmt.Errorf("idle: %w", err)
	}
	w.log.Debug("idling", "folder", folder)
	select {
	case <-ctx.Done():
		_ = idle.Close()
		return ctx.Err()
	case <-c.Closed():
		return errors.New("connection closed")
	}
}
