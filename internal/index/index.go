// Package index is mailsync's full-text search index: SQLite FTS5 with the
// trigram tokenizer, so any substring of 3+ characters matches in any
// language (Japanese included); shorter terms fall back to LIKE.
package index

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/msginfo"
)

const schema = `
CREATE TABLE IF NOT EXISTS docs (
  id INTEGER PRIMARY KEY,
  key TEXT NOT NULL UNIQUE,      -- account/localfolder/basename (stable across flag renames)
  path TEXT NOT NULL,
  account TEXT NOT NULL,
  folder TEXT NOT NULL,          -- local folder name
  msgid TEXT, date INTEGER, flags TEXT,
  subject TEXT, sender TEXT, recipients TEXT, body TEXT
);
CREATE INDEX IF NOT EXISTS docs_msgid ON docs(msgid);
CREATE INDEX IF NOT EXISTS docs_date ON docs(date);
CREATE VIRTUAL TABLE IF NOT EXISTS fts USING fts5(
  subject, sender, recipients, body, content='docs', content_rowid='id', tokenize='trigram');
CREATE TRIGGER IF NOT EXISTS docs_ai AFTER INSERT ON docs BEGIN
  INSERT INTO fts(rowid, subject, sender, recipients, body) VALUES (new.id, new.subject, new.sender, new.recipients, new.body);
END;
CREATE TRIGGER IF NOT EXISTS docs_ad AFTER DELETE ON docs BEGIN
  INSERT INTO fts(fts, rowid, subject, sender, recipients, body) VALUES ('delete', old.id, old.subject, old.sender, old.recipients, old.body);
  DELETE FROM grams WHERE rowid = old.id;
END;
-- short (1–2 char) terms: CJK bigrams + short words; filled from Go
CREATE VIRTUAL TABLE IF NOT EXISTS grams USING fts5(g, content='', contentless_delete=1);
`

// schemaVersion: bump to rebuild the index when extraction/layout changes.
const schemaVersion = 2

// MaxBody is how much decoded body text is indexed per message.
const MaxBody = 32 << 10

type Index struct{ db *sql.DB }

func Open(path string) (*Index, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var v int
	_ = db.QueryRow(`PRAGMA user_version`).Scan(&v)
	if v != schemaVersion {
		// Older layout: start over (the next Update re-indexes everything).
		for _, s := range []string{"DROP TRIGGER IF EXISTS docs_ai", "DROP TRIGGER IF EXISTS docs_ad",
			"DROP TABLE IF EXISTS fts", "DROP TABLE IF EXISTS grams", "DROP TABLE IF EXISTS docs"} {
			if _, err := db.Exec(s); err != nil {
				db.Close()
				return nil, fmt.Errorf("index reset: %w", err)
			}
		}
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("index schema: %w", err)
	}
	if v != schemaVersion {
		if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &Index{db: db}, nil
}

func (x *Index) Close() error { return x.db.Close() }

// Source is one account's maildir tree.
type Source struct {
	Account string
	Root    string // account maildir root (folders are its subdirectories)
}

type Stats struct {
	Added, Renamed, Removed, Unchanged int
	Elapsed                            time.Duration
}

func (s Stats) String() string {
	return fmt.Sprintf("+%d added, %d renamed, -%d removed, %d unchanged (%s)",
		s.Added, s.Renamed, s.Removed, s.Unchanged, s.Elapsed.Round(time.Millisecond))
}

type fileRef struct{ path, folder, flags string }

// scan lists messages under root: key -> file. Folders are directories
// containing cur/ (offlineimap layout: flat, "." separated names).
func scan(src Source) (map[string]fileRef, error) {
	out := map[string]fileRef{}
	ents, err := os.ReadDir(src.Root)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		folder := e.Name()
		for _, sub := range []string{"cur", "new"} {
			files, err := os.ReadDir(filepath.Join(src.Root, folder, sub))
			if err != nil {
				continue
			}
			for _, f := range files {
				name := f.Name()
				if f.IsDir() || strings.HasPrefix(name, ".") {
					continue
				}
				base, _, _ := strings.Cut(name, ":2,")
				out[src.Account+"/"+folder+"/"+base] = fileRef{
					path: filepath.Join(src.Root, folder, sub, name), folder: folder, flags: flagsOf(name, sub)}
			}
		}
	}
	return out, nil
}

