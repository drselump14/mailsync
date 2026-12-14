package ask

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Plan is how to look for the answer: a few keyword searches, an order,
// and optionally a date range the mail must be in.
type Plan struct {
	Queries []string `json:"queries"`
	Sort    string   `json:"sort"`   // "newest" or "relevance"
	After   string   `json:"after"`  // YYYY-MM-DD or ""
	Before  string   `json:"before"` // YYYY-MM-DD or ""
	// Event: the question is about meetings or events, and After/Before
	// are when those take place, not when the mail was sent.
	Event bool `json:"event"`
}

// Newest reports whether the question wants the latest mail first.
func (p Plan) Newest() bool { return p.Sort == "newest" }

// Filter adds the plan's date range to a search.
func (p Plan) Filter(q string) string {
	if p.Event {
		last, _ := time.Parse("2006-01-02", p.Before)
		return strings.TrimSpace(q + " event:" + p.After + ".." + last.AddDate(0, 0, -1).Format("2006-01-02"))
	}
	if p.After != "" {
		q += " after:" + p.After
	}
	if p.Before != "" {
		q += " before:" + p.Before
	}
	return q
}

// The examples matter more than the rules: without them a model keeps the
// question's own (Indonesian/English) words, which never appear in
// Japanese mail. Dates come only from the DATES line the user message
// carries (computed here, not by the model), and only for a named period:
// "latest" must not become a date filter, or last month's bill is hidden.
const rewriteSystem = `You turn a question about the user's own email into keyword searches for a mail search engine.
The mail is mostly Japanese, with some English and Indonesian. Searches match words literally, so use words that would be written IN the email:
- Japanese companies, schools, city office, banks, bills, deliveries in Japan: Japanese words.
- International services (Google, GitHub, AWS, Apple, Amazon.com, airlines, SaaS): English words. Their bills say "invoice", "receipt", "payment", not 請求.
- Keep every name from the question (shop, company, service, person, product) in EVERY search, spelled as in the question: it is the most specific word. Never replace a name with generic words.
- Expand abbreviations to the name the sender writes: GCP = "Google Cloud", AWS = "Amazon Web Services", PR = "pull request".
- The user's mail accounts are: %s. When the question names one, add account:NAME to every search instead of using it as a word.
Rules: give 2-4 searches. Each search is 1-3 words. Put synonyms in one search with OR (e.g. 請求 OR 料金). The first search should be the most specific one. Use only common, correctly written words. Never put dates or words like "last", "next", "terakhir", "bulan lalu" in a search.
sort: "newest" when the question wants the latest, last, next or current one; otherwise "relevance".
after/before: ONLY when the question names a period (last month, this year, in 2025, minggu lalu). Copy the dates from the DATES line; before is exclusive. Leave both "" for "latest", "last", "terakhir", "recent" without a period, and for any question without one.
A bill, invoice or statement FOR a period is emailed after it ends: for those, set before one month later (last month's bill: after = first day of last month, before = first day of next month).
event: true when the question asks for meetings, appointments, calendar invitations or events by when they TAKE PLACE (tomorrow, next week, on Friday, upcoming); otherwise false. Then after/before are the days the event takes place: copy BOTH from the DATES line; for upcoming events without a period use after = today, before = "". Searches then hold only the topic or person asked about, plus account:NAME; leave out words like meeting, invitation, 会議, 招待 (every result is an invitation already). With no topic, give one search: just account:NAME, or "".
Reply with ONLY JSON: {"queries": [...], "sort": "newest" or "relevance", "after": "", "before": "", "event": false}

Examples (their DATES were: next week = after 2026-12-07 before 2026-12-14; last month = after 2026-11-01 before 2026-12-01; next month = after 2027-01-01; this year = after 2026-01-01):
Q: work meeting invitations for next week
{"queries": ["account:work"], "sort": "newest", "after": "2026-12-07", "before": "2026-12-14", "event": true}
Q: kapan meeting budget minggu depan?
{"queries": ["予算 OR budget"], "sort": "newest", "after": "2026-12-07", "before": "2026-12-14", "event": true}
Q: tagihan listrik terakhir berapa?
{"queries": ["電気料金 OR 電気ご使用量", "請求 OR ご請求", "東京電力 OR 東京ガス"], "sort": "newest", "after": "", "before": ""}
Q: order tokobaru kapan datang
{"queries": ["tokobaru order OR 注文", "tokobaru 発送 OR shipped", "tokobaru delivery OR 配達"], "sort": "newest", "after": "", "before": ""}
Q: when does my amazon package arrive?
{"queries": ["Amazon 発送 OR 配達", "Amazon shipped OR delivery"], "sort": "newest", "after": "", "before": ""}
Q: info sekolah anak bulan lalu
{"queries": ["小学校 OR 学校", "保護者 OR お知らせ"], "sort": "newest", "after": "2026-11-01", "before": "2026-12-01"}
Q: tagihan kartu kredit bulan lalu
{"queries": ["ご利用明細 OR ご請求", "カード 請求額"], "sort": "newest", "after": "2026-11-01", "before": "2027-01-01"}
Q: berapa tagihan AWS tahun ini?
{"queries": ["\"Amazon Web Services\" invoice OR billing", "AWS invoice OR receipt"], "sort": "newest", "after": "2026-01-01", "before": ""}`

