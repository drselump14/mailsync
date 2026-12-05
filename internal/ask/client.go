// Package ask answers questions from your mail with a local LLM: the
// model rewrites the question into searches, mailsync's own index finds
// the mail, and the model answers from those messages, citing them.
//
// The LLM is any OpenAI-compatible chat API (Osaurus, Ollama, LM Studio,
// llama.cpp server). Nothing leaves the machine unless the endpoint does.
package ask

import (
	"bufio"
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
	HTTP     *http.Client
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
	// Generous: the first call may load the model (10-20 s on a laptop),
	// and long answers stream for a while.
	return &http.Client{Timeout: 5 * time.Minute}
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
	Stream      bool      `json:"stream"`
}

type chatChoice struct {
	Message struct {
		Content string `json:"content"`
	} `json:"message"`
	Delta struct {
		Content string `json:"content"`
	} `json:"delta"`
}

func (c *Client) post(ctx context.Context, body chatRequest) (*http.Response, error) {
	if err := c.ResolveModel(ctx); err != nil {
		return nil, err
	}
	body.Model = c.Model
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url("/chat/completions"), bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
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

// Stream writes the reply to w as it's generated and returns the whole text.
func (c *Client) Stream(ctx context.Context, msgs []Message, maxTokens int, w io.Writer) (string, error) {
	resp, err := c.post(ctx, chatRequest{Messages: msgs, MaxTokens: maxTokens, Stream: true})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var all strings.Builder
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		line = strings.TrimSpace(line)
		if line == "[DONE]" {
			break
		}
		var chunk struct {
			Choices []chatChoice `json:"choices"`
			Error   *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(line), &chunk) != nil {
			continue
		}
		if chunk.Error != nil {
			return all.String(), fmt.Errorf("LLM stream: %s", chunk.Error.Message)
		}
		// Some servers send progress chunks with no choices (Osaurus prefill).
		for _, ch := range chunk.Choices {
			if t := ch.Delta.Content; t != "" {
				all.WriteString(t)
				if _, err := io.WriteString(w, t); err != nil {
					return all.String(), err
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return all.String(), fmt.Errorf("LLM stream: %w", err)
	}
	return all.String(), nil
}
