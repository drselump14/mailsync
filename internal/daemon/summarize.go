package daemon

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/inbox"
	"github.com/drselump14/mailsync/internal/summary"
)

// Waits before a pass: at start, and after a sync (debounce); tests
// raise them.
var (
	summarizeDelay    = 30 * time.Second
	summarizeDebounce = 3 * time.Second
)

// summarizer sums up new unread INBOX mail with the local model after
// syncs that changed mail, into the cache the reader's S panel reads, so
// the panel opens with its lines ready.
type summarizer struct {
	cfg  *config.Config
	d    *Daemon
	trig chan struct{}
	s    *summary.Summer
	down bool // the endpoint was not running last time (log once)
}

func newSummarizer(cfg *config.Config, d *Daemon) *summarizer {
	return &summarizer{cfg: cfg, d: d, trig: make(chan struct{}, 1), s: summary.New(cfg.Summary, summary.CachePath(cfg))}
}

func (z *summarizer) notify() {
	select {
	case z.trig <- struct{}{}:
	default: // a pass is pending anyway
	}
}

func (z *summarizer) run(ctx context.Context) {
	timer := time.NewTimer(summarizeDelay) // startup: catch up
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-z.trig:
			timer.Reset(summarizeDebounce) // bursts of syncs: one pass
			continue
		case <-timer.C:
		}
		z.pass(ctx)
	}
}

// pass sums up the newest unread mail that has no summary yet.
func (z *summarizer) pass(ctx context.Context) {
	var unread []inbox.Message
	for _, m := range inbox.Messages(z.cfg) {
		if m.Unread && m.ID != "" {
			unread = append(unread, m)
		}
	}
	sort.SliceStable(unread, func(i, j int) bool { return unread[i].Date.After(unread[j].Date) })
	if len(unread) > z.s.Max() {
		unread = unread[:z.s.Max()]
	}
	n, t0 := 0, time.Now()
	for _, m := range unread {
		if ctx.Err() != nil {
			return
		}
		if _, ok := z.s.Cached(m.ID); ok {
			continue
		}
		_, err := z.s.Mail(ctx, m.ID, m.Path)
		switch {
		case err == nil:
			n++
		case errors.Is(err, summary.ErrMoved):
		case summary.IsDown(err):
			if !z.down {
				z.d.log.Info("summary: local model not running; new mail not summed up", "err", err)
				z.down = true
			}
			return
		default:
			z.d.log.Warn("summary: failed", "subject", m.Subject, "err", err)
		}
	}
	z.down = false
	if n > 0 {
		z.d.log.Info("summary: summed up new mail", "messages", n, "took", time.Since(t0).Round(time.Millisecond))
	}
}
