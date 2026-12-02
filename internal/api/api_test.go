package api

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/ctl"
	"github.com/drselump14/mailsync/internal/index"
)

func msg(t *testing.T, dir, sub, name, id, subj, date string) {
	os.MkdirAll(filepath.Join(dir, sub), 0o700)
	b := "Message-ID: <" + id + ">\r\nFrom: Tester <t@x.com>\r\nSubject: " + subj + "\r\nDate: " + date + "\r\n\r\nbody " + subj + "\r\n"
	if err := os.WriteFile(filepath.Join(dir, sub, name), []byte(b), 0o600); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) (*Server, string, *[]string) {
	root := t.TempDir()
	inbox := filepath.Join(root, "acct", "INBOX")
	msg(t, inbox, "new", "1,U=1", "one@x", "Invoice 請求書", "Wed, 02 Dec 2026 10:00:00 +0900")
	msg(t, inbox, "cur", "2,U=2:2,S", "two@x", "Lunch", "Tue, 01 Dec 2026 10:00:00 +0900")
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "acct", Maildir: filepath.Join(root, "acct"), OfflineimapAccount: "acct", Sep: "."}}}
	x, _ := index.Open(cfg.Index.Path)
	x.Update(context.Background(), []index.Source{{Account: "acct", Root: filepath.Join(root, "acct")}}, nil)
	x.Close()
	var synced []string
	s := &Server{
		Config: func() *config.Config { return cfg }, Token: "s3cret", CORS: "*", Log: slog.New(slog.DiscardHandler),
		Status:      func() []ctl.Status { return []ctl.Status{{Account: "acct", State: "idle"}} },
		Sync:        func(target string) error { synced = append(synced, target); return nil },
		StreamEvery: 50 * time.Millisecond,
	}
	return s, inbox, &synced
}

func get(t *testing.T, h http.Handler, method, url, token string) (*http.Response, string) {
	req := httptest.NewRequest(method, url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	b, _ := io.ReadAll(rec.Body)
	return rec.Result(), string(b)
}

func TestAPI(t *testing.T) {
	s, _, synced := fixture(t)
	h := s.Handler()

	if r, _ := get(t, h, "GET", "/healthz", ""); r.StatusCode != 200 {
		t.Fatalf("healthz %d", r.StatusCode)
	}
	for _, tok := range []string{"", "wrong"} {
		if r, _ := get(t, h, "GET", "/api/inbox", tok); r.StatusCode != 401 {
			t.Fatalf("token %q: %d", tok, r.StatusCode)
		}
	}
	r, body := get(t, h, "GET", "/api/inbox?limit=5", "s3cret")
	var sum struct {
		Count, Unread int
		Messages      []map[string]any
	}
	json.Unmarshal([]byte(body), &sum)
	if r.StatusCode != 200 || sum.Count != 2 || sum.Unread != 1 || len(sum.Messages) != 2 || sum.Messages[0]["subject"] != "Invoice 請求書" {
		t.Fatalf("inbox: %d %s", r.StatusCode, body)
	}
	if strings.Contains(body, `"path"`) {
		t.Fatalf("local paths leaked: %s", body)
	}
	if _, body := get(t, h, "GET", "/api/inbox?unread=1&token=s3cret", ""); !strings.Contains(body, "one@x") || strings.Contains(body, "two@x") {
		t.Fatalf("unread filter / query token: %s", body)
	}
	if _, body := get(t, h, "GET", "/api/inbox/count", "s3cret"); strings.TrimSpace(body) != `{"count":2,"unread":1}` {
		t.Fatalf("count: %s", body)
	}
	if _, body := get(t, h, "GET", "/api/status", "s3cret"); !strings.Contains(body, `"account":"acct"`) {
		t.Fatalf("status: %s", body)
	}
	if _, body := get(t, h, "GET", "/api/search?q=請求書", "s3cret"); !strings.Contains(body, `"id":"one@x"`) || !strings.Contains(body, `"unread":true`) {
		t.Fatalf("search: %s", body)
	}
	if r, _ := get(t, h, "POST", "/api/sync?target=acct/INBOX", "s3cret"); r.StatusCode != 202 || strings.Join(*synced, ",") != "acct/INBOX" {
		t.Fatalf("sync: %d %v", r.StatusCode, *synced)
	}
	if r, _ := get(t, h, "GET", "/api/sync", "s3cret"); r.StatusCode != 405 {
		t.Fatalf("GET sync: %d", r.StatusCode)
	}
	if r, _ := get(t, h, "OPTIONS", "/api/inbox", ""); r.StatusCode != 204 || r.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("cors preflight: %d %v", r.StatusCode, r.Header)
	}
}

func TestStream(t *testing.T) {
	s, inbox, _ := fixture(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/stream?token=s3cret", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content-type %q", ct)
	}
	rd := bufio.NewReader(resp.Body)
	next := func() string {
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				t.Fatalf("stream: %v", err)
			}
			if strings.HasPrefix(line, "data: ") {
				return line
			}
		}
	}
	if first := next(); !strings.Contains(first, `"count":2`) {
		t.Fatalf("first event: %s", first)
	}
	msg(t, inbox, "new", "3,U=3", "three@x", "New one", "Wed, 02 Dec 2026 12:00:00 +0900")
	if ev := next(); !strings.Contains(ev, `"count":3`) || !strings.Contains(ev, `"unread":2`) {
		t.Fatalf("update event: %s", ev)
	}
}

func TestLoopback(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:8767": true, "localhost:8767": true, "[::1]:8767": true,
		"0.0.0.0:8767": false, ":8767": false, "192.168.1.5:8767": false} {
		if Loopback(addr) != want {
			t.Errorf("Loopback(%q) != %v", addr, want)
		}
	}
}