// dates lists the periods a question may name, as of today, so the model
// copies dates instead of computing them.
func dates(today time.Time) string {
	d := func(t time.Time) string { return t.Format("2006-01-02") }
	y, m, _ := today.Date()
	loc := today.Location()
	day := time.Date(y, m, today.Day(), 0, 0, 0, 0, loc)
	month := time.Date(y, m, 1, 0, 0, 0, 0, loc)
	year := time.Date(y, 1, 1, 0, 0, 0, 0, loc)
	week := day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7)) // Monday
	var days []string
	for i := 2; i <= 7; i++ {
		t := day.AddDate(0, 0, i)
		days = append(days, fmt.Sprintf("%s = after %s before %s", t.Weekday(), d(t), d(t.AddDate(0, 0, 1))))
	}
	return fmt.Sprintf("DATES: today = %s (%s); tomorrow = after %s before %s; coming days: %s; "+
		"this week = after %s before %s; next week = after %s before %s; last week = after %s before %s; "+
		"this month = after %s before %s; last month = after %s before %s; next month = after %s before %s; "+
		"this year = after %s; last year = after %s before %s; a year Y = after Y-01-01 before (Y+1)-01-01",
		d(day), day.Weekday(), d(day.AddDate(0, 0, 1)), d(day.AddDate(0, 0, 2)), strings.Join(days, ", "),
		d(week), d(week.AddDate(0, 0, 7)), d(week.AddDate(0, 0, 7)), d(week.AddDate(0, 0, 14)), d(week.AddDate(0, 0, -7)), d(week),
		d(month), d(month.AddDate(0, 1, 0)), d(month.AddDate(0, -1, 0)), d(month), d(month.AddDate(0, 1, 0)), d(month.AddDate(0, 2, 0)),
		d(year), d(year.AddDate(-1, 0, 0)), d(year))
}

// Rewrite asks the model for a Plan, and returns its raw reply too (for
// -vv). A reply that isn't usable JSON is an error; callers fall back to
// searching the question as typed.
func Rewrite(ctx context.Context, c LLM, question string, accounts []string, today time.Time) (Plan, string, error) {
	acc := "(unknown)"
	if len(accounts) > 0 {
		acc = strings.Join(accounts, ", ")
	}
	reply, err := c.Chat(ctx, []Message{
		{Role: "system", Content: fmt.Sprintf(rewriteSystem, acc)},
		{Role: "user", Content: dates(today) + "\nQ: " + question},
	}, 300)
	if err != nil {
		return Plan{}, "", err
	}
	p, err := ParsePlan(reply)
	p.bound(today)
	return p, reply, err
}

// upcomingDays is how far ahead "upcoming" events are looked for.
const upcomingDays = 60

// bound gives an event search both its dates: from today, for
// upcomingDays, where the question names none.
func (p *Plan) bound(today time.Time) {
	if !p.Event {
		return
	}
	if p.After == "" {
		p.After = today.Format("2006-01-02")
	}
	if p.Before <= p.After {
		t, _ := time.Parse("2006-01-02", p.After)
		p.Before = t.AddDate(0, 0, upcomingDays).Format("2006-01-02")
	}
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
		// Models sometimes write the date range into a search: lift it
		// into the plan, so it applies to every search.
		var words []string
		for _, w := range strings.Fields(q) {
			if d, ok := strings.CutPrefix(w, "after:"); ok {
				if p.After == "" {
					p.After = d
				}
				continue
			}
			if d, ok := strings.CutPrefix(w, "before:"); ok {
				if p.Before == "" {
					p.Before = d
				}
				continue
			}
			if strings.HasPrefix(w, "event:") {
				continue // the plan's dates decide
			}
			words = append(words, w)
		}
		q = strings.Join(words, " ")
		if q == "" || seen[q] {
			continue
		}
		seen[q] = true
		qs = append(qs, q)
	}
	if len(qs) == 0 && p.Event {
		qs = []string{""} // every event in the period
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
	// A malformed date would make every search fail to parse: drop it.
	for _, d := range []*string{&p.After, &p.Before} {
		if _, err := time.Parse("2006-01-02", *d); err != nil {
			*d = ""
		}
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
