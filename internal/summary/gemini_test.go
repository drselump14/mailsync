package summary

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/drselump14/mailsync/internal/ask"
	"github.com/drselump14/mailsync/internal/config"
)

func TestSummerDefaultsToGemini(t *testing.T) {
	dir := t.TempDir()
	s := New(config.Summary{}, filepath.Join(dir, "summaries.json"))
	if s.ends[0].endpoint != ask.DefaultGeminiEndpoint {
		t.Fatalf("default endpoint = %q, want %q", s.ends[0].endpoint, ask.DefaultGeminiEndpoint)
	}
	c, model, err := s.LLM(context.Background())
	if err != nil {
		t.Fatalf("LLM: %v", err)
	}
	if _, ok := c.(*ask.GeminiClient); !ok {
		t.Fatalf("default client = %T, want *ask.GeminiClient", c)
	}
	if model != ask.DefaultGeminiModel {
		t.Fatalf("default model = %q, want %q", model, ask.DefaultGeminiModel)
	}

	local := New(config.Summary{Provider: "openai"}, filepath.Join(dir, "local.json"))
	if local.ends[0].endpoint != DefaultLocalEndpoint {
		t.Fatalf("openai provider endpoint = %q, want %q", local.ends[0].endpoint, DefaultLocalEndpoint)
	}
}

func TestSummerGeminiProvider(t *testing.T) {
	var gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("x-goog-api-key")
		json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"content": map[string]any{
						"parts": []any{
							map[string]any{"text": "Action: todo\nSummary: Reply to Tanaka about the invoice by Friday."},
						},
					},
				},
			},
		})
	}))
	defer srv.Close()

	dir := t.TempDir()
	mailPath := filepath.Join(dir, "msg1")
	if err := os.WriteFile(mailPath, []byte("From: Tanaka <t@corp.jp>\nSubject: Invoice\n\nPlease reply by Friday.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := New(config.Summary{
		Provider:  "gemini",
		Endpoint:  srv.URL,
		Model:     "gemini-2.5-flash",
		APIKeyCmd: "printf gemini-cmd-key",
		Reasoning: "none",
	}, filepath.Join(dir, "summaries.json"))

	line, err := s.Mail(context.Background(), "<msg1@corp.jp>", mailPath)
	if err != nil {
		t.Fatalf("Mail: %v", err)
	}
	if line.Action != Todo || line.Text != "Reply to Tanaka about the invoice by Friday." {
		t.Fatalf("got %+v", line)
	}
	if gotKey != "gemini-cmd-key" {
		t.Fatalf("x-goog-api-key = %q, want gemini-cmd-key", gotKey)
	}
	if _, ok := s.Cached("<msg1@corp.jp>"); !ok {
		t.Fatal("expected summary to be cached")
	}
}
