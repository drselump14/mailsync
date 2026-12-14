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
		{"dates kept", `{"queries": ["a"], "after": "2026-11-01", "before": "2026-12-01"}`,
			Plan{Queries: []string{"a"}, Sort: "relevance", After: "2026-11-01", Before: "2026-12-01"}, false},
		{"dates in a search lifted into the plan", `{"queries": ["account:caps invoice after:2026-11-01 before:2026-12-01", "GCP billing"]}`,
			Plan{Queries: []string{"account:caps invoice", "GCP billing"}, Sort: "relevance", After: "2026-11-01", Before: "2026-12-01"}, false},
		{"bad dates dropped", `{"queries": ["a"], "after": "last month", "before": "2026-13-01"}`,
			Plan{Queries: []string{"a"}, Sort: "relevance"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParsePlan(tc.reply)
			if (err != nil) != tc.err {
				t.Fatalf("err = %v, want error %v", err, tc.err)
			}
			if !tc.err && (strings.Join(got.Queries, "|") != strings.Join(tc.want.Queries, "|") || got.Sort != tc.want.Sort ||
				got.After != tc.want.After || got.Before != tc.want.Before) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestClient(t *testing.T) {
	var got chatRequest
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"foundation"},{"id":"qwen"}]}`)
		case "/v1/chat/completions":
			auth = r.Header.Get("Authorization")
			json.NewDecoder(r.Body).Decode(&got)
			fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"queries\":[\"a\"]}"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL + "/v1/", APIKey: "k"}
	ctx := context.Background()

	p, _, err := Rewrite(ctx, c, "q", []string{"caps"}, day0)
	if err != nil || p.Queries[0] != "a" {
		t.Fatalf("Rewrite = %+v, %v", p, err)
	}
	if c.Model != "qwen" || got.Model != "qwen" {
		t.Errorf("model = %q / sent %q, want qwen (foundation skipped)", c.Model, got.Model)
	}
	if auth != "Bearer k" {
		t.Errorf("Authorization = %q", auth)
	}
	if !strings.Contains(got.Messages[0].Content, "accounts are: caps.") {
		t.Errorf("system prompt lacks the account names")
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

func TestCommand(t *testing.T) {
	// The command sees system prompt + question on stdin; here it echoes
	// a plan built from the last line.
	c := &Command{Cmd: `tail -n 1 | sed 's/^Q: \(.*\)$/{"queries": ["\1"], "sort": "newest"}/'`}
	p, raw, err := Rewrite(context.Background(), c, "電気料金", []string{"caps"}, day0)
	if err != nil || p.Queries[0] != "電気料金" || !p.Newest() {
		t.Fatalf("Rewrite = %+v (raw %q), %v", p, raw, err)
	}
	_, err = (&Command{Cmd: "echo boom >&2; exit 3"}).Chat(context.Background(), nil, 0)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err = %v", err)
	}
}

var day0 = time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC) // a Saturday

func TestDates(t *testing.T) {
	got := dates(day0)
	for _, want := range []string{
		"today = 2026-12-05 (Saturday)",
		"this week = after 2026-11-30",
		"last week = after 2026-11-23 before 2026-11-30",
		"last month = after 2026-11-01 before 2026-12-01",
		"next month = after 2027-01-01 before 2027-02-01",
		"last year = after 2025-01-01 before 2026-01-01",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("dates lacks %q:\n%s", want, got)
		}
	}
	// January: last month is in the previous year.
	if got := dates(time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC)); !strings.Contains(got, "last month = after 2026-12-01 before 2027-01-01") {
		t.Errorf("January: %s", got)
	}
}

func TestPlanFilter(t *testing.T) {
	p := Plan{After: "2026-11-01", Before: "2026-12-01"}
	if got := p.Filter("請求"); got != "請求 after:2026-11-01 before:2026-12-01" {
		t.Errorf("Filter = %q", got)
	}
	if got := (Plan{}).Filter("請求"); got != "請求" {
		t.Errorf("Filter without dates = %q", got)
	}
}

func hit(key string, day int) index.Hit {
	return index.Hit{ID: int64(len(key)*100 + day), Key: key, Date: time.Date(2026, 11, day, 0, 0, 0, 0, time.UTC)}
}

func keys(rs []Ranked) string {
	var s []string
	for _, r := range rs {
		s = append(s, r.Key)
	}
	return strings.Join(s, ",")
}

func TestRank(t *testing.T) {
	// The electricity case: bills match the specific search (weight 7.8)
	// and the two broad ones; a recent ad matches only one broad search.
	lists := [][]index.Hit{
		{hit("bill-nov", 6), hit("bill-oct", 1), hit("gas-ad", 20)}, // 電気料金: specific
		{hit("bill-nov", 6), hit("bill-oct", 1), hit("paidy", 28)},  // 請求: broad
		{hit("bill-nov", 6), hit("bill-oct", 1), hit("nojima", 30)}, // 電力
	}
	weights := []float64{7.8, 4.0, 6.5}
	sim := []index.Hit{hit("yamato", 29), hit("bill-oct", 1)}

	got, core := Rank(lists, weights, sim, true)
	// Best matches newest first, then the rest by score; yamato (meaning
	// only) last even though it's recent.
	if k := keys(got); k != "bill-nov,bill-oct,gas-ad,nojima,paidy,yamato" || core != 2 {
		t.Errorf("newest: %s (best %d)", k, core)
	}
	if last := got[len(got)-1]; last.Keyword() || !last.Similar {
		t.Errorf("yamato: %+v", last)
	}

	// By relevance: the bills tie on score; bill-oct is also similar in
	// meaning, which breaks the tie.
	got, core = Rank(lists, weights, sim, false)
	if k := keys(got); k != "bill-oct,bill-nov,gas-ad,nojima,paidy,yamato" || core != 2 {
		t.Errorf("relevance: %s (best %d)", k, core)
	}

	// One search: every match scores the same, so all are best matches,
	// newest first.
	got, core = Rank([][]index.Hit{{hit("a", 1), hit("b", 9)}}, []float64{3}, nil, true)
	if k := keys(got); k != "b,a" || core != 2 {
		t.Errorf("single search: %s (best %d)", k, core)
	}
}

func TestRankMeaningNeverOutranksKeywords(t *testing.T) {
	// The Sariraya case: one search finds the shop's mail; newer Amazon
	// orders are only similar in meaning.
	lists := [][]index.Hit{{hit("sariraya-paid", 3), hit("sariraya-check", 2)}, nil}
	sim := []index.Hit{hit("amazon-1", 29), hit("amazon-2", 28)}
	got, core := Rank(lists, []float64{10.7, 0}, sim, true)
	if k := keys(got); k != "sariraya-paid,sariraya-check,amazon-1,amazon-2" || core != 2 {
		t.Errorf("%s (best %d)", k, core)
	}
	// Nothing found by keywords: meaning-based matches, none "best".
	got, core = Rank([][]index.Hit{nil}, []float64{0}, sim, true)
	if k := keys(got); k != "amazon-1,amazon-2" || core != 0 {
		t.Errorf("meaning only: %s (best %d)", k, core)
	}
}

type fakeIndex struct {
	matches  map[string][]index.Hit
	about    map[string][]index.Hit
	searched []string
}

func (f *fakeIndex) Matches(_ context.Context, q string) ([]index.Hit, error) {
	f.searched = append(f.searched, q)
	return f.matches[q], nil
}
func (f *fakeIndex) Similar(context.Context, string, int) ([]index.Hit, error) { return nil, nil }
func (f *fakeIndex) About(_ context.Context, q string, _ int) ([]index.Hit, error) {
	return f.about[q], nil
}
func (f *fakeIndex) Count() (int, error) { return 1000, nil }
func (f *fakeIndex) Results(_ context.Context, ids []int64, _ []string) ([]index.Result, error) {
	var rs []index.Result
	for _, id := range ids {
		rs = append(rs, index.Result{ID: id, Path: fmt.Sprint("/m/", id)})
	}
	return rs, nil
}

type fixedLLM string

func (r fixedLLM) Chat(context.Context, []Message, int) (string, error) { return string(r), nil }

func TestFind(t *testing.T) {
	x := &fakeIndex{matches: map[string][]index.Hit{
		"電気料金 after:2026-11-01 before:2026-12-01": {hit("bill", 6)},
		"請求 after:2026-11-01 before:2026-12-01":   {hit("bill", 6), hit("paidy", 28), hit("amazon", 29)},
	}}
	llm := fixedLLM(`{"queries": ["電気料金", "請求"], "sort": "newest", "after": "2026-11-01", "before": "2026-12-01"}`)
	f, err := Find(context.Background(), llm, x, "tagihan listrik bulan lalu", nil, 10, day0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(x.searched, "|") != "電気料金 after:2026-11-01 before:2026-12-01|請求 after:2026-11-01 before:2026-12-01" {
		t.Errorf("searched %q", x.searched)
	}
	// weights: ln(1000/1) and ln(1000/3)
	if f.Hits[0] != 1 || f.Hits[1] != 3 || f.Weights[0] <= f.Weights[1] {
		t.Errorf("hits %v weights %v", f.Hits, f.Weights)
	}
	if f.Core != 1 || len(f.Results) != 3 || f.Results[0].ID != hit("bill", 6).ID {
		t.Errorf("core %d results %+v", f.Core, f.Results)
	}

	// An unusable reply: the question is searched as typed.
	f, err = Find(context.Background(), fixedLLM("sorry"), x, "q", nil, 10, day0)
	if err != nil || !f.Fallback || f.Searches[0] != "q" {
		t.Errorf("fallback: %+v, %v", f, err)
	}
}

func TestFindByNotes(t *testing.T) {
	// Mail only its notes match is listed, but not as a best match, unless
	// nothing matched by keyword.
	x := &fakeIndex{matches: map[string][]index.Hit{"税金": {hit("kw", 1)}},
		about: map[string][]index.Hit{"税金": {hit("kw", 1), hit("note", 9)}}}
	f, err := Find(context.Background(), fixedLLM(`{"queries": ["税金"]}`), x, "q", nil, 10, day0)
	if err != nil || len(f.Results) != 2 || f.Core != 1 || f.About != 1 || f.Results[0].Semantic || !f.Results[1].Semantic {
		t.Errorf("%+v, %v", f, err)
	}
	x.matches = nil
	f, err = Find(context.Background(), fixedLLM(`{"queries": ["税金"]}`), x, "q", nil, 10, day0)
	if err != nil || len(f.Results) != 2 || f.Core != 2 {
		t.Errorf("notes only: %+v, %v", f, err)
	}
}
