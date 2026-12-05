package ask

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Plan is how to look for the answer: a few keyword searches and an order.
type Plan struct {
	Queries []string `json:"queries"`
	Sort    string   `json:"sort"` // "newest" or "relevance"
}

// Newest reports whether the question wants the latest mail first.
func (p Plan) Newest() bool { return p.Sort == "newest" }

// The model writes only keywords and a sort order. Dates are left out on
// purpose: small models turn "latest" into after:<this month> and hide
// last month's bill. The answer step sees each message's date instead.
// The examples matter more than the rules for a 4B model: without them it
// keeps the question's own (Indonesian/English) words, which never appear
// in Japanese mail.
const rewriteSystem = `You turn a question about the user's own email into keyword searches for a mail search engine.
The mail is mostly Japanese, with some English and Indonesian. Searches match words literally, so use words that would be written IN the email:
- Japanese companies, schools, city office, banks, bills, deliveries in Japan: Japanese words.
- International services (GitHub, Google, Apple, Amazon.com, airlines): English words, keep brand names as they are.
Rules: give 2-4 searches. Each search is 1-2 words. Put synonyms in one search with OR (e.g. 請求 OR 料金). Use only common, correctly written words. Never put dates or words like "last", "next", "terakhir", "bulan lalu" in a search.
sort: "newest" when the question wants the latest, last, next, or current one; otherwise "relevance".
Reply with ONLY JSON: {"queries": [...], "sort": "newest" or "relevance"}

Q: tagihan listrik terakhir berapa?
{"queries": ["電気料金 OR 電気ご使用量", "請求 OR ご請求", "東京電力 OR 東京ガス"], "sort": "newest"}
Q: when does my amazon package arrive?
{"queries": ["Amazon 発送 OR 配達", "Amazon shipped OR delivery"], "sort": "newest"}
Q: info sekolah anak bulan lalu
{"queries": ["小学校 OR 学校", "保護者 OR お知らせ"], "sort": "relevance"}
Q: kapan jadwal servis mobil?
{"queries": ["車検 OR 点検", "整備 OR 予約"], "sort": "newest"}`

// Rewrite asks the model for a Plan. A reply that isn't usable JSON is an
// error; callers fall back to searching the question as typed.
func Rewrite(ctx context.Context, c *Client, question string) (Plan, error) {
	reply, err := c.Chat(ctx, []Message{
		{Role: "system", Content: rewriteSystem},
		{Role: "user", Content: "Q: " + question},
	}, 300)
	if err != nil {
		return Plan{}, err
	}
	return ParsePlan(reply)
}

// ParsePlan reads the model's reply: the first {...} in it (models wrap
// JSON in prose or code fences), with empty and repeated searches dropped.
func ParsePlan(reply string) (Plan, error) {
	i, j := strings.Index(reply, "{"), strings.LastIndex(reply, "}")
	if i < 0 || j < i {
		return Plan{}, fmt.Errorf("no JSON in reply: %q", clip(reply, 200))
	}
	var p Plan
	if err := json.Unmarshal([]byte(reply[i:j+1]), &p); err != nil {
		return Plan{}, fmt.Errorf("bad JSON in reply: %w", err)
	}
	seen := map[string]bool{}
	var qs []string
	for _, q := range p.Queries {
		q = strings.Join(strings.Fields(q), " ")
		if q == "" || seen[q] {
			continue
		}
		seen[q] = true
		qs = append(qs, q)
	}
	if len(qs) == 0 {
		return Plan{}, fmt.Errorf("reply has no searches")
	}
	if len(qs) > 4 {
		qs = qs[:4]
	}
	p.Queries = qs
	if p.Sort != "newest" {
		p.Sort = "relevance"
	}
	return p, nil
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
