package summary

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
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
