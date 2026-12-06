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
	if calls != 1 {
		t.Fatalf("%d calls, want 1 (unread mail only, once)", calls)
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
