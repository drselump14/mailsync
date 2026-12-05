package index

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Hit is one message a query matched, without details: enough to score
// and order matches across several queries before fetching any text.
type Hit struct {
	ID   int64
	Key  string // Message-ID, or "#id" when there is none (copies share it)
	Date time.Time
}

// Matches returns every keyword match of query, one Hit per message
// (copies in several folders count once). Cheap even for thousands of
// matches: no snippets, no meaning-based search.
func (x *Index) Matches(ctx context.Context, query string) ([]Hit, error) {
	q, err := Parse(query)
	if err != nil {
		return nil, err
	}
	where, args, match := q.sql()
	if where == "" && match == "" {
		return nil, fmt.Errorf("empty query")
	}
	var sqlq string
	if match != "" {
		sqlq = `SELECT d.id, coalesce(d.msgid,''), coalesce(d.date,0) FROM fts JOIN docs d ON d.id = fts.rowid WHERE fts MATCH ?`
		args = append([]any{match}, args...)
		if where != "" {
			sqlq += " AND " + where
		}
	} else {
		sqlq = `SELECT d.id, coalesce(d.msgid,''), coalesce(d.date,0) FROM docs d WHERE ` + where
	}
	rows, err := x.db.QueryContext(ctx, sqlq, args...)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()
	var hits []Hit
	seen := map[string]bool{}
	for rows.Next() {
		var id, date int64
		var mid string
		if err := rows.Scan(&id, &mid, &date); err != nil {
			return nil, err
		}
		key := dedupeKey(id, mid)
		if seen[key] {
			continue
		}
		seen[key] = true
		hits = append(hits, Hit{ID: id, Key: key, Date: time.Unix(date, 0)})
	}
	return hits, rows.Err()
}

// Similar returns up to k messages close in meaning to query's text,
// passing its filters (account:, after:, ...), best first. Nil without an
// Embedder or text terms.
func (x *Index) Similar(ctx context.Context, query string, k int) ([]Hit, error) {
	if x.Embedder == nil {
		return nil, nil
	}
	q, err := Parse(query)
	if err != nil {
		return nil, err
	}
	text := q.semanticText()
	if text == "" {
		return nil, nil
	}
	r, err := x.semanticIDs(ctx, q, text, k)
	if err != nil || len(r.ids) == 0 {
		return nil, err
	}
	dates := map[int64]time.Time{}
	for start := 0; start < len(r.ids); start += 500 {
		chunk := r.ids[start:min(start+500, len(r.ids))]
		ph := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		qa := make([]any, len(chunk))
		for i, id := range chunk {
			qa[i] = id
		}
		rows, err := x.db.QueryContext(ctx, `SELECT id, coalesce(date,0) FROM docs WHERE id IN (`+ph+`)`, qa...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, date int64
			if err := rows.Scan(&id, &date); err != nil {
				rows.Close()
				return nil, err
			}
			dates[id] = time.Unix(date, 0)
		}
		rows.Close()
	}
	hits := make([]Hit, len(r.ids))
	for i, id := range r.ids {
		hits[i] = Hit{ID: id, Key: r.keys[i], Date: dates[id]}
	}
	return hits, nil
}

// Results fetches details for ids, in that order. Snippets come from the
// first of queries that matches each message (with the match in [ ]);
// messages none of them match get the start of the body.
func (x *Index) Results(ctx context.Context, ids []int64, queries []string) ([]Result, error) {
	byID := map[int64]Result{}
	for _, query := range queries {
		var rest []int64
		for _, id := range ids {
			if _, ok := byID[id]; !ok {
				rest = append(rest, id)
			}
		}
		if len(rest) == 0 {
			break
		}
		q, err := Parse(query)
		if err != nil {
			continue
		}
		if _, _, match := q.sql(); match != "" {
			if err := x.details(ctx, rest, match, byID); err != nil {
				return nil, err
			}
		}
	}
	var rest []int64
	for _, id := range ids {
		if _, ok := byID[id]; !ok {
			rest = append(rest, id)
		}
	}
	if err := x.details(ctx, rest, "", byID); err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(ids))
	for _, id := range ids {
		if r, ok := byID[id]; ok {
			out = append(out, r)
		}
	}
	return out, nil
}
