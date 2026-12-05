package ask

import (
	"context"
	"sort"

	"github.com/drselump14/mailsync/internal/index"
)

// rrfK is the usual reciprocal-rank-fusion constant: a message found by
// several searches beats one that tops a single broad search.
const rrfK = 60

// Merge fuses the result lists of a Plan's searches into at most k
// messages, ranked by reciprocal rank fusion (copies of one message, by
// Message-ID or else path, count once per list). With newest, those k are
// ordered by how many searches found them, then newest first.
func Merge(lists [][]index.Result, k int, newest bool) []index.Result {
	type hit struct {
		r     index.Result
		score float64
		lists int // searches that found it
		first int // order of first sighting, for stable ties
	}
	hits := map[string]*hit{}
	n := 0
	for _, list := range lists {
		seen := map[string]bool{}
		for rank, r := range list {
			key := r.MessageID
			if key == "" {
				key = r.Path
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			h, ok := hits[key]
			if !ok {
				h = &hit{r: r, first: n}
				n++
				hits[key] = h
			}
			h.score += 1 / float64(rrfK+rank+1)
			h.lists++
		}
	}
	all := make([]*hit, 0, len(hits))
	for _, h := range hits {
		all = append(all, h)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score > all[j].score
		}
		return all[i].first < all[j].first
	})
	if len(all) > k {
		all = all[:k]
	}
	if newest {
		// Newest first among mail found by the most searches, then the
		// next group: a recent ad that matched one broad search must not
		// sit above the bill all searches found.
		sort.SliceStable(all, func(i, j int) bool {
			if all[i].lists != all[j].lists {
				return all[i].lists > all[j].lists
			}
			return all[i].r.Date.After(all[j].r.Date)
		})
	}
	out := make([]index.Result, len(all))
	for i, h := range all {
		out[i] = h.r
	}
	return out
}

// Search runs one query on the index (index.Index.SearchSorted).
type Search func(ctx context.Context, query string, limit int, newest bool) ([]index.Result, error)

// PerSearch is how many results each of a plan's searches contributes
// before merging.
const PerSearch = 100

// Found is the outcome of Find.
type Found struct {
	Plan     Plan
	Raw      string         // the model's reply
	Hits     []int          // results per search (-1: the search failed)
	Results  []index.Result // merged, at most n
	Fallback bool           // the plan found nothing (or the reply was unusable): the question was searched as typed
}

// Find asks llm for searches, runs them and merges the results. An LLM
// that can't be reached is an error; an unusable reply falls back to
// searching the question as typed.
func Find(ctx context.Context, llm LLM, search Search, question string, accounts []string, n int) (Found, error) {
	var f Found
	plan, raw, err := Rewrite(ctx, llm, question, accounts)
	f.Raw = raw
	if err != nil {
		if raw == "" || ctx.Err() != nil {
			return f, err
		}
		plan = Plan{Queries: []string{question}, Sort: "relevance"}
		f.Fallback = true
	}
	f.Plan = plan
	var lists [][]index.Result
	for _, q := range plan.Queries {
		rs, err := search(ctx, q, PerSearch, plan.Newest())
		if err != nil {
			if ctx.Err() != nil {
				return f, ctx.Err()
			}
			f.Hits = append(f.Hits, -1)
			continue
		}
		f.Hits = append(f.Hits, len(rs))
		lists = append(lists, rs)
	}
	f.Results = Merge(lists, n, plan.Newest())
	if len(f.Results) == 0 && !f.Fallback {
		// The searches missed: the question itself still gets
		// meaning-based matches.
		if rs, err := search(ctx, question, n, false); err == nil {
			f.Results, f.Fallback = rs, true
		}
	}
	return f, nil
}
