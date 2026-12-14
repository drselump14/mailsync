package summary

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/drselump14/mailsync/internal/ask"
	"github.com/drselump14/mailsync/internal/config"
)

// DefaultEndpoint is the Google Gemini REST API.
const DefaultEndpoint = ask.DefaultGeminiEndpoint

// DefaultLocalEndpoint is Osaurus (osaurus serve) when provider is "openai".
const DefaultLocalEndpoint = "http://localhost:1337/v1"

// Summer sums up mail with the configured model, through the cache: the
// reader (S) and the daemon (new mail) share one. With summary.fallback
// it uses the second endpoint while the first does not answer, trying the
// first again after downFor.
type Summer struct {
	Cfg   config.Summary
	Cache *Cache

	mu   sync.Mutex
	ends []*backend
}

type backend struct {
	provider, endpoint, model, reasoning string
	apiKey, apiKeyCmd                    string
	parallel                             int
	client                               Chatter
	downUntil                            time.Time
}

// downFor is how long an endpoint that did not answer is left alone.
var downFor = time.Minute

// summaryHTTP gives up connecting after a few seconds (a machine that is
// off or asleep on a tailnet does not refuse: it does not answer), so the
// fallback takes over at once; a model loading may still take minutes.
var summaryHTTP = func() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	return &http.Client{Timeout: 2 * time.Minute, Transport: t}
}()

// New is a Summer for cfg, its cache at cachePath.
func New(cfg config.Summary, cachePath string) *Summer {
	s := &Summer{Cfg: cfg, Cache: OpenCache(cachePath)}
	ep := cfg.Endpoint
	if ep == "" {
		if strings.EqualFold(cfg.Provider, "openai") {
			ep = DefaultLocalEndpoint
		} else {
			ep = DefaultEndpoint
		}
	}
	s.ends = append(s.ends, &backend{
		provider:  cfg.Provider,
		endpoint:  ep,
		model:     cfg.Model,
		apiKey:    cfg.APIKey,
		apiKeyCmd: cfg.APIKeyCmd,
		parallel:  cfg.Parallel,
		reasoning: cfg.Reasoning,
	})
	for _, f := range append([]config.SummaryEndpoint{cfg.Fallback}, cfg.Fallbacks...) {
		if f.Endpoint != "" || strings.EqualFold(f.Provider, "gemini") || strings.EqualFold(f.Provider, "openai") {
			fep := f.Endpoint
			if fep == "" {
				if strings.EqualFold(f.Provider, "openai") {
					fep = DefaultLocalEndpoint
				} else {
					fep = DefaultEndpoint
				}
			}
			s.ends = append(s.ends, &backend{
				provider:  f.Provider,
				endpoint:  fep,
				model:     f.Model,
				apiKey:    f.APIKey,
				apiKeyCmd: f.APIKeyCmd,
				parallel:  f.Parallel,
				reasoning: f.Reasoning,
			})
		}
	}
	return s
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

// Parallel is how many mails are sent at once to the endpoint in use (1
// to 16).
func (s *Summer) Parallel() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return min(16, max(1, s.current().parallel))
}

// SetClient replaces the first endpoint's LLM (tests).
func (s *Summer) SetClient(c Chatter, model string) {
	s.mu.Lock()
	s.ends[0].client, s.ends[0].model = c, model
	s.mu.Unlock()
}

// current is the endpoint to use now: the first not left alone (else the
// first). Locked.
func (s *Summer) current() *backend {
	now := time.Now()
	for _, b := range s.ends {
		if now.After(b.downUntil) {
			return b
		}
	}
	return s.ends[0]
}

// down leaves b alone for downFor; reports whether another endpoint is
// there to try.
func (s *Summer) down(b *backend) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ends) < 2 {
		return false
	}
	b.downUntil = time.Now().Add(downFor)
	return s.current() != b
}

func resolveAPIKey(ctx context.Context, key, keyCmd string) (string, error) {
	if strings.TrimSpace(keyCmd) != "" {
		out, err := exec.CommandContext(ctx, "sh", "-c", keyCmd).Output()
		if err != nil {
			return "", fmt.Errorf("summary.api_key_cmd: %w", err)
		}
		return strings.TrimSpace(string(out)), nil
	}
	if key != "" {
		return strings.TrimSpace(os.ExpandEnv(key)), nil
	}
	return "", nil
}

