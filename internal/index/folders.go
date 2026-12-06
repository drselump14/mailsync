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
	q, err := Parse(query)
	if err != nil {
		return 0, 0, err
	}
	where, args, match := q.sql()
	if match != "" || (where == "" && query != "") {
		return 0, 0, errors.New("count: only filters (is: folder: account: after: before:)")
	}
	if where == "" { // "": every message
		where = "1"
	}
	err = x.db.QueryRowContext(ctx, `SELECT count(DISTINCT coalesce(nullif(d.msgid,''), d.key)),
		count(DISTINCT CASE WHEN instr(coalesce(d.flags,''), 'S') = 0 THEN coalesce(nullif(d.msgid,''), d.key) END)
		FROM docs d WHERE `+where, args...).Scan(&total, &unread)
	return total, unread, err
}
