package embedclient

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/drselump14/mailsync/internal/config"
)

func fakeEmbedd(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ms") // short: unix socket path limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "e.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/version", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"version": "m@1+v"})
	})
	mux.HandleFunc("POST /v1/embed", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Texts    []string
			Encoding string
		}
		json.NewDecoder(r.Body).Decode(&req)
		resp := map[string]any{"version": "m@1+v", "dim": 2}
		if req.Encoding == "f32" {
			var vs []string
			for range req.Texts {
				b := make([]byte, 8)
				binary.LittleEndian.PutUint32(b, math.Float32bits(0.6))
				binary.LittleEndian.PutUint32(b[4:], math.Float32bits(-0.8))
				vs = append(vs, base64.StdEncoding.EncodeToString(b))
			}
			resp["vectors_f32"] = vs
		} else {
			var vs [][]float32
			for range req.Texts {
				vs = append(vs, []float32{1, 0})
			}
			resp["vectors"] = vs
		}
		json.NewEncoder(w).Encode(resp)
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sock
}

func TestClient(t *testing.T) {
	c, err := Dial(fakeEmbedd(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.Version() != "m@1+v" {
		t.Errorf("version %q", c.Version())
	}
	if v := c.Embed("q"); len(v) != 2 || v[0] != 1 {
		t.Errorf("Embed = %v", v)
	}
	vs, err := c.EmbedBatch([]string{"a", "b", "c"})
	if err != nil || len(vs) != 3 || vs[2][0] != 0.6 || vs[2][1] != -0.8 {
		t.Errorf("EmbedBatch = %v, %v", vs, err)
	}
}

func TestPick(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "gone.sock")
	noModel := filepath.Join(t.TempDir(), "none")
	cfg := &config.Config{}
	cfg.Index.Model, cfg.Index.Embedd = noModel, gone

	// indexing never falls back to the local model when embedd is configured
	if _, err := ForIndexing(cfg); !errors.Is(err, ErrUnavailable) {
		t.Errorf("ForIndexing with embedd down: %v", err)
	}
	// queries do, and without a local model they get nothing
	if e, err := ForQuery(cfg); e != nil || err != nil {
		t.Errorf("ForQuery: %v %v", e, err)
	}
	cfg.Index.Embedd = fakeEmbedd(t)
	e, err := ForIndexing(cfg)
	if err != nil || e == nil || e.Version() != "m@1+v" {
		t.Fatalf("ForIndexing with embedd up: %v %v", e, err)
	}
	e.Close()
	off := false
	cfg.Index.Semantic = &off
	if e, err := ForIndexing(cfg); e != nil || err != nil {
		t.Errorf("semantic off: %v %v", e, err)
	}
}
