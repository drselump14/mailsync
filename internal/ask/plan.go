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
- International services (Google, GitHub, AWS, Apple, Amazon.com, airlines, SaaS): English words. Their bills say "invoice", "receipt", "payment", not 請求.
- Expand abbreviations to the name the sender writes: GCP = "Google Cloud", AWS = "Amazon Web Services", PR = "pull request".
- The user's mail accounts are: %s. When the question names one, add account:NAME to every search instead of using it as a word.
Rules: give 2-4 searches. Each search is 1-3 words. Put synonyms in one search with OR (e.g. 請求 OR 料金). Use only common, correctly written words. Never put dates or words like "last", "next", "terakhir", "bulan lalu" in a search.
sort: "newest" when the question wants the latest, last, next, current, or a recent period (last month, this week); otherwise "relevance".
Reply with ONLY JSON: {"queries": [...], "sort": "newest" or "relevance"}

Q: tagihan listrik terakhir berapa?
{"queries": ["電気料金 OR 電気ご使用量", "請求 OR ご請求", "東京電力 OR 東京ガス"], "sort": "newest"}
Q: when does my amazon package arrive?
{"queries": ["Amazon 発送 OR 配達", "Amazon shipped OR delivery"], "sort": "newest"}
Q: info sekolah anak bulan lalu
{"queries": ["小学校 OR 学校", "保護者 OR お知らせ"], "sort": "newest"}
Q: berapa tagihan AWS bulan ini?
{"queries": ["\"Amazon Web Services\" invoice OR billing", "AWS invoice OR receipt"], "sort": "newest"}`

// Rewrite asks the model for a Plan, and returns its raw reply too (for
// -vv). A reply that isn't usable JSON is an error; callers fall back to
// searching the question as typed.
func Rewrite(ctx context.Context, c *Client, question string, accounts []string) (Plan, string, error) {
	acc := "(unknown)"
	if len(accounts) > 0 {
		acc = strings.Join(accounts, ", ")
	}
	reply, err := c.Chat(ctx, []Message{
		{Role: "system", Content: fmt.Sprintf(rewriteSystem, acc)},
		{Role: "user", Content: "Q: " + question},
	}, 300)
	if err != nil {
		return Plan{}, "", err
	}
	p, err := ParsePlan(reply)
	return p, reply, err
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
