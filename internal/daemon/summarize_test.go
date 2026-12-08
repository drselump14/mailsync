package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/summary"
)

func TestSummarizerPass(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"m"}]}`)
			return
		}
		calls++
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "Action: todo\nSummary: Asks for the invoice."}}}})
		_ = r
	}))
	defer srv.Close()
	root := t.TempDir()
	cfg := &config.Config{Index: config.Index{Path: filepath.Join(root, "index.db")}, Summary: config.Summary{Endpoint: srv.URL + "/v1"},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	for name, raw := range map[string]string{
		"new/1,U=1":     "Message-ID: <a@x>\nFrom: A <a@x>\nSubject: Invoice\n\nSend the invoice.\n",
		"cur/2,U=2:2,S": "Message-ID: <b@x>\nFrom: B <b@x>\nSubject: Read\n\nold\n",
	} {
		p := filepath.Join(root, "w", "INBOX", name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(raw), 0o644)
	}
	d := &Daemon{log: slog.New(slog.DiscardHandler)}
	z := newSummarizer(cfg, d)
	z.pass(context.Background())
	z.pass(context.Background()) // nothing new: no call
	if calls != 2 {
		t.Fatalf("%d calls, want 2 (each mail once; one unread: no overview)", calls)
	}
	if _, ok := z.s.Cached("b@x"); !ok {
		t.Fatal("read mail not summed up (the reader shows it when nothing is unread)")
	}
	// A second unread mail: summed up, then the overview of both, ready.
	p := filepath.Join(root, "w", "INBOX", "new/3,U=3")
	os.WriteFile(p, []byte("Message-ID: <c@x>\nFrom: C <c@x>\nSubject: Meet\n\nMeet Monday?\n"), 0o644)
	z.pass(context.Background())
	if calls != 4 {
		t.Fatalf("%d calls, want 4 (the new mail, the overview)", calls)
	}
	z.pass(context.Background())
	if calls != 4 {
		t.Fatal("overview made again")
	}
	l, ok := summary.OpenCache(summary.CachePath(cfg)).Get("m", "a@x")
	if !ok || l.Action != summary.Todo || l.Text != "Asks for the invoice." {
		t.Fatalf("cache: %+v %v", l, ok)
	}

	// The widget's overview: from the cache, a fresh Summer (the model
	// named, as it is in a config), no call.
	sc := cfg.Summary
	sc.Model = "m"
	if o := CachedOverview(cfg, summary.New(sc, summary.CachePath(cfg))); !strings.Contains(o, "Asks for the invoice.") || calls != 4 {
		t.Fatalf("cached overview %q, %d calls", o, calls)
	}

	srv.Close() // down: logged once, no error
	z2 := newSummarizer(cfg, d)
	z2.pass(context.Background())
	if !z2.down {
		t.Fatal("endpoint down not noticed")
	}
}

// summary.parallel: that many requests at once, every mail summed up.
func TestSummarizerParallel(t *testing.T) {
	var mu sync.Mutex
	inflight, peak, calls := 0, 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"m"}]}`)
			return
		}
		mu.Lock()
		inflight++
		calls++
		peak = max(peak, inflight)
		mu.Unlock()
		time.Sleep(40 * time.Millisecond)
		mu.Lock()
		inflight--
		mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "Action: archive\nSummary: A note."}}}})
	}))
	defer srv.Close()
	root := t.TempDir()
	cfg := &config.Config{Index: config.Index{Path: filepath.Join(root, "index.db")},
		Summary:  config.Summary{Endpoint: srv.URL + "/v1", Parallel: 3},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	for i := 1; i <= 9; i++ {
		p := filepath.Join(root, "w", "INBOX", "new", fmt.Sprintf("%d,U=%d", i, i))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(fmt.Sprintf("Message-ID: <m%d@x>\nFrom: A <a@x>\nSubject: S%d\n\nbody %d\n", i, i, i)), 0o644)
	}
	d := &Daemon{log: slog.New(slog.DiscardHandler)}
	newSummarizer(cfg, d).pass(context.Background())
	if peak != 3 {
		t.Fatalf("at most 3 at once, saw %d", peak)
	}
	c := summary.OpenCache(summary.CachePath(cfg))
	for i := 1; i <= 9; i++ {
		if _, ok := c.Get("m", fmt.Sprintf("m%d@x", i)); !ok {
			t.Fatalf("m%d not summed up", i)
		}
	}
	if calls != 10 { // 9 mails + the overview
		t.Fatalf("%d calls", calls)
	}
}
