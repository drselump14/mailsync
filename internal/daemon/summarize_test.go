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
	"testing"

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

	srv.Close() // down: logged once, no error
	z2 := newSummarizer(cfg, d)
	z2.pass(context.Background())
	if !z2.down {
		t.Fatal("endpoint down not noticed")
	}
}
