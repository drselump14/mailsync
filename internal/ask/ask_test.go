package ask

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/drselump14/mailsync/internal/index"
)

func TestParsePlan(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		want        Plan
		err         bool
	}{
		{"plain", `{"queries": ["電気料金", "請求 OR ご請求"], "sort": "newest"}`,
			Plan{Queries: []string{"電気料金", "請求 OR ご請求"}, Sort: "newest"}, false},
		{"fenced with prose", "Here:\n```json\n{\"queries\": [\"a\"], \"sort\": \"x\"}\n```",
			Plan{Queries: []string{"a"}, Sort: "relevance"}, false},
		{"dedupe, trim, cap at 4", `{"queries": [" a  b ", "a b", "", "c", "d", "e", "f"]}`,
			Plan{Queries: []string{"a b", "c", "d", "e"}, Sort: "relevance"}, false},
		{"no json", "sorry", Plan{}, true},
		{"no queries", `{"queries": [], "sort": "newest"}`, Plan{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParsePlan(tc.reply)
			if (err != nil) != tc.err {
				t.Fatalf("err = %v, want error %v", err, tc.err)
			}
			if !tc.err && (strings.Join(got.Queries, "|") != strings.Join(tc.want.Queries, "|") || got.Sort != tc.want.Sort) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func res(id string, day int) index.Result {
	return index.Result{MessageID: id, Path: "/m/" + id, Date: time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC)}
}

func ids(rs []index.Result) string {
	var s []string
	for _, r := range rs {
		s = append(s, r.MessageID)
	}
	return strings.Join(s, ",")
}

func TestMerge(t *testing.T) {
	// "bill" is found by all three searches, below the top of each list;
	// the others top one broad search each.
	lists := [][]index.Result{
		{res("ad", 20), res("bill", 5)},
		{res("other", 25), res("x", 1), res("bill", 5)},
		{res("bill", 5), res("bill", 5)}, // a copy in one list counts once
	}
	if got := ids(Merge(lists, 2, false)); got != "bill,ad" {
		t.Errorf("relevance: %s", got)
	}
	if got := ids(Merge(lists, 3, true)); got != "other,ad,bill" {
		t.Errorf("newest: %s", got)
	}
	// No Message-ID: path is the key.
	a, b := index.Result{Path: "/a"}, index.Result{Path: "/a"}
	if got := Merge([][]index.Result{{a}, {b}}, 5, false); len(got) != 1 {
		t.Errorf("path dedupe: %d results", len(got))
	}
}

func TestPrompt(t *testing.T) {
	msgs := Prompt("berapa?", time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), []Doc{
		{N: 1, Date: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), From: "東京ガス", Subject: "ご請求", Body: " 8,420円 "},
	})
	u := msgs[1].Content
	for _, want := range []string{"Today is 2026-12-05 (Sat)", "[1] Date: 2026-12-04\nFrom: 東京ガス\nSubject: ご請求\n8,420円\n", "Question: berapa?"} {
		if !strings.Contains(u, want) {
			t.Errorf("prompt lacks %q:\n%s", want, u)
		}
	}
}

func TestClient(t *testing.T) {
	var got chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"foundation"},{"id":"qwen"}]}`)
		case "/v1/chat/completions":
			json.NewDecoder(r.Body).Decode(&got)
			if !got.Stream {
				fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"queries\":[\"a\"]}"}}]}`)
				return
			}
			// Osaurus sends progress chunks with no choices before the text.
			fmt.Fprint(w, "data: {\"choices\":[],\"osaurus_prefill\":{}}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"8,420\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"円 [1]\"}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL + "/v1/"}
	ctx := context.Background()

	p, err := Rewrite(ctx, c, "q")
	if err != nil || p.Queries[0] != "a" {
		t.Fatalf("Rewrite = %+v, %v", p, err)
	}
	if c.Model != "qwen" || got.Model != "qwen" {
		t.Errorf("model = %q / sent %q, want qwen (foundation skipped)", c.Model, got.Model)
	}
	var w strings.Builder
	text, err := c.Stream(ctx, []Message{{Role: "user", Content: "q"}}, 100, &w)
	if err != nil || text != "8,420円 [1]" || w.String() != text {
		t.Errorf("Stream = %q (wrote %q), %v", text, w.String(), err)
	}
}

func TestClientHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		fmt.Fprint(w, `{"error":{"message":"model not loaded"}}`)
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL, Model: "m"}
	if _, err := c.Chat(context.Background(), nil, 10); err == nil || !strings.Contains(err.Error(), "model not loaded") {
		t.Errorf("err = %v", err)
	}
}
