package index

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
)

// conceptEmbedder: a toy "model" mapping words to concept axes, so tests
// can check hybrid ranking without the real model.
type conceptEmbedder struct{}

var concepts = [][]string{
	{"invoice", "請求書", "billing", "payment"},
	{"meeting", "会議", "agenda"},
	{"trip", "beach", "photos", "旅行"},
}

func (conceptEmbedder) Embed(text string) []float32 {
	v := make([]float32, 8)
	t := strings.ToLower(text)
	for i, ws := range concepts {
		for _, w := range ws {
			v[i] += float32(strings.Count(t, w))
		}
	}
	var n float64
	for _, x := range v {
		n += float64(x * x)
	}
	if n == 0 {
		return v
	}
	for i := range v {
		v[i] /= float32(math.Sqrt(n))
	}
	return v
}

func TestQuantize(t *testing.T) {
	v := conceptEmbedder{}.Embed("invoice meeting meeting")
	if d := dot(v, quantize(v)); math.Abs(float64(d)-1) > 0.01 {
		t.Fatalf("self dot = %v", d)
	}
	if d := dot(v, quantize(make([]float32, 8))); d != 0 {
		t.Fatalf("zero vector dot = %v", d)
	}
}

func TestHybridSearch(t *testing.T) {
	dir := t.TempDir()
	work, home := filepath.Join(dir, "work"), filepath.Join(dir, "home")
	put(t, work, "INBOX", "1.a,U=1:2,", mkmail("ja@x", "経理 <keiri@acme.jp>", "me@work.com", "10月分のご案内",
		"Mon, 02 Nov 2026 10:00:00 +0900", "請求書を添付いたします。"))
	put(t, work, "INBOX", "2.a,U=2:2,S", mkmail("en@x", "Billing <billing@acme.com>", "me@work.com", "Your invoice",
		"Mon, 02 Nov 2026 11:00:00 +0900", "The invoice for October is attached."))
	put(t, work, "archive", "3.a,U=3:2,S", mkmail("mtg@x", "Tanaka <tanaka@corp.jp>", "me@work.com", "来週の会議",
		"Tue, 10 Nov 2026 09:00:00 +0900", "会議の資料です。"))
	put(t, home, "INBOX", "4.a,U=4:2,S", mkmail("pay@x", "Shop <shop@home.org>", "me@home.org", "Receipt",
		"Sun, 01 Feb 2026 12:00:00 +0900", "Thanks for your payment."))
	x, err := Open(filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	ctx := context.Background()
	srcs := []Source{{"work", work}, {"home", home}}
	if _, err := x.Update(ctx, srcs, nil); err != nil {
		t.Fatal(err)
	}
	if n, err := x.EmbedPending(ctx, conceptEmbedder{}, nil); err != nil || n != 4 {
		t.Fatalf("embedded %d, %v", n, err)
	}
	if n, _ := x.EmbedPending(ctx, conceptEmbedder{}, nil); n != 0 {
		t.Fatalf("second pass embedded %d", n)
	}

	// unversioned vectors (made before versions were recorded) are kept by
	// a local embedder, which records its version
	if n, _ := x.EmbedPending(ctx, versioned{ver: "local:m"}, nil); n != 0 || x.VecVersion() != "local:m" {
		t.Fatalf("local claims old vectors: embedded %d, version %q", n, x.VecVersion())
	}
	// another version (embedd + vocab) re-embeds everything, in batches
	b := &versioned{ver: "m@1+v1"}
	if n, err := x.EmbedPending(ctx, b, nil); err != nil || n != 4 || b.batches == 0 || x.VecVersion() != "m@1+v1" {
		t.Fatalf("new version: embedded %d (%d batches), version %q, %v", n, b.batches, x.VecVersion(), err)
	}
	if n, _ := x.EmbedPending(ctx, b, nil); n != 0 {
		t.Fatalf("same version re-embedded %d", n)
	}
	// embedd down (no version) or failing: error, vectors kept
	if _, err := x.EmbedPending(ctx, versioned{}, nil); err == nil {
		t.Fatal("empty version should fail")
	}
	if n, _ := x.VecCount(); n != 4 {
		t.Fatalf("vectors lost: %d", n)
	}
	if _, err := x.EmbedPending(ctx, &versioned{ver: "m@2", fail: true}, nil); err == nil {
		t.Fatal("batch error should surface")
	}
	if n, _ := x.VecCount(); n != 4 || x.VecVersion() != "m@1+v1" {
		t.Fatalf("failed switch dropped vectors: %d left, version %q", n, x.VecVersion())
	}
	search := func(q string) []string {
		t.Helper()
		rs, err := x.Search(ctx, q, 10)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		var s []string
		for _, r := range rs {
			s = append(s, r.Subject)
		}
		return s
	}
	// keyword only: just the English invoice
	if got := search("invoice"); len(got) != 1 {
		t.Fatalf("keyword: %q", got)
	}
	x.Embedder = conceptEmbedder{}
	got := search("invoice")
	if len(got) != 3 || got[0] != "Your invoice" {
		t.Fatalf("hybrid invoice: %q (want keyword hit first, then 請求書 + payment mails)", got)
	}
	for _, s := range got {
		if s == "来週の会議" {
			t.Fatalf("unrelated mail in results: %q", got)
		}
	}
	// filters apply to semantic hits too
	if got := search("invoice account:work"); len(got) != 2 {
		t.Fatalf("account filter: %q", got)
	}
	if got := search("invoice is:unread"); len(got) != 1 || got[0] != "10月分のご案内" {
		t.Fatalf("flag filter: %q", got)
	}
	if got := search("invoice -請求書"); len(got) != 2 {
		t.Fatalf("negation: %q", got)
	}
	// filter-only queries stay plain listings
	if got := search("account:home"); len(got) != 1 {
		t.Fatalf("filter only: %q", got)
	}
	// deleting a message drops its vector
	if _, err := x.db.Exec(`DELETE FROM docs WHERE msgid = '<pay@x>'`); err != nil {
		t.Fatal(err)
	}
	if n, _ := x.VecCount(); n != 3 {
		t.Fatalf("vecs after delete: %d", n)
	}
}

// versioned wraps conceptEmbedder with a Version and batch embedding.
type versioned struct {
	conceptEmbedder
	ver     string
	fail    bool
	batches int
}

func (v versioned) Version() string { return v.ver }

func (v *versioned) EmbedBatch(ts []string) ([][]float32, error) {
	if v.fail {
		return nil, errors.New("embedd went away")
	}
	v.batches++
	out := make([][]float32, len(ts))
	for i, t := range ts {
		out[i] = v.Embed(t)
	}
	return out, nil
}
