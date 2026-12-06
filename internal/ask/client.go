// Package ask finds mail from a question: an LLM rewrites the question
// into keyword searches in the language the mail is written in, and
// mailsync's own index runs them. The LLM sees only the question and the
// account names, never mail, so a remote one (DeepSeek) is fine too.
//
// The LLM is any OpenAI-compatible chat API (Osaurus, Ollama, LM Studio,
// llama.cpp server, DeepSeek).
package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client talks to an OpenAI-compatible /v1 API.
type Client struct {
	Endpoint string // base URL, e.g. http://localhost:1337/v1
	Model    string // "" = the first model the endpoint lists
	APIKey   string // bearer token; "" = none
	HTTP     *http.Client
	// Reasoning is sent as reasoning_effort when set: "none" stops a
	// thinking model (qwen3:8b on Ollama) from thinking before it answers.
	Reasoning string
}

// Message is one chat message.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	// Generous: the first call may load the model (10-20 s on a laptop).
	return &http.Client{Timeout: 2 * time.Minute}
}

func (c *Client) auth(req *http.Request) {
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
}

func (c *Client) url(path string) string {
	return strings.TrimRight(c.Endpoint, "/") + path
}

// ResolveModel fills Model from the endpoint's model list when it's empty.
func (c *Client) ResolveModel(ctx context.Context) error {
	if c.Model != "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/models"), nil)
	if err != nil {
		return err
	}
	c.auth(req)
	resp, err := c.http().Do(req)
	if err != nil {
		return fmt.Errorf("LLM endpoint %s: %w (is it running?)", c.Endpoint, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("LLM endpoint %s/models: HTTP %d", c.Endpoint, resp.StatusCode)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return fmt.Errorf("LLM endpoint %s/models: %w", c.Endpoint, err)
	}
	for _, m := range list.Data {
		// Osaurus lists Apple's on-device model as "foundation": its
		// context is too small for mail, so prefer a real one.
		if m.ID != "" && m.ID != "foundation" {
			c.Model = m.ID
			return nil
		}
	}
	return fmt.Errorf("LLM endpoint %s lists no usable model; set ask.model", c.Endpoint)
}

type chatRequest struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	Temperature float64   `json:"temperature"`
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Reasoning   string    `json:"reasoning_effort,omitempty"`
}

type chatChoice struct {
	Message struct {
		Content string `json:"content"`
	} `json:"message"`
}

func (c *Client) post(ctx context.Context, body chatRequest) (*http.Response, error) {
	if err := c.ResolveModel(ctx); err != nil {
		return nil, err
	}
	body.Model, body.Reasoning = c.Model, c.Reasoning
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url("/chat/completions"), bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	c.auth(req)
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, fmt.Errorf("LLM endpoint %s: %w", c.Endpoint, err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("LLM endpoint: HTTP %d: %s", resp.StatusCode, apiError(msg))
	}
	return resp, nil
}

func apiError(body []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error.Message != "" {
		return e.Error.Message
	}
	return strings.TrimSpace(string(body))
}

// Chat returns the model's whole reply.
func (c *Client) Chat(ctx context.Context, msgs []Message, maxTokens int) (string, error) {
	resp, err := c.post(ctx, chatRequest{Messages: msgs, MaxTokens: maxTokens})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		Choices []chatChoice `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("LLM reply: %w", err)
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("LLM reply has no choices")
	}
	return out.Choices[0].Message.Content, nil
}
