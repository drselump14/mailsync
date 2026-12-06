package summary

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/drselump14/mailsync/internal/ask"
	"github.com/drselump14/mailsync/internal/config"
)

// DefaultEndpoint is Osaurus (osaurus serve).
const DefaultEndpoint = "http://localhost:1337/v1"

// Summer sums up mail with the configured model, through the cache: the
// reader (S) and the daemon (new mail) share one.
type Summer struct {
	Cfg   config.Summary
	Cache *Cache

	mu     sync.Mutex
	client Chatter
	model  string
}

// New is a Summer for cfg, its cache at cachePath.
func New(cfg config.Summary, cachePath string) *Summer {
	return &Summer{Cfg: cfg, Cache: OpenCache(cachePath)}
}

// Lang is the language of the summaries.
func (s *Summer) Lang() string {
	if s.Cfg.Language != "" {
		return s.Cfg.Language
	}
	return "English"
}

// Max is how many mails are summed up at once.
func (s *Summer) Max() int {
	if s.Cfg.Max > 0 {
		return s.Cfg.Max
	}
	return 40
}

// SetClient replaces the LLM (tests).
func (s *Summer) SetClient(c Chatter, model string) {
	s.mu.Lock()
	s.client, s.model = c, model
	s.mu.Unlock()
}

// LLM is the model, resolved on first use (the endpoint's first model when
// none is configured).
func (s *Summer) LLM(ctx context.Context) (Chatter, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client == nil {
		ep := s.Cfg.Endpoint
		if ep == "" {
			ep = DefaultEndpoint
		}
		c := &ask.Client{Endpoint: ep, Model: s.Cfg.Model}
		if err := c.ResolveModel(ctx); err != nil {
			return nil, "", err
		}
		s.client, s.model = c, c.Model
	}
	return s.client, s.model, nil
}

// Model is the model in use, or the configured one before the first call.
func (s *Summer) Model() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.model != "" {
		return s.model
	}
	return s.Cfg.Model
}

// Cached is the summary of message id, if there is one already.
func (s *Summer) Cached(id string) (Line, bool) {
	m := s.Model()
	if m == "" {
		return Line{}, false
	}
	return s.Cache.Get(m, id)
}

// ErrMoved: the file is gone (archived or renamed since it was listed).
var ErrMoved = errors.New("moved since listed")

// Mail sums up the message id at path, from the cache when it can.
func (s *Summer) Mail(ctx context.Context, id, path string) (Line, error) {
	c, model, err := s.LLM(ctx)
	if err != nil {
		return Line{}, err
	}
	if l, ok := s.Cache.Get(model, id); ok {
		return l, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Line{}, ErrMoved
	}
	l, err := Mail(ctx, c, s.Lang(), Text(data))
	if err == nil {
		s.Cache.Put(model, id, l)
	}
	return l, err
}

// IsDown tells an endpoint that is not running from a failed call.
func IsDown(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) || strings.Contains(err.Error(), "connection refused")
}

// CachePath is where the summaries are kept, next to the search index.
func CachePath(cfg *config.Config) string {
	return filepath.Join(filepath.Dir(cfg.Index.Path), "summaries.json")
}

// OvItem is one mail summed up, as the overview is given it.
type OvItem struct {
	ID        string
	From      string // display name
	Important bool
	Line      Line
}

// overviewInput is the lines the overview is made from, and a key for
// the set (the order the list shows them in does not change it).
func overviewInput(items []OvItem) ([]string, string) {
	items = append([]OvItem(nil), items...)
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	var lines []string
	h := sha256.New()
	for _, it := range items {
		if it.Line.Text == "" {
			continue
		}
		cat := "[bulk] "
		if it.Important {
			cat = "[important] "
		}
		lines = append(lines, cat+it.From+" — "+it.Line.Text)
		fmt.Fprintf(h, "%s\x00%v\x00%s\n", it.ID, it.Important, it.Line.Text)
	}
	return lines, "overview:" + hex.EncodeToString(h.Sum(nil))[:24]
}

// CachedOverview is the overview of items, if it was made already (by the
// daemon, as new mail came).
func (s *Summer) CachedOverview(items []OvItem) (string, bool) {
	m := s.Model()
	if m == "" {
		return "", false
	}
	_, key := overviewInput(items)
	l, ok := s.Cache.Get(m, key)
	return l.Text, ok
}

// Overview sums up items together (cached by the set).
func (s *Summer) Overview(ctx context.Context, items []OvItem) (string, error) {
	c, model, err := s.LLM(ctx)
	if err != nil {
		return "", err
	}
	lines, key := overviewInput(items)
	if l, ok := s.Cache.Get(model, key); ok {
		return l.Text, nil
	}
	t, err := Overview(ctx, c, s.Lang(), lines)
	if err == nil {
		s.Cache.Put(model, key, Line{Text: t})
	}
	return t, err
}

// Name is the display name of a From header ("Name <addr>": Name).
func Name(from string) string {
	if i := strings.Index(from, " <"); i > 0 {
		return strings.Trim(from[:i], `"`)
	}
	return strings.Trim(from, "<>")
}
