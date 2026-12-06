package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/inbox"
	"github.com/drselump14/mailsync/internal/newsletter"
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

// pass sums up the Inbox mail that has no summary yet (unread first, read
// too: the reader sums those up when nothing is unread), then makes the
// overview the reader will show, so it opens without waiting on the model
// (which a local server unloads when idle: a cold start takes long).
func (z *summarizer) pass(ctx context.Context) {
	var msgs []inbox.Message
	for _, m := range inbox.Messages(z.cfg) {
		if m.ID != "" {
			msgs = append(msgs, m)
		}
	}
	sort.SliceStable(msgs, func(i, j int) bool {
		if msgs[i].Unread != msgs[j].Unread {
			return msgs[i].Unread
		}
		return msgs[i].Date.After(msgs[j].Date)
	})
	if len(msgs) > z.s.Max() {
		msgs = msgs[:z.s.Max()]
	}
	var todo []inbox.Message
	for _, m := range msgs {
		if _, ok := z.s.Cached(m.ID); !ok {
			todo = append(todo, m)
		}
	}
	// up to summary.parallel at once; the first "not running" stops the rest
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu   sync.Mutex
		n    int
		down error
		wg   sync.WaitGroup
	)
	t0 := time.Now()
	work := make(chan inbox.Message)
	for range min(z.s.Parallel(), max(1, len(todo))) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for m := range work {
				_, err := z.s.Mail(ctx, m.ID, m.Path)
				mu.Lock()
				switch {
				case err == nil:
					n++
				case errors.Is(err, summary.ErrMoved), ctx.Err() != nil:
				case summary.IsDown(err):
					if down == nil {
						down = err
					}
					cancel()
				default:
					z.d.log.Warn("summary: failed", "subject", m.Subject, "err", err)
				}
				mu.Unlock()
			}
		}()
	}
feed:
	for _, m := range todo {
		select {
		case work <- m:
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()
	if down != nil {
		if !z.down {
			z.d.log.Info("summary: local model not running; new mail not summed up", "err", down)
			z.down = true
		}
		return
	}
	if ctx.Err() != nil {
		return
	}
	z.down = false
	if n > 0 {
		z.d.log.Info("summary: summed up new mail", "messages", n, "parallel", z.s.Parallel(), "took", time.Since(t0).Round(time.Millisecond))
	}
	z.overview(ctx, msgs)
}

// overview makes the overview of the mail the reader sums up: the unread,
// or all of it when nothing is unread.
func (z *summarizer) overview(ctx context.Context, msgs []inbox.Message) {
	set := msgs[:0:0]
	for _, m := range msgs {
		if m.Unread {
			set = append(set, m)
		}
	}
	if len(set) == 0 {
		set = msgs
	}
	senders, _ := newsletter.LoadSenders(filepath.Join(filepath.Dir(z.cfg.Index.Path), "senders.json"))
	var items []summary.OvItem
	for _, m := range set {
		l, ok := z.s.Cached(m.ID)
		if !ok {
			return // not all summed up (the model went away): next pass
		}
		data, err := os.ReadFile(m.Path)
		if err != nil {
			return
		}
		cat, _ := newsletter.Classify(data, senders)
		items = append(items, summary.OvItem{ID: m.ID, From: summary.Name(m.From), Important: cat == newsletter.Important, Line: l})
	}
	if len(items) < 2 {
		return
	}
	if _, ok := z.s.CachedOverview(items); ok {
		return
	}
	if _, err := z.s.Overview(ctx, items); err != nil && ctx.Err() == nil {
		z.d.log.Warn("summary: overview failed", "err", err)
	}
}
