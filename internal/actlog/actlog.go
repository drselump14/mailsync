// Package actlog keeps what the reader did with each mail (archived it,
// opened it, made it a todo, replied, unsubscribed, marked it spam...),
// with what the model had suggested, one JSON line per action in a file
// on this machine. It is the history smarter suggestions learn from: by
// sender, by domain, by category, and how often the model is followed.
package actlog

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Actions.
const (
	Archive     = "archive"
	Todo        = "todo"
	Done        = "done" // a todo completed
	Open        = "open"
	Unsubscribe = "unsubscribe"
	Spam        = "spam"
	Read        = "read"
	Unread      = "unread"
	Reply       = "reply"
	ReplyAll    = "reply_all"
	Forward     = "forward"
	Star        = "star"
	Unstar      = "unstar"
	Calendar    = "calendar" // its event added to the calendar
	Undo        = "undo"     // the AI's last step on it taken back (mailsync mcp)
)

// Event is one action on one mail.
type Event struct {
	At        time.Time `json:"at"`
	Action    string    `json:"action"`
	Source    string    `json:"source"`              // "summary" (the summary was shown), "list", "reading"
	Suggested string    `json:"suggested,omitempty"` // the model's suggestion, when there was one
	ByModel   bool      `json:"by_model,omitempty"`  // Suggested is the model's (not the category's fallback)
	Accepted  bool      `json:"accepted,omitempty"`  // taken with y: the suggestion as is
	Changed   bool      `json:"changed,omitempty"`   // the reader changed the suggestion (←/→) before taking it

	Account   string  `json:"account"`
	Folder    string  `json:"folder,omitempty"` // "" = INBOX
	MessageID string  `json:"message_id,omitempty"`
	From      string  `json:"from,omitempty"` // address, lower case
	Domain    string  `json:"domain,omitempty"`
	ListID    string  `json:"list_id,omitempty"`
	Subject   string  `json:"subject,omitempty"`
	Category  string  `json:"category,omitempty"` // important, bulk
	Why       string  `json:"why,omitempty"`      // the triage rule
	Unread    bool    `json:"unread,omitempty"`   // before the action
	AgeHours  float64 `json:"age_hours,omitempty"`
	Summary   string  `json:"summary,omitempty"` // the model's line
}

// Log appends events to a JSONL file.
type Log struct {
	Path string
	mu   sync.Mutex
}

// Add appends e (At filled when zero; Domain from From).
func (l *Log) Add(e Event) error {
	if l == nil || l.Path == "" {
		return nil
	}
	if e.At.IsZero() {
		e.At = time.Now()
	}
	e.From = strings.ToLower(e.From)
	if e.Domain == "" {
		if _, d, ok := strings.Cut(e.From, "@"); ok {
			e.Domain = d
		}
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(l.Path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(l.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Load reads every event (lines that do not parse are skipped).
func Load(path string) ([]Event, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Action != "" {
			out = append(out, e)
		}
	}
	return out, sc.Err()
}

// Tally counts actions, e.g. by sender: what was done with its mail.
type Tally map[string]map[string]int

// By groups events by key (From, Domain, ListID...), skipping empty keys.
func By(events []Event, key func(Event) string) Tally {
	t := Tally{}
	for _, e := range events {
		k := key(e)
		if k == "" {
			continue
		}
		if t[k] == nil {
			t[k] = map[string]int{}
		}
		t[k][e.Action]++
	}
	return t
}
