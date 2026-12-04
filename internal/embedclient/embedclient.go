// Package embedclient picks where mailsync's embeddings come from: the
// embedd service (github.com/drselump14/embedd: shared model plus the
// user's vocab file, over a unix socket) or the model in-process.
//
// Vectors made by different embedders don't mix, so each embedder has a
// Version; the index re-embeds everything when it changes.
package embedclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/embed"
)

// Embedder is what the index needs: per-text Embed (queries), batch
// EmbedBatch (indexing), and a Version naming the vector space.
type Embedder interface {
	Embed(text string) []float32
	EmbedBatch(texts []string) ([][]float32, error)
	Version() string
	Close() error
}

// ErrUnavailable: semantic search is configured but its embedder can't be
// used right now (embedd not running).
var ErrUnavailable = errors.New("embedd not running")

// ForQuery returns an embedder for search queries: embedd when configured
// and running, else the local model (a query vector from either is close
// enough to compare), else nil.
func ForQuery(cfg *config.Config) (Embedder, error) {
	if !cfg.Index.SemanticOn() {
		return nil, nil
	}
	if cfg.Index.Embedd != "" {
		if c, err := Dial(cfg.Index.Embedd); err == nil {
			return c, nil
		}
	}
	return local(cfg.Index.Model)
}

// ForIndexing returns the embedder whose vectors are stored. With
// index.embedd set it is embedd only: falling back to the local model would
// switch vector spaces and re-embed every message, twice. So when embedd is
// down this returns ErrUnavailable and indexing waits.
func ForIndexing(cfg *config.Config) (Embedder, error) {
	if !cfg.Index.SemanticOn() {
		return nil, nil
	}
	if cfg.Index.Embedd != "" {
		c, err := Dial(cfg.Index.Embedd)
		if err != nil {
			return nil, fmt.Errorf("%w on %s: %v", ErrUnavailable, cfg.Index.Embedd, err)
		}
		return c, nil
	}
	return local(cfg.Index.Model)
}

// --- in-process model ---

type localModel struct {
	*embed.Model
	ver string
}

func local(dir string) (Embedder, error) {
	if !embed.Installed(dir) {
		return nil, nil
	}
	m, err := embed.Load(dir)
	if err != nil {
		return nil, err
	}
	return &localModel{Model: m, ver: LocalVersion(dir)}, nil
}

// LocalVersion names the in-process model's vector space.
func LocalVersion(dir string) string { return "local:" + filepath.Base(dir) }

func (l *localModel) Version() string { return l.ver }

func (l *localModel) EmbedBatch(ts []string) ([][]float32, error) {
	out := make([][]float32, len(ts))
	for i, t := range ts {
		out[i] = l.Model.Embed(t)
	}
	return out, nil
}

// --- embedd service ---

// Client talks to embedd over its unix socket.
type Client struct {
	hc *http.Client
}

// Dial connects to embedd on sock and checks it answers.
func Dial(sock string) (*Client, error) {
	c := &Client{hc: &http.Client{
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 200 * time.Millisecond}
			return d.DialContext(ctx, "unix", sock)
		}},
	}}
	if c.Version() == "" {
		c.Close()
		return nil, ErrUnavailable
	}
	return c, nil
}

func (c *Client) do(timeout time.Duration, method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://embedd"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("X-Embedd-Client", "mailsync") // shown by `embedd status`
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("embedd %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Version asks embedd for its current version (it changes when the vocab
// file is edited); "" when it doesn't answer.
func (c *Client) Version() string {
	var v struct {
		Version string `json:"version"`
	}
	if c.do(time.Second, "GET", "/v1/version", nil, &v) != nil {
		return ""
	}
	return v.Version
}

// Embed embeds one query; nil when embedd doesn't answer in time (the
// search then runs on keywords only).
func (c *Client) Embed(text string) []float32 {
	var r struct {
		Vectors [][]float32 `json:"vectors"`
	}
	if c.do(time.Second, "POST", "/v1/embed", map[string]any{"texts": []string{text}}, &r) != nil || len(r.Vectors) != 1 {
		return nil
	}
	return r.Vectors[0]
}

// EmbedBatch embeds texts in one request, vectors sent as packed float32s.
func (c *Client) EmbedBatch(texts []string) ([][]float32, error) {
	var r struct {
		Dim        int      `json:"dim"`
		VectorsF32 []string `json:"vectors_f32"`
	}
	if err := c.do(2*time.Minute, "POST", "/v1/embed", map[string]any{"texts": texts, "encoding": "f32"}, &r); err != nil {
		return nil, err
	}
	if len(r.VectorsF32) != len(texts) {
		return nil, fmt.Errorf("embedd: %d vectors for %d texts (embedd too old for encoding f32?)", len(r.VectorsF32), len(texts))
	}
	out := make([][]float32, len(texts))
	for i, s := range r.VectorsF32 {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil || len(b) != 4*r.Dim {
			return nil, fmt.Errorf("embedd: bad vector %d", i)
		}
		v := make([]float32, r.Dim)
		for j := range v {
			v[j] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*j:]))
		}
		out[i] = v
	}
	return out, nil
}

// Close drops idle connections.
func (c *Client) Close() error {
	c.hc.CloseIdleConnections()
	return nil
}
