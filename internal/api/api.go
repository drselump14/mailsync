// Package api serves the daemon's HTTP API: inbox summary, counts, sync
// status, search, a live Server-Sent Events stream and a sync trigger —
// for Home Assistant, clocks and dashboards.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/ctl"
	"github.com/drselump14/mailsync/internal/inbox"
	"github.com/drselump14/mailsync/internal/index"
)

type Server struct {
	Config func() *config.Config // current config (changes on reload)
	Token  string                // "" = no auth (loopback only)
	CORS   string
	Status func() []ctl.Status
	Sync   func(target string) error
	Log    *slog.Logger

	StreamEvery time.Duration // SSE poll interval (default 2s)
}

// Loopback reports whether a listen address only accepts local clients.
func Loopback(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, map[string]string{"status": "ok"}) })
	mux.Handle("GET /api/inbox", s.auth(s.inbox))
	mux.Handle("GET /api/inbox/count", s.auth(s.count))
	mux.Handle("GET /api/status", s.auth(s.status))
	mux.Handle("GET /api/search", s.auth(s.search))
	mux.Handle("GET /api/stream", s.auth(s.stream))
	mux.Handle("POST /api/sync", s.auth(s.sync))
	return s.cors(mux)
}

func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.CORS != "" {
			w.Header().Set("Access-Control-Allow-Origin", s.CORS)
			w.Header().Set("Access-Control-Allow-Headers", "Authorization")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// auth accepts "Authorization: Bearer <token>" or ?token= (browsers can't
// set headers on EventSource).
func (s *Server) auth(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Token != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if got == "" || got == r.Header.Get("Authorization") {
				got = r.URL.Query().Get("token")
			}
			if subtle.ConstantTimeCompare([]byte(got), []byte(s.Token)) != 1 {
				w.Header().Set("WWW-Authenticate", `Bearer realm="mailsync"`)
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
		}
		h(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func intParam(r *http.Request, name string, def int) int {
	if v, err := strconv.Atoi(r.URL.Query().Get(name)); err == nil && v >= 0 {
		return v
	}
	return def
}

func boolParam(r *http.Request, name string) bool {
	switch strings.ToLower(r.URL.Query().Get(name)) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// summary is the inbox without local file paths.
func (s *Server) summary(unread bool, limit int) inbox.Summary {
	sum := inbox.Summarize(s.Config(), unread, limit)
	for i := range sum.Messages {
		sum.Messages[i].Path = ""
	}
	return sum
}

// GET /api/inbox?limit=5&unread=1
func (s *Server) inbox(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.summary(boolParam(r, "unread"), intParam(r, "limit", 20)))
}

// GET /api/inbox/count -> {"count":N,"unread":M}
func (s *Server) count(w http.ResponseWriter, r *http.Request) {
	sum := s.summary(false, 0)
	writeJSON(w, map[string]int{"count": sum.Count, "unread": sum.Unread})
}

// GET /api/status
func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"accounts": s.Status()})
}

type hit struct {
	ID      string    `json:"id"`
	Date    time.Time `json:"date"`
	Account string    `json:"account"`
	Folder  string    `json:"folder"`
	From    string    `json:"from"`
	Subject string    `json:"subject"`
	Snippet string    `json:"snippet"`
	Unread  bool      `json:"unread"`
}

// GET /api/search?q=...&limit=20
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		http.Error(w, `{"error":"missing q"}`, http.StatusBadRequest)
		return
	}
	x, err := index.Open(s.Config().Index.Path)
	if err != nil {
		http.Error(w, `{"error":"index unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	defer x.Close()
	rs, err := x.Search(r.Context(), q, intParam(r, "limit", 20))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]string{"error": err.Error()})
		return
	}
	out := make([]hit, 0, len(rs))
	for _, h := range rs {
		out = append(out, hit{ID: strings.Trim(h.MessageID, "<>"), Date: h.Date, Account: h.Account, Folder: h.Folder,
			From: h.From, Subject: h.Subject, Snippet: h.Snippet, Unread: !strings.Contains(h.Flags, "S")})
	}
	writeJSON(w, map[string]any{"query": q, "results": out})
}

// POST /api/sync?target=account[/folder]
func (s *Server) sync(w http.ResponseWriter, r *http.Request) {
	if err := s.Sync(r.URL.Query().Get("target")); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]string{"error": err.Error()})
		return
	}
	w.WriteHeader(http.StatusAccepted)
	writeJSON(w, map[string]string{"status": "sync queued"})
}

// GET /api/stream — Server-Sent Events: an "inbox" event with
// {count, unread, messages(top 5)} on connect and whenever it changes.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	every := s.StreamEvery
	if every == 0 {
		every = 2 * time.Second
	}
	last := ""
	tick := time.NewTicker(every)
	defer tick.Stop()
	beat := time.NewTicker(25 * time.Second)
	defer beat.Stop()
	send := func() {
		b, _ := json.Marshal(s.summary(false, 5))
		if string(b) == last {
			return
		}
		last = string(b)
		fmt.Fprintf(w, "event: inbox\ndata: %s\n\n", b)
		fl.Flush()
	}
	send()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			send()
		case <-beat.C:
			fmt.Fprint(w, ": keep-alive\n\n")
			fl.Flush()
		}
	}
}

// Serve runs until ctx is done.
func (s *Server) Serve(ctx context.Context, listen string) error {
	srv := &http.Server{Addr: listen, Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.Serve(ln); err != http.ErrServerClosed {
		return err
	}
	return nil
}
