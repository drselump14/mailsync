// Package todoist turns mail made a todo into Todoist tasks and back: a
// task per mail (the model's line as its title, sender, subject and date
// in its description, a due date when the line names one), linked by
// Message-ID; a task completed in Todoist completes the mail (unstarred,
// archived), and a mail completed in mailsync closes its task.
package todoist

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/secret"
)

// DefaultAPI is Todoist's API (v1; the REST v2 one is gone).
const DefaultAPI = "https://api.todoist.com/api/v1"

// Client talks to the Todoist API.
type Client struct {
	Token string
	API   string
	HTTP  *http.Client
}

// New is a client for cfg's token (todoist.token_cmd, else the keychain
// item todoist:token, else the token the todoist CLI keeps in
// ~/.config/todoist/config.json).
func New(cfg config.Todoist) (*Client, error) {
	tok, err := token(cfg)
	if err != nil {
		return nil, err
	}
	api := cfg.API
	if api == "" {
		api = DefaultAPI
	}
	return &Client{Token: tok, API: strings.TrimRight(api, "/"), HTTP: &http.Client{Timeout: 20 * time.Second}}, nil
}

func token(cfg config.Todoist) (string, error) {
	if cfg.TokenCmd != "" {
		out, err := exec.Command("sh", "-c", cfg.TokenCmd).Output()
		if err != nil {
			return "", fmt.Errorf("todoist token_cmd: %w", err)
		}
		return strings.TrimSpace(string(out)), nil
	}
	if t, err := secret.Get("todoist:token"); err == nil && t != "" {
		return t, nil
	}
	home, _ := os.UserHomeDir()
	if b, err := os.ReadFile(filepath.Join(home, ".config", "todoist", "config.json")); err == nil {
		var c struct {
			Token string `json:"token"`
		}
		if json.Unmarshal(b, &c) == nil && c.Token != "" {
			return c.Token, nil
		}
	}
	return "", errors.New("no Todoist token: set todoist.token_cmd or the keychain item todoist:token")
}

// Task is a task to create.
type Task struct {
	Content     string `json:"content"`
	Description string `json:"description,omitempty"`
	DueString   string `json:"due_string,omitempty"`
	DueLang     string `json:"due_lang,omitempty"`
}

func (c *Client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.API+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.HTTP.Do(req)
}

func apiErr(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return fmt.Errorf("todoist: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
}

// Create adds a task to the Inbox and returns its id. A due date Todoist
// cannot read is dropped rather than failing the task.
func (c *Client) Create(ctx context.Context, t Task) (string, error) {
	resp, err := c.do(ctx, http.MethodPost, "/tasks", t)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusBadRequest && t.DueString != "" {
		t.DueString, t.DueLang = "", ""
		return c.Create(ctx, t)
	}
	if resp.StatusCode/100 != 2 {
		return "", apiErr(resp)
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.ID == "" {
		return "", fmt.Errorf("todoist: no task id in the reply (%v)", err)
	}
	return out.ID, nil
}

// Close completes a task (one already gone is fine).
func (c *Client) Close(ctx context.Context, id string) error {
	resp, err := c.do(ctx, http.MethodPost, "/tasks/"+url.PathEscape(id)+"/close", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 || resp.StatusCode == http.StatusNotFound {
		return nil
	}
	return apiErr(resp)
}

// Done reports whether a task was completed (or deleted) in Todoist.
func (c *Client) Done(ctx context.Context, id string) (bool, error) {
	resp, err := c.do(ctx, http.MethodGet, "/tasks/"+url.PathEscape(id), nil)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return true, nil
	}
	if resp.StatusCode/100 != 2 {
		return false, apiErr(resp)
	}
	var t struct {
		Checked     bool    `json:"checked"`
		IsCompleted bool    `json:"is_completed"`
		IsDeleted   bool    `json:"is_deleted"`
		CompletedAt *string `json:"completed_at"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&t); err != nil {
		return false, fmt.Errorf("todoist: %w", err)
	}
	return t.Checked || t.IsCompleted || t.IsDeleted || (t.CompletedAt != nil && *t.CompletedAt != ""), nil
}

var dueRe = regexp.MustCompile(`(?i)\b(?:by|before|until|due|on)\s+((?:the\s+)?(?:today|tonight|tomorrow|this\s+week|next\s+week|end\s+of\s+(?:the\s+)?(?:day|week|month)|(?:next\s+|this\s+)?(?:monday|tuesday|wednesday|thursday|friday|saturday|sunday)|(?:jan|feb|mar|apr|may|jun|jul|aug|sep|sept|oct|nov|dec)[a-z]*\.?\s+\d{1,2}(?:st|nd|rd|th)?|\d{1,2}(?:st|nd|rd|th)?\s+(?:of\s+)?(?:jan|feb|mar|apr|may|jun|jul|aug|sep|sept|oct|nov|dec)[a-z]*|\d{4}-\d{2}-\d{2}|\d{1,2}/\d{1,2}))\b`)

// DueFrom is the due date a summary line names ("by Friday", "before Dec
// 10"), for Todoist to read; "" when it names none.
func DueFrom(line string) string {
	m := dueRe.FindStringSubmatch(line)
	if m == nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(m[1]), "the ")
}

// Link ties a mail to its task.
type Link struct {
	TaskID    string    `json:"task_id"`
	Account   string    `json:"account"`
	MessageID string    `json:"message_id"`
	Subject   string    `json:"subject,omitempty"`
	At        time.Time `json:"at"`
}

// Key is a mail's key in Links.
func Key(account, msgid string) string { return account + "\x00" + strings.Trim(msgid, "<>") }

// Links is the mail ↔ task file, shared by the reader (which adds) and
// the daemon (which completes): each change reads the file afresh.
type Links struct {
	Path string
	mu   sync.Mutex
}

// LinksPath is where the links are kept, next to the index.
func LinksPath(cfg *config.Config) string {
	return filepath.Join(filepath.Dir(cfg.Index.Path), "todoist.json")
}

// All is every link, by Key.
func (l *Links) All() map[string]Link {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.load()
}

func (l *Links) load() map[string]Link {
	m := map[string]Link{}
	if b, err := os.ReadFile(l.Path); err == nil {
		json.Unmarshal(b, &m)
	}
	return m
}

func (l *Links) save(m map[string]Link) error {
	b, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l.Path), 0o700); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", l.Path, os.Getpid())
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, l.Path)
}

// Put adds or replaces the link of a mail.
func (l *Links) Put(k Link) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	m := l.load()
	m[Key(k.Account, k.MessageID)] = k
	return l.save(m)
}

// Get is the link of a mail, if it has one.
func (l *Links) Get(account, msgid string) (Link, bool) {
	k, ok := l.All()[Key(account, msgid)]
	return k, ok
}

// Delete drops the link of a mail.
func (l *Links) Delete(account, msgid string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	m := l.load()
	delete(m, Key(account, msgid))
	return l.save(m)
}
