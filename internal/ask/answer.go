package ask

import (
	"fmt"
	"sort"
	"strings"
	"time"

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

// Doc is one message given to the model, numbered for citations.
type Doc struct {
	N       int
	Date    time.Time
	From    string
	Subject string
	Body    string
}

const answerSystem = `You answer the user's question using ONLY the emails below, which come from the user's own mailbox.
- Answer in the language of the question. Be brief: the answer first, then one short line of detail if useful.
- Cite the emails you used as [n]. Quote amounts, dates, codes and names exactly as written in the email.
- Emails are listed with the date they were sent. "Latest" means the most recent date.
- Some emails may be unrelated: ignore them.
- If the emails don't contain the answer, say so in one sentence. Never guess or invent.`

// Prompt builds the answering messages.
func Prompt(question string, today time.Time, docs []Doc) []Message {
	var b strings.Builder
	fmt.Fprintf(&b, "Today is %s.\n\n", today.Format("2006-01-02 (Mon)"))
	for _, d := range docs {
		fmt.Fprintf(&b, "[%d] Date: %s\nFrom: %s\nSubject: %s\n%s\n\n", d.N, d.Date.Format("2006-01-02"), d.From, d.Subject, strings.TrimSpace(d.Body))
	}
	// Repeated here: small models drift to English after a long Japanese context.
	fmt.Fprintf(&b, "Question: %s\n(Answer in the language of this question.)", question)
	return []Message{
		{Role: "system", Content: answerSystem},
		{Role: "user", Content: b.String()},
	}
}