// flagsOf: maildir flags; files in new/ without info are unseen.
func flagsOf(name, sub string) string { return maildir.NormFlags(maildir.FlagsOf(name)) }

// Update brings the index in line with the maildirs: parses new files,
// updates renamed ones (flag changes) cheaply, drops removed ones.
// progress (optional) is called with done/total for new files.
func (x *Index) Update(ctx context.Context, srcs []Source, progress func(done, total int)) (Stats, error) {
	start := time.Now()
	var st Stats
	current := map[string]fileRef{}
	accounts := map[string]bool{}
	for _, s := range srcs {
		m, err := scan(s)
		if err != nil {
			return st, fmt.Errorf("scan %s: %w", s.Account, err)
		}
		for k, v := range m {
			current[k] = v
		}
		accounts[s.Account] = true
	}
	known := map[string][2]string{} // key -> path, flags
	rows, err := x.db.QueryContext(ctx, `SELECT key, path, flags FROM docs`)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var k, p, f string
		if err := rows.Scan(&k, &p, &f); err != nil {
			rows.Close()
			return st, err
		}
		known[k] = [2]string{p, f}
	}
	rows.Close()

	tx, err := x.db.BeginTx(ctx, nil)
	if err != nil {
		return st, err
	}
	defer tx.Rollback()
	del, _ := tx.Prepare(`DELETE FROM docs WHERE key = ?`)
	upd, _ := tx.Prepare(`UPDATE docs SET path = ?, flags = ? WHERE key = ?`)
	ins, _ := tx.Prepare(`INSERT INTO docs(key, path, account, folder, msgid, date, flags, subject, sender, recipients, body)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`)
	insG, _ := tx.Prepare(`INSERT INTO grams(rowid, g) VALUES (?, ?)`)
	for k := range known {
		acct, _, _ := strings.Cut(k, "/")
		if _, ok := current[k]; !ok && accounts[acct] {
			if _, err := del.Exec(k); err != nil {
				return st, err
			}
			st.Removed++
		}
	}
	var fresh []string
	for k, f := range current {
		old, ok := known[k]
		switch {
		case !ok:
			fresh = append(fresh, k)
		case old[0] != f.path || old[1] != f.flags:
			if _, err := upd.Exec(f.path, f.flags, k); err != nil {
				return st, err
			}
			st.Renamed++
		default:
			st.Unchanged++
		}
	}
	for i, k := range fresh {
		if ctx.Err() != nil {
			break // keep what's done; the next Update continues
		}
		f := current[k]
		data, err := os.ReadFile(f.path)
		if err != nil {
			continue // moved meanwhile
		}
		d := msginfo.Extract(data, MaxBody)
		acct, _, _ := strings.Cut(k, "/")
		res, err := ins.Exec(k, f.path, acct, f.folder, d.MessageID, d.Date, f.flags, d.Subject, d.From, d.To, d.Body)
		if err != nil {
			return st, fmt.Errorf("index %s: %w", f.path, err)
		}
		if id, err := res.LastInsertId(); err == nil {
			if _, err := insG.Exec(id, grams(d.Subject+" "+d.From+" "+d.To+" "+d.Body)); err != nil {
				return st, fmt.Errorf("index grams %s: %w", f.path, err)
			}
		}
		st.Added++
		if progress != nil && (i%500 == 0 || i == len(fresh)-1) {
			progress(i+1, len(fresh))
		}
		if i > 0 && i%5000 == 0 { // commit in chunks so a long first build survives interruption
			if err := tx.Commit(); err != nil {
				return st, err
			}
			if tx, err = x.db.BeginTx(ctx, nil); err != nil {
				return st, err
			}
			ins, _ = tx.Prepare(`INSERT INTO docs(key, path, account, folder, msgid, date, flags, subject, sender, recipients, body)
				VALUES (?,?,?,?,?,?,?,?,?,?,?)`)
			insG, _ = tx.Prepare(`INSERT INTO grams(rowid, g) VALUES (?, ?)`)
		}
	}
	if err := tx.Commit(); err != nil {
		return st, err
	}
	st.Elapsed = time.Since(start)
	return st, nil
}

