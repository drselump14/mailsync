package ask

import (
	"context"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/index"
)

// Index is what Find needs from the search index.
type Index interface {
	Matches(ctx context.Context, query string) ([]index.Hit, error)
	Similar(ctx context.Context, query string, k int) ([]index.Hit, error)
	About(ctx context.Context, query string, k int) ([]index.Hit, error)
	Results(ctx context.Context, ids []int64, queries []string) ([]index.Result, error)
	Count() (int, error)
}

const (
	// similarK is how many meaning-based matches join the ranking (as
	// tie-breakers, and after all keyword matches).
	similarK = 50
	// coreFrac: mail scoring at least this share of the best score is a
	// best match; the rest is listed after it as weaker matches.
	coreFrac = 0.8
	// aboutK is how many matches by notes each search adds, aboutFrac the
	// share of the search's weight they score: enough to come before mail
	// that is only similar, not to pass for a keyword match.
	aboutK    = 50
	aboutFrac = 0.5
)

// Found is the outcome of Find.
type Found struct {
	Plan     Plan
	Raw      string         // the model's reply
	Searches []string       // the searches run (with the plan's date filters)
	Hits     []int          // matches per search (-1: the search failed)
	Weights  []float64      // weight per search: ln(all mail / its matches)
	Similar  int            // meaning-based matches
	About    int            // matches found only by the notes on them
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
//     it.
//  3. Mail within coreFrac of the best score is the best matches: newest
//     first when the plan asks for the latest, else by score. The rest
//     follows by score; similarity in meaning only breaks ties, and mail
//     found only by meaning comes last.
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
	if plan.Event {
		plan.Queries = withAllEvents(plan.Queries)
	}
	f.Plan = plan
	total, err := x.Count()
	if err != nil || total < 1 {
		total = 1
	}
	var lists [][]index.Hit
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
	}
	kwKeys := map[string]bool{}
	for _, hits := range lists {
		for _, h := range hits {
			kwKeys[h.Key] = true
		}
	}
	weights := slices.Clone(f.Weights)
	for i, q := range f.Searches {
		if plan.Event {
			break // the event: filter already finds them all
		}
		hits, err := x.About(ctx, q, aboutK)
		if err != nil {
			if ctx.Err() != nil {
				return f, ctx.Err()
			}
			continue
		}
		hits = slices.DeleteFunc(hits, func(h index.Hit) bool { return kwKeys[h.Key] })
		if len(hits) == 0 {
			continue
		}
		f.About += len(hits)
		w := f.Weights[i]
		if w == 0 {
			w = weight(total, len(hits))
		}
		lists, weights = append(lists, hits), append(weights, aboutFrac*w)
	}
	semQuery := plan.Filter(strings.Join(plan.Queries, " "))
	sim, err := x.Similar(ctx, semQuery, similarK)
	if err != nil && ctx.Err() != nil {
		return f, ctx.Err()
	}
	f.Similar = len(sim)

	ranked, core := Rank(lists, weights, sim, plan.Newest())
	if plan.Event { // soonest first (a Hit's Date is its event's here)
		byDate := func(a, b Ranked) int { return a.Date.Compare(b.Date) }
		slices.SortStableFunc(ranked[:core], byDate)
		slices.SortStableFunc(ranked[core:], byDate)
	}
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
		kw[r.ID] = kwKeys[r.Key]
	}
	for i := range rs {
		rs[i].Semantic = !kw[rs[i].ID]
	}
	f.Results = rs
	return f, nil
}

// withAllEvents adds a search for every event in the period (keeping only
// account: filters), so a topic word the invitation doesn't use can't
// hide it: it is then listed among the weaker matches.
func withAllEvents(queries []string) []string {
	var acct []string
	for _, q := range queries {
		for _, w := range strings.Fields(q) {
			if strings.HasPrefix(w, "account:") && !slices.Contains(acct, w) {
				acct = append(acct, w)
			}
		}
	}
	all := ""
	if len(acct) == 1 {
		all = acct[0]
	}
	if slices.Contains(queries, all) {
		return queries
	}
	return append(slices.Clone(queries), all)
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
	Score   float64 // sum of the weights of the keyword searches that found it
	Similar bool    // also (or only) found by meaning
}

// Keyword reports whether a keyword search found it.
func (r Ranked) Keyword() bool { return r.Score > 0 }

// Rank scores the messages of lists (one per keyword search, with
// weights) and orders them: the best matches (within coreFrac of the top
// score) first, newest first when asked, then the rest by score. Mail
// similar in meaning only breaks ties, and mail found only by meaning
// comes last: it must never outrank a keyword match (50 meaning-based
// Amazon orders once buried the 6 Sariraya mails a search found). It
// returns the order and how many are best matches.
func Rank(lists [][]index.Hit, weights []float64, sim []index.Hit, newest bool) ([]Ranked, int) {
	byKey := map[string]*Ranked{}
	var order []*Ranked
	get := func(h index.Hit) *Ranked {
		r, ok := byKey[h.Key]
		if !ok {
			r = &Ranked{ID: h.ID, Key: h.Key, Date: h.Date}
			byKey[h.Key] = r
			order = append(order, r)
		}
		return r
	}
	for i, hits := range lists {
		for _, h := range hits {
			get(h).Score += weights[i]
		}
	}
	for _, h := range sim {
		get(h).Similar = true
	}
	best := 0.0
	for _, r := range order {
		best = max(best, r.Score)
	}
	isCore := func(r *Ranked) bool { return best > 0 && r.Score >= coreFrac*best-1e-9 }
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
		if a.Similar != b.Similar {
			return a.Similar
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
