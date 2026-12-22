package index

import (
	"context"
	"errors"
)

// FolderStat counts one folder's messages.
type FolderStat struct {
	Account, Folder        string
	Total, Unread, Starred int
}

// Folders lists every indexed folder with its counts, by account.
func (x *Index) Folders(ctx context.Context) ([]FolderStat, error) {
	rows, err := x.db.QueryContext(ctx, `SELECT account, folder, count(*),
		sum(instr(coalesce(flags,''), 'S') = 0), sum(instr(coalesce(flags,''), 'F') > 0)
		FROM docs GROUP BY account, folder ORDER BY account, folder`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FolderStat
	for rows.Next() {
		var f FolderStat
		if err := rows.Scan(&f.Account, &f.Folder, &f.Total, &f.Unread, &f.Starred); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// CountQuery counts the messages a filter-only query matches (is:,
// folder:, account:, after:...; no text terms), each Message-ID once, and
// how many of them are unread. "" counts every message.
func (x *Index) CountQuery(ctx context.Context, query string) (total, unread int, err error) {
	q, err := x.parse(ctx, query)
	if err != nil {
		return 0, 0, err
	}
	where, args, match := q.sql()
	if match != "" || (where == "" && query != "") {
		return 0, 0, errors.New("count: only filters (is: folder: account: after: before: event:)")
	}
	if where == "" { // "": every message
		where = "1"
	}
	// d.id, not d.key: every index has it, so a date filter counts from
	// docs_page alone instead of reading each message's row, body and all.
	err = x.db.QueryRowContext(ctx, `SELECT count(DISTINCT coalesce(nullif(d.msgid,''), d.id)),
		count(DISTINCT CASE WHEN instr(coalesce(d.flags,''), 'S') = 0 THEN coalesce(nullif(d.msgid,''), d.id) END)
		FROM docs d WHERE `+where, args...).Scan(&total, &unread)
	return total, unread, err
}

// Page lists matches offset..offset+limit of a query, newest first, each
// Message-ID once, without snippets or semantic matches: for browsing a
// folder page by page.
func (x *Index) Page(ctx context.Context, query string, offset, limit int) ([]Result, error) {
	q, err := x.parse(ctx, query)
	if err != nil {
		return nil, err
	}
	where, args, match := q.sql()
	var sqlq string
	switch {
	case match != "":
		sqlq = `SELECT d.id, coalesce(d.msgid,'') FROM fts JOIN docs d ON d.id = fts.rowid WHERE fts MATCH ?`
		args = append([]any{match}, args...)
		if where != "" {
			sqlq += " AND " + where
		}
	case where != "":
		sqlq = `SELECT d.id, coalesce(d.msgid,'') FROM docs d WHERE ` + where
	default:
		return nil, errors.New("empty query")
	}
	sqlq += " ORDER BY d.date DESC"
	n := offset + limit
	if q.events != nil {
		n = 0 // all of them: sorted by event time
	}
	r, err := x.rankedIDs(ctx, sqlq, args, n)
	if err != nil {
		return nil, err
	}
	if q.events != nil {
		q.byEventTime(r.ids)
		r.ids = r.ids[:min(offset+limit, len(r.ids))]
	}
	if offset >= len(r.ids) {
		return nil, nil
	}
	ids := r.ids[offset:]
	byID := map[int64]Result{}
	if err := x.details(ctx, ids, "", byID); err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(ids))
	for _, id := range ids {
		if res, ok := byID[id]; ok {
			res.setEvent(q)
			out = append(out, res)
		}
	}
	return out, nil
}