// Result is one matching message (deduplicated by Message-ID).
type Result struct {
	Path, Account, Folder, MessageID, Flags string
	Subject, From, Snippet                  string
	Date                                    time.Time
}

// Search runs a query; results are ranked (bm25) when text terms are
// present, else newest first. Duplicates (same Message-ID) are merged.
// limit 0 = all results, without snippets (fast counting/listing).
func (x *Index) Search(ctx context.Context, query string, limit int) ([]Result, error) {
	q, err := Parse(query)
	if err != nil {
		return nil, err
	}
	where, args, match := q.sql()
	if where == "" && match == "" {
		return nil, fmt.Errorf("empty query")
	}
	// Phase 1: ranked ids only (cheap even for 40k matches).
	var sqlq string
	if match != "" {
		sqlq = `SELECT d.id, coalesce(d.msgid,'') FROM fts JOIN docs d ON d.id = fts.rowid WHERE fts MATCH ?`
		args = append([]any{match}, args...)
		if where != "" {
			sqlq += " AND " + where
		}
		sqlq += " ORDER BY bm25(fts, 5.0, 3.0, 2.0, 1.0)"
	} else {
		sqlq = `SELECT d.id, coalesce(d.msgid,'') FROM docs d WHERE ` + where + ` ORDER BY d.date DESC`
	}
	rows, err := x.db.QueryContext(ctx, sqlq, args...)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	seen := map[string]bool{}
	var ids []int64
	for rows.Next() {
		var id int64
		var mid string
		if err := rows.Scan(&id, &mid); err != nil {
			rows.Close()
			return nil, err
		}
		key := mid
		if key == "" {
			key = fmt.Sprint("#", id)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		ids = append(ids, id)
		if limit > 0 && len(ids) >= limit {
			break
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Phase 2: details (+ snippets when a limit is set) for those ids only.
	out := make([]Result, 0, len(ids))
	snip := limit > 0 && match != ""
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(start+500, len(ids))]
		ph := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		cargs := make([]any, 0, len(chunk)+1)
		var detail string
		if snip {
			detail = `SELECT d.id, d.path, d.account, d.folder, coalesce(d.msgid,''), d.flags, coalesce(d.subject,''), coalesce(d.sender,''), coalesce(d.date,0),
				snippet(fts, 3, '[', ']', '…', 12) FROM fts JOIN docs d ON d.id = fts.rowid WHERE fts MATCH ? AND fts.rowid IN (` + ph + `)`
			cargs = append(cargs, match)
		} else {
			detail = `SELECT d.id, d.path, d.account, d.folder, coalesce(d.msgid,''), d.flags, coalesce(d.subject,''), coalesce(d.sender,''), coalesce(d.date,0),
				substr(coalesce(d.body,''), 1, 100) FROM docs d WHERE d.id IN (` + ph + `)`
		}
		for _, id := range chunk {
			cargs = append(cargs, id)
		}
		r2, err := x.db.QueryContext(ctx, detail, cargs...)
		if err != nil {
			return nil, fmt.Errorf("search details: %w", err)
		}
		byID := map[int64]Result{}
		for r2.Next() {
			var r Result
			var id, date int64
			if err := r2.Scan(&id, &r.Path, &r.Account, &r.Folder, &r.MessageID, &r.Flags, &r.Subject, &r.From, &date, &r.Snippet); err != nil {
				r2.Close()
				return nil, err
			}
			r.Date = time.Unix(date, 0)
			byID[id] = r
		}
		r2.Close()
		for _, id := range chunk { // keep phase-1 order
			if r, ok := byID[id]; ok {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

// PathOf returns a file path for a Message-ID ("" if not indexed).
func (x *Index) PathOf(msgid string) string {
	var p string
	_ = x.db.QueryRow(`SELECT path FROM docs WHERE trim(msgid, '<>') = ? LIMIT 1`, strings.Trim(msgid, "<>")).Scan(&p)
	return p
}

// Count returns how many messages are indexed.
func (x *Index) Count() (int, error) {
	var n int
	err := x.db.QueryRow(`SELECT count(*) FROM docs`).Scan(&n)
	return n, err
}

// Optimize merges FTS segments (after a big build).
func (x *Index) Optimize() error {
	_, err := x.db.Exec(`INSERT INTO fts(fts) VALUES('optimize')`)
	return err
}
