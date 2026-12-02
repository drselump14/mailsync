package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/drselump14/mailsync/internal/ctl"
)

// ring keeps the last N daemon events for `ctl events` and the TUI.
type ring struct {
	mu  sync.Mutex
	seq uint64
	buf []ctl.Event
	max int
}

func (r *ring) add(e ctl.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	e.Seq = r.seq
	r.buf = append(r.buf, e)
	if len(r.buf) > r.max {
		r.buf = r.buf[len(r.buf)-r.max:]
	}
}

func (r *ring) since(seq uint64) []ctl.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []ctl.Event
	for _, e := range r.buf {
		if e.Seq > seq {
			out = append(out, e)
		}
	}
	return out
}

// teeHandler copies INFO+ records into the ring, then forwards to next.
type teeHandler struct {
	next  slog.Handler
	ring  *ring
	attrs []slog.Attr
}

func (h *teeHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelInfo || h.next.Enabled(ctx, l)
}

func (h *teeHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelInfo {
		e := ctl.Event{Time: r.Time, Level: r.Level.String()}
		var parts []string
		add := func(a slog.Attr) {
			if a.Key == "account" {
				e.Account = a.Value.String()
				return
			}
			if a.Key == "hook" {
				return
			}
			parts = append(parts, fmt.Sprintf("%s=%v", a.Key, a.Value))
		}
		for _, a := range h.attrs {
			add(a)
		}
		r.Attrs(func(a slog.Attr) bool { add(a); return true })
		e.Msg = r.Message
		if len(parts) > 0 {
			e.Msg += "  " + strings.Join(parts, " ")
		}
		h.ring.add(e)
	}
	if h.next.Enabled(ctx, r.Level) {
		return h.next.Handle(ctx, r)
	}
	return nil
}

func (h *teeHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return &teeHandler{next: h.next.WithAttrs(as), ring: h.ring, attrs: append(append([]slog.Attr{}, h.attrs...), as...)}
}

func (h *teeHandler) WithGroup(name string) slog.Handler {
	return &teeHandler{next: h.next.WithGroup(name), ring: h.ring, attrs: h.attrs}
}
