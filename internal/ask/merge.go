package ask

import (
	"sort"

	"github.com/drselump14/mailsync/internal/index"
)

// rrfK is the usual reciprocal-rank-fusion constant: a message found by
// several searches beats one that tops a single broad search.
const rrfK = 60

// Merge fuses the result lists of a Plan's searches into at most k
// messages: ranked by reciprocal rank fusion (copies of one message, by
// Message-ID or else path, count once per list), then newest first when
// asked.
func Merge(lists [][]index.Result, k int, newest bool) []index.Result {
	type hit struct {
		r     index.Result
		score float64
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
	out := make([]index.Result, len(all))
	for i, h := range all {
		out[i] = h.r
	}
	if newest {
		sort.SliceStable(out, func(i, j int) bool { return out[i].Date.After(out[j].Date) })
	}
	return out
}
