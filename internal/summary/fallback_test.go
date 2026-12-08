package summary

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drselump14/mailsync/internal/config"
)

// A first endpoint that drops the connection (a tunnel to a stopped
// server, a PC gaming) hands over to the fallback; its lines count as
// cached; after downFor the first is tried again.
func TestSummerFallback(t *testing.T) {
	var gaming atomic.Bool
	gaming.Store(true)
	var pcCalls, macCalls atomic.Int32
	reply := func(w http.ResponseWriter, text string) {
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "Action: archive\nSummary: " + text}}}})
	}
	pc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gaming.Load() { // the tunnel: connection accepted, then dropped
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		}
		pcCalls.Add(1)
		reply(w, "From the PC.")
	}))
	defer pc.Close()
	mac := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		macCalls.Add(1)
		reply(w, "From the Mac.")
	}))
	defer mac.Close()
	old := downFor
	downFor = 50 * time.Millisecond
	defer func() { downFor = old }()

	dir := t.TempDir()
	mail := func(i int) string {
		p := filepath.Join(dir, fmt.Sprint(i))
		os.WriteFile(p, []byte(fmt.Sprintf("From: A <a@x>\nSubject: S%d\n\nbody %d\n", i, i)), 0o644)
		return p
	}
	s := New(config.Summary{Endpoint: pc.URL + "/v1", Model: "pc-model", Parallel: 4,
		Fallback: config.SummaryEndpoint{Endpoint: mac.URL + "/v1", Model: "mac-model"}}, filepath.Join(dir, "c.json"))
	ctx := context.Background()

	l, err := s.Mail(ctx, "m1", mail(1))
	if err != nil || l.Text != "From the Mac." {
		t.Fatalf("gaming: %+v %v", l, err)
	}
	if s.Model() != "mac-model" || s.Parallel() != 1 {
		t.Fatalf("in use: %s, parallel %d", s.Model(), s.Parallel())
	}
	if _, ok := s.Cached("m1"); !ok {
		t.Fatal("the Mac's line is not found as cached")
	}
	if _, err := s.Mail(ctx, "m2", mail(2)); err != nil || macCalls.Load() != 2 {
		t.Fatalf("while left alone the PC is not asked: %v, mac %d", err, macCalls.Load())
	}

	gaming.Store(false)
	time.Sleep(60 * time.Millisecond) // downFor over: the PC again
	l, err = s.Mail(ctx, "m3", mail(3))
	if err != nil || l.Text != "From the PC." || s.Model() != "pc-model" || s.Parallel() != 4 {
		t.Fatalf("back on the PC: %+v %v %s", l, err, s.Model())
	}
	if l, _ := s.Mail(ctx, "m1", mail(1)); l.Text != "From the Mac." || pcCalls.Load() != 1 {
		t.Fatal("a line the Mac made is asked again")
	}

	// without a fallback the error is returned as before
	solo := New(config.Summary{Endpoint: mac.URL + "/nope", Model: "x"}, filepath.Join(dir, "d.json"))
	gaming.Store(true)
	solo.ends[0].endpoint = pc.URL + "/v1"
	if _, err := solo.Mail(ctx, "m9", mail(9)); err == nil || !IsDown(err) {
		t.Fatalf("no fallback: %v", err)
	}
}

// A machine that does not answer at all (off or asleep on a tailnet):
// the fallback takes over within seconds, not after a minute.
func TestSummerFallbackSilentHost(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for a connect timeout")
	}
	mac := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "Action: open\nSummary: From the Mac."}}}})
	}))
	defer mac.Close()
	dir := t.TempDir()
	p := filepath.Join(dir, "m")
	os.WriteFile(p, []byte("From: A <a@x>\nSubject: S\n\nbody\n"), 0o644)
	// 10.255.255.1: a private address nothing answers on
	s := New(config.Summary{Endpoint: "http://10.255.255.1:11434/v1", Model: "pc",
		Fallback: config.SummaryEndpoint{Endpoint: mac.URL + "/v1", Model: "mac"}}, filepath.Join(dir, "c.json"))
	t0 := time.Now()
	l, err := s.Mail(context.Background(), "m", p)
	if err != nil || l.Text != "From the Mac." {
		t.Fatalf("%+v %v", l, err)
	}
	if d := time.Since(t0); d > 6*time.Second {
		t.Fatalf("fallback took %s", d)
	}
}

// summary.reasoning goes to the model as reasoning_effort, only when set.
func TestSummerReasoning(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		v, ok := body["reasoning_effort"]
		got = append(got, fmt.Sprintf("%v %v", ok, v))
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "Action: archive\nSummary: x."}}}})
	}))
	defer srv.Close()
	dir := t.TempDir()
	p := filepath.Join(dir, "m")
	os.WriteFile(p, []byte("From: A <a@x>\nSubject: S\n\nbody\n"), 0o644)
	New(config.Summary{Endpoint: srv.URL + "/v1", Model: "m", Reasoning: "none"}, filepath.Join(dir, "a.json")).Mail(context.Background(), "a", p)
	New(config.Summary{Endpoint: srv.URL + "/v1", Model: "m"}, filepath.Join(dir, "b.json")).Mail(context.Background(), "b", p)
	if len(got) != 2 || got[0] != "true none" || got[1] != "false <nil>" {
		t.Fatalf("reasoning_effort sent: %v", got)
	}
}

// Fallbacks are tried in order: the PC's GPU model, its CPU model while a
// game runs, then the Mac when the PC is off.
func TestSummerFallbacks(t *testing.T) {
	serve := func(name string, calls *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "Action: archive\nSummary: From the " + name + "."}}}})
		}))
	}
	var cpuCalls, macCalls atomic.Int32
	gpu := httptest.NewServer(http.NotFoundHandler())
	gpu.Close() // gaming: the GPU model is stopped
	cpu := serve("CPU", &cpuCalls)
	defer cpu.Close()
	mac := serve("Mac", &macCalls)
	defer mac.Close()
	dir := t.TempDir()
	p := filepath.Join(dir, "m")
	os.WriteFile(p, []byte("From: A <a@x>\nSubject: S\n\nbody\n"), 0o644)
	s := New(config.Summary{Endpoint: gpu.URL + "/v1", Model: "gpu-model",
		Fallbacks: []config.SummaryEndpoint{{Endpoint: cpu.URL + "/v1", Model: "cpu-model"}, {Endpoint: mac.URL + "/v1", Model: "mac-model"}}},
		filepath.Join(dir, "c.json"))
	l, err := s.Mail(context.Background(), "m1", p)
	if err != nil || l.Text != "From the CPU." || macCalls.Load() != 0 || s.Model() != "cpu-model" {
		t.Fatalf("gaming: %+v %v, mac %d, model %s", l, err, macCalls.Load(), s.Model())
	}
	cpu.Close() // the PC off
	os.WriteFile(p, []byte("From: A <a@x>\nSubject: T\n\nother\n"), 0o644)
	l, err = s.Mail(context.Background(), "m2", p)
	if err != nil || l.Text != "From the Mac." {
		t.Fatalf("PC off: %+v %v", l, err)
	}
}

func TestNameEncodedWord(t *testing.T) {
	if n := Name(`"=?UTF-8?B?UU5BUEtSIC0gU3lub2xvZ3kgRGlza1N0YXRpb24=?=" <a@x>`); n != "QNAPKR - Synology DiskStation" {
		t.Fatalf("%q", n)
	}
	if n := Name("Tanaka <t@x>"); n != "Tanaka" {
		t.Fatalf("%q", n)
	}
}
