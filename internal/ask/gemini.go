package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	// DefaultGeminiEndpoint is the Google Gemini REST API base URL.
	DefaultGeminiEndpoint = "https://generativelanguage.googleapis.com/v1beta"
	// DefaultGeminiModel is used when no model is configured for Gemini.
	DefaultGeminiModel = "gemini-3.5-flash-lite"
)

// IsGeminiEndpoint reports whether endpoint targets the native Gemini REST API
// (either the shorthand "gemini" or generativelanguage.googleapis.com without /openai).
func IsGeminiEndpoint(endpoint string) bool {
	ep := strings.ToLower(strings.TrimSpace(endpoint))
	if ep == "gemini" {
		return true
	}
	return strings.Contains(ep, "generativelanguage.googleapis.com") && !strings.Contains(ep, "/openai")
}

// GeminiClient talks to Google's Gemini generateContent REST API.
type GeminiClient struct {
	Endpoint  string // base URL; "" or "gemini" uses DefaultGeminiEndpoint
	Model     string // "" uses DefaultGeminiModel
	APIKey    string // x-goog-api-key; "" falls back to GEMINI_API_KEY / GOOGLE_API_KEY
	HTTP      *http.Client
	Reasoning string // "none" disables thinking budget on Gemini 2.5+ models
}

func (c *GeminiClient) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

// ResolveModel fills default Endpoint and Model when unset.
func (c *GeminiClient) ResolveModel(_ context.Context) error {
	if c.Endpoint == "" || strings.EqualFold(strings.TrimSpace(c.Endpoint), "gemini") {
		c.Endpoint = DefaultGeminiEndpoint
	}
	if c.Model == "" {
		c.Model = DefaultGeminiModel
	}
	return nil
}

func (c *GeminiClient) apiKey() string {
	if k := strings.TrimSpace(c.APIKey); k != "" {
		return k
	}
	if k := strings.TrimSpace(os.Getenv("GEMINI_API_KEY")); k != "" {
		return k
	}
	return strings.TrimSpace(os.Getenv("GOOGLE_API_KEY"))
}

type geminiPart struct {
	Text    string `json:"text"`
	Thought bool   `json:"thought,omitempty"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiThinkingConfig struct {
	ThinkingBudget *int `json:"thinkingBudget,omitempty"`
}

type geminiGenerationConfig struct {
	Temperature     float64               `json:"temperature"`
	MaxOutputTokens int                   `json:"maxOutputTokens,omitempty"`
	ThinkingConfig  *geminiThinkingConfig `json:"thinkingConfig,omitempty"`
}

type geminiRequest struct {
	SystemInstruction *geminiContent         `json:"systemInstruction,omitempty"`
	Contents          []geminiContent        `json:"contents"`
	GenerationConfig  geminiGenerationConfig `json:"generationConfig"`
}

// Chat sends msgs to Gemini generateContent and returns the model's text reply.
func (c *GeminiClient) Chat(ctx context.Context, msgs []Message, maxTokens int) (string, error) {
	if err := c.ResolveModel(ctx); err != nil {
		return "", err
	}
	key := c.apiKey()
	if key == "" {
		return "", fmt.Errorf("Gemini API key not set (configure api_key_cmd, api_key, or GEMINI_API_KEY)")
	}

	var sysParts []geminiPart
	var contents []geminiContent
	for _, m := range msgs {
		if m.Role == "system" {
			sysParts = append(sysParts, geminiPart{Text: m.Content})
			continue
		}
		role := "user"
		if m.Role == "assistant" {
			role = "model"
		}
		contents = append(contents, geminiContent{
			Role:  role,
			Parts: []geminiPart{{Text: m.Content}},
		})
	}

	reqBody := geminiRequest{
		Contents: contents,
		GenerationConfig: geminiGenerationConfig{
			Temperature:     0,
			MaxOutputTokens: maxTokens,
		},
	}
	if len(sysParts) > 0 {
		reqBody.SystemInstruction = &geminiContent{Parts: sysParts}
	}
	model := strings.TrimPrefix(c.Model, "models/")
	if strings.EqualFold(c.Reasoning, "none") && strings.Contains(model, "2.5") {
		zero := 0
		reqBody.GenerationConfig.ThinkingConfig = &geminiThinkingConfig{ThinkingBudget: &zero}
	}

	data, err := json.Marshal(reqBody)
	if err != nil {
		return "", err
	}

	endpoint := strings.TrimRight(c.Endpoint, "/") + "/models/" + url.PathEscape(model) + ":generateContent"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", key)

	resp, err := c.http().Do(req)
	if err != nil {
		return "", fmt.Errorf("Gemini API %s: %w", c.Endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return "", fmt.Errorf("Gemini API: HTTP %d: %s", resp.StatusCode, apiError(msg))
	}

	var out struct {
		Candidates []struct {
			Content geminiContent `json:"content"`
		} `json:"candidates"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("Gemini reply: %w", err)
	}
	if len(out.Candidates) == 0 {
		return "", fmt.Errorf("Gemini reply has no candidates")
	}

	var reply strings.Builder
	for _, p := range out.Candidates[0].Content.Parts {
		if !p.Thought {
			reply.WriteString(p.Text)
		}
	}
	if reply.Len() == 0 {
		return "", fmt.Errorf("Gemini reply has no text")
	}
	return reply.String(), nil
}
