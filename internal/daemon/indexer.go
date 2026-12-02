package daemon

import (
	"context"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/embed"
	"github.com/drselump14/mailsync/internal/index"
)

var indexStartDelay = 5 * time.Second

// indexer keeps the search index current: a full incremental pass at
// start, then per-account passes after syncs that changed mail.
type indexer struct {
	cfg   *config.Config
	d     *Daemon
	trig  chan string
	model *embed.Model // loaded on first use (semantic search)
}

// embed computes vectors for new mail when semantic search is set up.
func (ix *indexer) embed(ctx context.Context, x *index.Index) {
	if !ix.cfg.Index.SemanticOn() || !embed.Installed(ix.cfg.Index.Model) {
		return
	}
	if ix.model == nil {
		m, err := embed.Load(ix.cfg.Index.Model)
		if err != nil {
			ix.d.log.Warn("semantic search: load model", "err", err)
			return
		}
		ix.model = m
	}
	t0 := time.Now()
	n, err := x.EmbedPending(ctx, ix.model, nil)
	if err != nil && ctx.Err() == nil {
		ix.d.log.Warn("semantic search: embedding failed", "err", err)
	}
	if n > 0 {
		ix.d.log.Info("semantic search: embedded", "messages", n, "took", time.Since(t0).Round(time.Millisecond))
	}
}

func (ix *indexer) notify(account string) {
	select {
	case ix.trig <- account:
	default: // a pass is pending anyway
	}
}

func (ix *indexer) run(ctx context.Context) {
	pending := map[string]bool{}
	for _, a := range ix.cfg.Accounts {
		pending[a.Name] = true // startup: catch up on everything
	}
	timer := time.NewTimer(indexStartDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case a := <-ix.trig:
			pending[a] = true
			timer.Reset(2 * time.Second) // debounce bursts
			continue
		case <-timer.C:
		}
		if len(pending) == 0 {
			continue
		}
		var srcs []index.Source
		for _, a := range ix.cfg.Accounts {
			if pending[a.Name] {
				srcs = append(srcs, index.Source{Account: a.Name, Root: a.Maildir})
			}
		}
		x, err := index.Open(ix.cfg.Index.Path)
		if err != nil {
			ix.d.log.Warn("search index: open", "err", err)
			timer.Reset(time.Minute)
			continue
		}
		st, err := x.Update(ctx, srcs, nil)
		if err == nil && st.Added > 1000 {
			_ = x.Optimize()
		}
		if err == nil {
			ix.embed(ctx, x)
		}
		x.Close()
		if err != nil {
			ix.d.log.Warn("search index update failed; retrying", "err", err)
			timer.Reset(time.Minute)
			continue
		}
		clear(pending)
		if st.Added+st.Renamed+st.Removed > 0 {
			ix.d.log.Info("search index updated", "stats", st.String())
		}
	}
}