// pick is the endpoint to use, its model resolved (the endpoint's first
// model when none is configured).
func (s *Summer) pick(ctx context.Context) (*backend, error) {
	for range s.ends {
		s.mu.Lock()
		b := s.current()
		if b.client == nil {
			key, err := resolveAPIKey(ctx, b.apiKey, b.apiKeyCmd)
			if err != nil {
				s.mu.Unlock()
				return nil, err
			}
			if strings.EqualFold(b.provider, "gemini") || ask.IsGeminiEndpoint(b.endpoint) {
				c := &ask.GeminiClient{Endpoint: b.endpoint, Model: b.model, APIKey: key, HTTP: summaryHTTP, Reasoning: b.reasoning}
				if err := c.ResolveModel(ctx); err != nil {
					s.mu.Unlock()
					return nil, err
				}
				b.client, b.model = c, c.Model
			} else {
				c := &ask.Client{Endpoint: b.endpoint, Model: b.model, APIKey: key, HTTP: summaryHTTP, Reasoning: b.reasoning}
				if err := c.ResolveModel(ctx); err != nil {
					s.mu.Unlock()
					if IsDown(err) && s.down(b) {
						continue
					}
					return nil, err
				}
				b.client, b.model = c, c.Model
			}
		}
		s.mu.Unlock()
		return b, nil
	}
	return nil, errors.New("no summary endpoint answers")
}

// LLM is the model to use now.
func (s *Summer) LLM(ctx context.Context) (Chatter, string, error) {
	b, err := s.pick(ctx)
	if err != nil {
		return nil, "", err
	}
	return b.client, b.model, nil
}

// with runs f with the endpoint to use, again with the fallback when the
// first does not answer.
func (s *Summer) with(ctx context.Context, f func(c Chatter, model string) error) error {
	for range s.ends {
		b, err := s.pick(ctx)
		if err != nil {
			return err
		}
		err = f(b.client, b.model)
		if err != nil && IsDown(err) && ctx.Err() == nil && s.down(b) {
			continue
		}
		return err
	}
	return errors.New("no summary endpoint answers")
}

// Model is the model in use, or the configured one before the first call.
func (s *Summer) Model() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current().model
}

// models is every model whose summaries count (each endpoint's).
func (s *Summer) models() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, b := range s.ends {
		if b.model != "" {
			out = append(out, b.model)
		}
	}
	return out
}

// Cached is the summary of message id, if there is one already (by any
// of the endpoints' models).
func (s *Summer) Cached(id string) (Line, bool) {
	for _, m := range s.models() {
		if l, ok := s.Cache.Get(m, id); ok {
			return l, true
		}
	}
	return Line{}, false
}

// ErrMoved: the file is gone (archived or renamed since it was listed).
var ErrMoved = errors.New("moved since listed")

// Mail sums up the message id at path, from the cache when it can.
func (s *Summer) Mail(ctx context.Context, id, path string) (Line, error) {
	if l, ok := s.Cached(id); ok {
		return l, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Line{}, ErrMoved
	}
	var l Line
	err = s.with(ctx, func(c Chatter, model string) error {
		if cl, ok := s.Cache.Get(model, id); ok { // its model known only now
			l = cl
			return nil
		}
		var err error
		if l, err = Mail(ctx, c, s.Lang(), Text(data)); err == nil {
			s.Cache.Put(model, id, l)
		}
		return err
	})
	return l, err
}

// IsDown tells an endpoint that is not answering (not running, a machine
// off, a tunnel to a stopped server) from a failed call.
func IsDown(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	e := err.Error()
	return strings.Contains(e, "connection refused") || strings.Contains(e, "connection reset") ||
		strings.Contains(e, "EOF") || strings.Contains(e, "no route to host") || strings.Contains(e, "host is down")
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
	_, key := overviewInput(items)
	for _, m := range s.models() {
		if l, ok := s.Cache.Get(m, key); ok {
			return l.Text, true
		}
	}
	return "", false
}

// Overview sums up items together (cached by the set).
func (s *Summer) Overview(ctx context.Context, items []OvItem) (string, error) {
	if t, ok := s.CachedOverview(items); ok {
		return t, nil
	}
	lines, key := overviewInput(items)
	var t string
	err := s.with(ctx, func(c Chatter, model string) error {
		if l, ok := s.Cache.Get(model, key); ok {
			t = l.Text
			return nil
		}
		var err error
		if t, err = Overview(ctx, c, s.Lang(), lines); err == nil {
			s.Cache.Put(model, key, Line{Text: t})
		}
		return err
	})
	return t, err
}

// Name is the display name of a From header ("Name <addr>": Name).
func Name(from string) string {
	if i := strings.Index(from, " <"); i > 0 {
		from = strings.Trim(from[:i], `"`)
	} else {
		from = strings.Trim(from, "<>")
	}
	if strings.Contains(from, "=?") { // a quoted encoded word, left by the parser
		if d, err := new(mime.WordDecoder).DecodeHeader(from); err == nil {
			return d
		}
	}
	return from
}
