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
	"github.com/drselump14/mailsync/internal/newsletter"
)

// Chatter is the LLM (ask.Client).
type Chatter interface {
	Chat(ctx context.Context, msgs []ask.Message, maxTokens int) (string, error)
}

// MaxBody is how much of a message's text the model reads.
const MaxBody = 2000

var (
	quoted = regexp.MustCompile(`(?m)^>.*$`)
	spaces = regexp.MustCompile(`[ \t]+`)
	blank  = regexp.MustCompile(`\n{3,}`)
	urls   = regexp.MustCompile(`https?://\S{40,}`)
)

// Text is what the model is given of a raw message: sender, subject and
// the start of the text, without quoted replies and long links.
func Text(data []byte) string { return text(data, MaxBody) }

func text(data []byte, maxBody int) string {
	d, names := msginfo.Readable(data, 64<<10)
	body := quoted.ReplaceAllString(d.Body, "")
	body = urls.ReplaceAllString(body, "<link>")
	body = blank.ReplaceAllString(spaces.ReplaceAllString(body, " "), "\n\n")
	body = strings.TrimSpace(body)
	if r := []rune(body); len(r) > maxBody {
		body = string(r[:maxBody]) + " …"
	}
	s := fmt.Sprintf("From: %s\nSubject: %s\n", d.From, d.Subject)
	if newsletter.Detect(data).Method() != "" {
		s += "Unsubscribe: yes\n"
	}
	if len(names) > 0 {
		s += "Attachments: " + strings.Join(names, ", ") + "\n"
	}
	return s + "\n" + body
}

// Actions a summed-up mail can be given (Line.Action).
const (
	Archive = "archive"     // nothing to do: the line says it all
	Open    = "open"        // worth reading in full
	Todo    = "todo"        // asks the reader to do something
	Unsub   = "unsubscribe" // marketing the reader can unsubscribe from
	Spam    = "spam"        // scam, phishing, junk
)

// Line is one mail summed up: a sentence and the next step suggested.
type Line struct {
	Action string // Archive, Open, Todo, Unsub, Spam, or "" when the model gave none
	Text   string
}

// Mail sums up one message (Text) in a sentence, in lang, and suggests
// what to do with it.
func Mail(ctx context.Context, c Chatter, lang, text string) (Line, error) {
	out, err := c.Chat(ctx, []ask.Message{
		{Role: "system", Content: "You sort a busy reader's email. Answer in exactly two lines and nothing else:\n\n" +
			"Action: archive | open | todo | unsubscribe | spam\n" +
			"Summary: <one short sentence in " + lang + ", at most 25 words>\n\n" +
			"Action todo: the email asks the reader to reply, decide, pay, sign, attend or meet a deadline. " +
			"Action open: a personal or important email worth reading in full, with nothing to do. " +
			"Action archive: newsletters, automatic notifications, receipts, and anything the summary covers. " +
			"Action unsubscribe: advertising and sales promotions, only when the email shows 'Unsubscribe: yes'. " +
			"Action spam: scams, phishing (asks for a password, payment or personal data with urgency), and junk from unknown senders. " +
			"In the summary use only facts written in the email; never invent dates, times or tasks. " +
			"If the email asks the reader to do something, say what and by when, as written. " +
			"No quotes, do not repeat the sender's name."},
		{Role: "user", Content: text},
	}, 160)
	return parseLine(out), err
}

// parseLine reads the "Action:" and "Summary:" lines of a reply; a reply
// without them is taken as the summary alone.
func parseLine(out string) Line {
	var l Line
	var rest []string
	for _, ln := range strings.Split(stripThink(out), "\n") {
		t := strings.TrimSpace(strings.ReplaceAll(ln, "**", ""))
		low := strings.ToLower(t)
		switch {
		case strings.HasPrefix(low, "action:"):
			a := strings.Trim(strings.ToLower(strings.TrimSpace(t[len("action:"):])), ".*` ")
			for _, v := range []string{Todo, Open, Archive, Unsub, Spam} {
				if strings.HasPrefix(a, v) {
					l.Action = v
				}
			}
		case strings.HasPrefix(low, "summary:"):
			l.Text = clean(t[len("summary:"):])
		case t != "":
			rest = append(rest, t)
		}
	}
	if l.Text == "" {
		l.Text = clean(strings.Join(rest, " "))
	}
	return l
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

// Cache keeps summaries by Message-ID and model, in a JSON file shared by
// the daemon (which sums up new mail as it comes) and the reader: it is
// read again when the file changes and merged into before each write.
type Cache struct {
	path  string
	mu    sync.Mutex
	m     map[string]entry
	mtime time.Time
}

type entry struct {
	Text   string `json:"text"`
	Action string `json:"action,omitempty"`
	At     int64  `json:"at"`
}

// maxCache: older summaries are dropped beyond this many.
const maxCache = 5000

// OpenCache loads the cache at path (missing: empty).
func OpenCache(path string) *Cache {
	c := &Cache{path: path, m: map[string]entry{}}
	c.mu.Lock()
	c.refresh()
	c.mu.Unlock()
	return c
}

// refresh merges in what another process wrote since; caller holds mu.
func (c *Cache) refresh() {
	fi, err := os.Stat(c.path)
	if err != nil || fi.ModTime().Equal(c.mtime) {
		return
	}
	b, err := os.ReadFile(c.path)
	if err != nil {
		return
	}
	var disk map[string]entry
	if json.Unmarshal(b, &disk) != nil {
		return
	}
	for k, e := range disk {
		if e.At >= c.m[k].At {
			c.m[k] = e
		}
	}
	c.mtime = fi.ModTime()
}

// version changes when the prompts do, so older summaries are redone.
const version = "5"

func key(model, id string) string { return version + "\x00" + model + "\x00" + id }

// Get returns the summary of message id by model.
func (c *Cache) Get(model, id string) (Line, bool) {
	if id == "" {
		return Line{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key(model, id)]
	if !ok {
		c.refresh()
		e, ok = c.m[key(model, id)]
	}
	return Line{Action: e.Action, Text: e.Text}, ok
}

// Put stores a summary and writes the file.
func (c *Cache) Put(model, id string, l Line) error {
	if id == "" || l.Text == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refresh()
	c.m[key(model, id)] = entry{Text: l.Text, Action: l.Action, At: time.Now().Unix()}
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
	tmp := fmt.Sprintf("%s.%d.tmp", c.path, os.Getpid())
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, c.path); err != nil {
		return err
	}
	if fi, err := os.Stat(c.path); err == nil {
		c.mtime = fi.ModTime()
	}
	return nil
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
