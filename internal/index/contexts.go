package index

import (
	"context"
	"database/sql"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Contexts are LLM-written notes on mail (an English summary, key facts,
// people...), keyed by Message-ID, in a database of their own that is only
// read here. They find mail by what it is about: "hospital appointment"
// finds a Japanese clinic's 受付完了 mail.
type Contexts struct{ db *sql.DB }

// OpenContexts opens a context database. A missing file is no error: the
// result is nil, and searches do without.
func OpenContexts(path string) (*Contexts, error) {
	if path == "" {
		return nil, nil
	}
	if _, err := os.Stat(path); err != nil {
		return nil, nil
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil, err
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM (SELECT rowid FROM email_ctx_fts LIMIT 1)`).Scan(&n); err != nil {
		db.Close()
		return nil, err
	}
	return &Contexts{db}, nil
}

func (c *Contexts) Close() error { return c.db.Close() }

const (
	// contextDepth is how many notes a search looks at, before its
	// filters (account:, after:, ...) are applied.
	contextDepth = 2000
	// prefixMin: words this long also match longer forms (refund:
	// refunded). Shorter ones, and numbers, match whole words only (car:
	// not card).
	prefixMin = 4
)

// contextMatch is the query for the notes: every group of words must
// match. "" when the query has no free text, or restricts text to a field.
func (q *Query) contextMatch() string {
	var groups []string
	for _, g := range q.Groups {
		var ors []string
		for _, t := range g {
			if t.Field != "" {
				return ""
			}
			if !strings.ContainsFunc(t.Text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
				continue
			}
			s := ftsString(t.Text)
			if utf8.RuneCountInString(t.Text) >= prefixMin && !strings.ContainsFunc(t.Text, unicode.IsDigit) {
				s += "*"
			}
			ors = append(ors, s)
		}
		if len(ors) > 0 {
			groups = append(groups, "("+strings.Join(ors, " OR ")+")")
		}
	}
	return strings.Join(groups, " AND ")
}

// contextIDs ranks the messages whose notes match the query and that pass
// its other filters. summaries has each one's summary.
func (x *Index) contextIDs(ctx context.Context, q *Query, k int) (r ranking, summaries map[int64]string, err error) {
	match := ""
	if x.Contexts != nil && q.events == nil {
		match = q.contextMatch()
	}
	if match == "" {
		return r, nil, nil
	}
	type note struct{ msgid, summary string }
	var notes []note
	// Weights: subject, sender, summary, key facts, actions, people.
	rows, err := x.Contexts.db.QueryContext(ctx, `SELECT e.id, coalesce(e.summary,'') FROM (
		SELECT rowid AS r, bm25(email_ctx_fts, 4.0, 2.0, 3.0, 2.0, 1.5, 1.5) AS s FROM email_ctx_fts
		WHERE email_ctx_fts MATCH ? ORDER BY s LIMIT ?) JOIN email_ctx e ON e.rowid = r ORDER BY s`, match, contextDepth)
	if err != nil {
		return r, nil, err
	}
	for rows.Next() {
		var n note
		if err := rows.Scan(&n.msgid, &n.summary); err != nil {
			rows.Close()
			return r, nil, err
		}
		notes = append(notes, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return r, nil, err
	}
	fq := *q
	fq.Groups = nil
	where, args, _ := fq.sql()
	summaries = map[int64]string{}
	for chunk := range slices.Chunk(notes, 500) {
		qa := make([]any, 0, len(chunk)+len(args))
		for _, n := range chunk {
			qa = append(qa, n.msgid)
		}
		sqlq := `SELECT d.id, d.msgid FROM docs d WHERE d.msgid IN (` + strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",") + `)`
		if where != "" {
			sqlq += " AND " + where
			qa = append(qa, args...)
		}
		ids := map[string]int64{}
		rows, err := x.db.QueryContext(ctx, sqlq, qa...)
		if err != nil {
			return r, nil, err
		}
		for rows.Next() {
			var id int64
			var mid string
			if err := rows.Scan(&id, &mid); err != nil {
				rows.Close()
				return r, nil, err
			}
			if old, ok := ids[mid]; !ok || id < old {
				ids[mid] = id
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return r, nil, err
		}
		for _, n := range chunk {
			id, ok := ids[n.msgid]
			if !ok {
				continue
			}
			if _, dup := summaries[id]; dup {
				continue
			}
			summaries[id] = n.summary
			r.ids, r.keys = append(r.ids, id), append(r.keys, dedupeKey(id, n.msgid))
			if len(r.ids) >= k {
				return r, summaries, nil
			}
		}
	}
	return r, summaries, nil
}

// About returns up to k messages whose notes match query, best first. Nil
// without Contexts.
func (x *Index) About(ctx context.Context, query string, k int) ([]Hit, error) {
	q, err := x.parse(ctx, query)
	if err != nil {
		return nil, err
	}
	r, _, err := x.contextIDs(ctx, q, k)
	if err != nil || len(r.ids) == 0 {
		return nil, err
	}
	dates, err := x.dates(ctx, r.ids)
	if err != nil {
		return nil, err
	}
	hits := make([]Hit, len(r.ids))
	for i, id := range r.ids {
		hits[i] = Hit{ID: id, Key: r.keys[i], Date: dates[id]}
	}
	return hits, nil
}

func (x *Index) dates(ctx context.Context, ids []int64) (map[int64]time.Time, error) {
	out := map[int64]time.Time{}
	for chunk := range slices.Chunk(ids, 500) {
		qa := make([]any, len(chunk))
		for i, id := range chunk {
			qa[i] = id
		}
		rows, err := x.db.QueryContext(ctx, `SELECT id, coalesce(date,0) FROM docs WHERE id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")+`)`, qa...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, date int64
			if err := rows.Scan(&id, &date); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = time.Unix(date, 0)
		}
		rows.Close()
	}
	return out, nil
}
