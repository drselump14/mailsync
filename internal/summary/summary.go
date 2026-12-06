// Package summary has a local LLM (Osaurus, Ollama: any OpenAI-compatible
// API) sum up mail: one line per message, then an overview of them. The
// mail's text is sent to the endpoint, so it is meant for a model running
// on this machine.
package summary

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/drselump14/mailsync/internal/ask"
	"github.com/drselump14/mailsync/internal/msginfo"
)

// Chatter is the LLM (ask.Client).
type Chatter interface {
	Chat(ctx context.Context, msgs []ask.Message, maxTokens int) (string, error)
}

// MaxBody is how much of a message's text the model reads.
const MaxBody = 3000

var (
	quoted = regexp.MustCompile(`(?m)^>.*$`)
	spaces = regexp.MustCompile(`[ \t]+`)
	blank  = regexp.MustCompile(`\n{3,}`)
	urls   = regexp.MustCompile(`https?://\S{40,}`)
)

// Text is what the model is given of a raw message: sender, subject and
// the start of the text, without quoted replies and long links.
func Text(data []byte) string {
	d, names := msginfo.Readable(data, 64<<10)
	body := quoted.ReplaceAllString(d.Body, "")
	body = urls.ReplaceAllString(body, "<link>")
	body = blank.ReplaceAllString(spaces.ReplaceAllString(body, " "), "\n\n")
	body = strings.TrimSpace(body)
	if r := []rune(body); len(r) > MaxBody {
		body = string(r[:MaxBody]) + " …"
	}
	s := fmt.Sprintf("From: %s\nSubject: %s\n", d.From, d.Subject)
	if len(names) > 0 {
		s += "Attachments: " + strings.Join(names, ", ") + "\n"
	}
	return s + "\n" + body
}

// Mail sums up one message (Text) in a sentence, in lang.
func Mail(ctx context.Context, c Chatter, lang, text string) (string, error) {
	out, err := c.Chat(ctx, []ask.Message{
		{Role: "system", Content: "Summarize the email in one short sentence in " + lang + " (at most 25 words). " +
			"Use only facts written in the email; never invent dates, times or tasks. " +
			"If the email asks the reader to do something, say what and by when, as written. " +
			"No preamble, no quotes, do not repeat the sender's name."},
		{Role: "user", Content: text},
	}, 120)
	return clean(out), err
}

// Overview sums up many one-line summaries ("[important] sender —
// summary") in lang: a few sentences, then what needs the reader.
func Overview(ctx context.Context, c Chatter, lang string, lines []string) (string, error) {
	out, err := c.Chat(ctx, []ask.Message{
		{Role: "system", Content: "You brief a busy reader on their unread email, in " + lang + ". " +
			"Each input line is one email: [important] or [bulk], the sender, then a summary. " +
			"Answer in exactly this form and nothing else:\n\n" +
			"Overview: <2-3 short sentences about all the mail together, not one by one>\n" +
			"Needs you:\n" +
			"- <what to do> (<sender>)\n\n" +
			"List under 'Needs you:' only mail that asks the reader to reply, decide, pay, sign or meet a deadline; " +
			"one '- ' item each, at most 6. Advertising, sales, newsletters and automatic notifications never need the reader. " +
			"If nothing needs them, write '- nothing'. Use only facts in the lines; never invent dates, times or tasks. " +
			"Plain text, no markdown."},
		{Role: "user", Content: strings.Join(lines, "\n")},
	}, 400)
	return tidy(stripThink(out)), err
}

// tidy keeps one "Needs you:" section, its items one per line.
func tidy(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "**", ""))
	i := strings.Index(strings.ToLower(s), "needs you:")
	if i < 0 {
		return strings.TrimSpace(strings.TrimPrefix(s, "Overview:"))
	}
	head, rest := strings.TrimSpace(s[:i]), s[i+len("needs you:"):]
	head = strings.TrimSpace(strings.TrimPrefix(head, "Overview:"))
	var items []string
	seen := map[string]bool{}
	for _, it := range strings.Split(strings.ReplaceAll(rest, "\n", " "), " - ") {
		it = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(it), "-"))
		if low := strings.ToLower(it); it == "" || low == "nothing" || seen[low] || strings.HasPrefix(low, "needs you") {
			continue
		}
		seen[strings.ToLower(it)] = true
		items = append(items, "- "+it)
	}
	if len(items) == 0 {
		items = []string{"- nothing"}
	}
	return head + "\n\nNeeds you:\n" + strings.Join(items, "\n")
}

var think = regexp.MustCompile(`(?s)<think>.*?</think>`)

func stripThink(s string) string { return think.ReplaceAllString(s, "") }

func clean(s string) string {
	s = strings.TrimSpace(stripThink(s))
	s = strings.Join(strings.Fields(s), " ")
	return strings.Trim(s, `"`)
}

// Cache keeps summaries by Message-ID and model, in a JSON file.
type Cache struct {
	path string
	mu   sync.Mutex
	m    map[string]entry
}

type entry struct {
	Text string `json:"text"`
	At   int64  `json:"at"`
}

// maxCache: older summaries are dropped beyond this many.
const maxCache = 5000

// OpenCache loads the cache at path (missing: empty).
func OpenCache(path string) *Cache {
	c := &Cache{path: path, m: map[string]entry{}}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &c.m)
	}
	return c
}

// version changes when the prompts do, so older summaries are redone.
const version = "3"

func key(model, id string) string { return version + "\x00" + model + "\x00" + id }

// Get returns the summary of message id by model.
func (c *Cache) Get(model, id string) (string, bool) {
	if id == "" {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key(model, id)]
	return e.Text, ok
}

// Put stores a summary and writes the file.
func (c *Cache) Put(model, id, text string) error {
	if id == "" || text == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[key(model, id)] = entry{Text: text, At: time.Now().Unix()}
	if len(c.m) > maxCache { // drop the oldest tenth
		var oldest []int64
		for _, e := range c.m {
			oldest = append(oldest, e.At)
		}
		cut := nth(oldest, len(oldest)/10)
		for k, e := range c.m {
			if e.At <= cut {
				delete(c.m, k)
			}
		}
	}
	b, err := json.Marshal(c.m)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}

// nth is the n-th smallest value (n from 0).
func nth(v []int64, n int) int64 {
	for i := 0; i <= n && i < len(v); i++ { // partial selection sort: n is small
		m := i
		for j := i + 1; j < len(v); j++ {
			if v[j] < v[m] {
				m = j
			}
		}
		v[i], v[m] = v[m], v[i]
	}
	return v[min(n, len(v)-1)]
}
