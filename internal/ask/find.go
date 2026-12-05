package ask

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/index"
)

// Index is what Find needs from the search index.
type Index interface {
	Matches(ctx context.Context, query string) ([]index.Hit, error)
	Similar(ctx context.Context, query string, k int) ([]index.Hit, error)
	Results(ctx context.Context, ids []int64, queries []string) ([]index.Result, error)
	Count() (int, error)
}

const (
	// similarK is how many meaning-based matches join the scoring, as
	// one more search.
	similarK = 50
	// coreFrac: mail scoring at least this share of the best score is a
	// best match; the rest is listed after it as weaker matches.
	coreFrac = 0.8
)

// Found is the outcome of Find.
type Found struct {
	Plan     Plan
	Raw      string         // the model's reply
	Searches []string       // the searches run (with the plan's date filters)
	Hits     []int          // matches per search (-1: the search failed)
	Weights  []float64      // weight per search: ln(all mail / its matches)
	Similar  int            // meaning-based matches
	Results  []index.Result // best matches first, at most n
	Core     int            // Results[:Core] are the best matches
	Fallback bool           // the reply was unusable: the question was searched as typed
	LLMTook  time.Duration  // time the model took
}

// Find asks llm for searches, runs them and ranks the mail:
//
//  1. Every search returns all its matches (ids only).
//  2. A search's weight is ln(all mail / its matches): a specific search
//     (電気料金, 102 matches) counts more than a broad one (請求, 4,785).
//     A message scores the sum of the weights of the searches that found
//     it. Meaning-based matches count as one more search, as strong as
//     the broadest one.
//  3. Mail within coreFrac of the best score is the best matches: newest
//     first when the plan asks for the latest, else by score. The rest
//     follows by score.
//
// An LLM that can't be reached is an error; an unusable reply falls back
// to searching the question as typed.
func Find(ctx context.Context, llm LLM, x Index, question string, accounts []string, n int, today time.Time) (Found, error) {
	var f Found
	t0 := time.Now()
	plan, raw, err := Rewrite(ctx, llm, question, accounts, today)
	f.Raw, f.LLMTook = raw, time.Since(t0)
	if err != nil {
		if raw == "" || ctx.Err() != nil {
			return f, err
		}
		plan = Plan{Queries: []string{question}, Sort: "relevance"}
		f.Fallback = true
	}
	f.Plan = plan
	total, err := x.Count()
	if err != nil || total < 1 {
		total = 1
	}
	var lists [][]index.Hit
	minW := math.Inf(1)
	for _, q := range plan.Queries {
		q = plan.Filter(q)
		f.Searches = append(f.Searches, q)
		hits, err := x.Matches(ctx, q)
		if err != nil {
			if ctx.Err() != nil {
				return f, ctx.Err()
			}
			f.Hits, f.Weights = append(f.Hits, -1), append(f.Weights, 0)
			lists = append(lists, nil)
			continue
		}
		w := weight(total, len(hits))
		f.Hits, f.Weights = append(f.Hits, len(hits)), append(f.Weights, w)
		lists = append(lists, hits)
		if len(hits) > 0 {
			minW = min(minW, w)
		}
	}
	if math.IsInf(minW, 1) {
		minW = 1
	}
	semQuery := plan.Filter(strings.Join(plan.Queries, " "))
	sim, err := x.Similar(ctx, semQuery, similarK)
	if err != nil && ctx.Err() != nil {
		return f, ctx.Err()
	}
	f.Similar = len(sim)

	ranked, core := Rank(lists, f.Weights, sim, minW, plan.Newest())
	if len(ranked) > n {
		ranked = ranked[:n]
	}
	f.Core = min(core, len(ranked))
	ids := make([]int64, len(ranked))
	for i, r := range ranked {
		ids[i] = r.ID
	}
	rs, err := x.Results(ctx, ids, f.Searches)
	if err != nil {
		return f, err
	}
	kw := map[int64]bool{}
	for _, r := range ranked {
		kw[r.ID] = r.Keyword
	}
	for i := range rs {
		rs[i].Semantic = !kw[rs[i].ID]
	}
	f.Results = rs
	return f, nil
}

// weight is a search's IDF: how rare its matches are among all mail.
func weight(total, matches int) float64 {
	if matches <= 0 {
		return 0
	}
	return math.Log(float64(total) / float64(matches))
}

// Ranked is one scored message.
type Ranked struct {
	ID      int64
	Key     string
	Date    time.Time
	Score   float64
	Keyword bool // found by a keyword search (not only by meaning)
}

// Rank scores the messages of lists (one per search, with weights) plus
// meaning-based matches (simWeight), and orders them: the best matches
// (within coreFrac of the top score) first, newest first when asked,
// then the rest by score. It returns the order and how many are best
// matches.
func Rank(lists [][]index.Hit, weights []float64, sim []index.Hit, simWeight float64, newest bool) ([]Ranked, int) {
	byKey := map[string]*Ranked{}
	var order []*Ranked
	add := func(h index.Hit, w float64, keyword bool) {
		r, ok := byKey[h.Key]
		if !ok {
			r = &Ranked{ID: h.ID, Key: h.Key, Date: h.Date}
			byKey[h.Key] = r
			order = append(order, r)
		}
		r.Score += w
		r.Keyword = r.Keyword || keyword
	}
	for i, hits := range lists {
		for _, h := range hits {
			add(h, weights[i], true)
		}
	}
	for _, h := range sim {
		add(h, simWeight, false)
	}
	best := 0.0
	for _, r := range order {
		best = max(best, r.Score)
	}
	isCore := func(r *Ranked) bool { return r.Score >= coreFrac*best-1e-9 }
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if ca, cb := isCore(a), isCore(b); ca != cb {
			return ca
		}
		if newest && isCore(a) {
			return a.Date.After(b.Date)
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return a.Date.After(b.Date)
	})
	out := make([]Ranked, len(order))
	core := 0
	for i, r := range order {
		out[i] = *r
		if isCore(r) {
			core++
		}
	}
	return out, core
}
