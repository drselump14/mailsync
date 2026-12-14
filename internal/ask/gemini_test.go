package ask

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIsGeminiEndpoint(t *testing.T) {
	cases := []struct {
		ep   string
		want bool
	}{
		{"gemini", true},
		{"Gemini", true},
		{"https://generativelanguage.googleapis.com/v1beta", true},
		{"https://generativelanguage.googleapis.com/v1beta/openai", false},
		{"http://localhost:1337/v1", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsGeminiEndpoint(tc.ep); got != tc.want {
			t.Errorf("IsGeminiEndpoint(%q) = %v, want %v", tc.ep, got, tc.want)
		}
	}
}

func TestGeminiClientChat(t *testing.T) {
	var gotPath, gotKey string
	var gotReq geminiRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-goog-api-key")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Fatal(err)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"content": map[string]any{
						"parts": []any{
							map[string]any{"text": "internal thought", "thought": true},
							map[string]any{"text": "Action: todo\nSummary: Sign the lease by Friday."},
						},
					},
				},
			},
		})
	}))
	defer srv.Close()

	c := &GeminiClient{
		Endpoint:  srv.URL + "/v1beta",
		Model:     "gemini-2.5-flash",
		APIKey:    "secret-key",
		Reasoning: "none",
	}
	out, err := c.Chat(context.Background(), []Message{
		{Role: "system", Content: "Summarize mail."},
		{Role: "user", Content: "Please sign by Friday."},
	}, 160)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if out != "Action: todo\nSummary: Sign the lease by Friday." {
		t.Fatalf("out = %q", out)
	}
	if gotPath != "/v1beta/models/gemini-2.5-flash:generateContent" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotKey != "secret-key" {
		t.Fatalf("x-goog-api-key = %q", gotKey)
	}
	if gotReq.SystemInstruction == nil || gotReq.SystemInstruction.Parts[0].Text != "Summarize mail." {
		t.Fatalf("systemInstruction = %+v", gotReq.SystemInstruction)
	}
	if len(gotReq.Contents) != 1 || gotReq.Contents[0].Role != "user" {
		t.Fatalf("contents = %+v", gotReq.Contents)
	}
	if gotReq.GenerationConfig.MaxOutputTokens != 160 {
		t.Fatalf("maxOutputTokens = %d", gotReq.GenerationConfig.MaxOutputTokens)
	}
	if gotReq.GenerationConfig.ThinkingConfig == nil || *gotReq.GenerationConfig.ThinkingConfig.ThinkingBudget != 0 {
		t.Fatalf("thinkingConfig = %+v", gotReq.GenerationConfig.ThinkingConfig)
	}
}

func TestGeminiClientEnvKeyAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "env-key" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":{"message":"bad key"}}`))
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{"content": map[string]any{"parts": []any{map[string]any{"text": "ok"}}}},
			},
		})
	}))
	defer srv.Close()

	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	c := &GeminiClient{Endpoint: srv.URL, Model: "models/gemini-2.0-flash"}
	if _, err := c.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, 50); err == nil || !strings.Contains(err.Error(), "API key not set") {
		t.Fatalf("expected missing key error, got %v", err)
	}

	t.Setenv("GEMINI_API_KEY", "env-key")
	out, err := c.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, 50)
	if err != nil || out != "ok" {
		t.Fatalf("env key Chat = %q, %v", out, err)
	}

	c.APIKey = "wrong"
	if _, err := c.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, 50); err == nil || !strings.Contains(err.Error(), "bad key") {
		t.Fatalf("expected HTTP error, got %v", err)
	}
}
