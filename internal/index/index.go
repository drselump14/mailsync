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
	"slices"
	"sort"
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
-- Covering index for flag counts (sidebar): scanning docs reads every
-- body, this reads a few MB.
CREATE INDEX IF NOT EXISTS docs_counts ON docs(account, folder, flags, msgid, key);
-- Covering index for browsing folders newest first (Page): date order
-- plus every column the filters and de-duplication read.
CREATE INDEX IF NOT EXISTS docs_page ON docs(date, msgid, flags, account, folder);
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

type Index struct {
	db *sql.DB
	// Embedder enables hybrid (keyword + semantic) ranking in Search.
	Embedder Embedder
	// Contexts adds mail found by its notes to Search.
	Contexts *Contexts
	// NewestFirst: Search returns the newest matches, sorted by date,
	// instead of the most relevant.
	NewestFirst bool
}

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
			"DROP TRIGGER IF EXISTS docs_ad_vec", "DROP TABLE IF EXISTS vecs",
			"DROP TRIGGER IF EXISTS docs_ad_events", "DROP TRIGGER IF EXISTS docs_ai_events",
			"DROP TABLE IF EXISTS events", "DROP TABLE IF EXISTS events_todo",
			"DROP TABLE IF EXISTS fts", "DROP TABLE IF EXISTS grams", "DROP TABLE IF EXISTS docs"} {
			if _, err := db.Exec(s); err != nil {
				db.Close()
				return nil, fmt.Errorf("index reset: %w", err)
			}
		}
	}
	if _, err := db.Exec(schema + vecSchema + eventSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("index schema: %w", err)
	}
	if err := queueEvents(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("index events: %w", err)
	}
	if v != schemaVersion {
		if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &Index{db: db}, nil
}

// OpenRead opens the index for queries only. It writes nothing, so it does
// not wait for the daemon while that is indexing, and several queries run
// at once. An index not there yet, or of another version, is opened (and
// made) by Open.
func OpenRead(path string) (*Index, error) {
	if _, err := os.Stat(path); err != nil {
		return Open(path)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=query_only(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	var v, tables int
	err = db.QueryRow(`SELECT (SELECT user_version FROM pragma_user_version),
		(SELECT count(*) FROM sqlite_master WHERE name IN ('docs', 'docs_page', 'docs_counts', 'fts', 'grams', 'vecs', 'meta', 'events'))`).Scan(&v, &tables)
	if err != nil || v != schemaVersion || tables != 8 {
		db.Close()
		return Open(path)
	}
	return &Index{db: db}, nil
}

func (x *Index) Close() error {
	if x.Contexts != nil {
		x.Contexts.Close()
	}
	return x.db.Close()
}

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
	if err := x.updateEvents(ctx); err != nil && ctx.Err() == nil {
		return st, err
	}
	st.Elapsed = time.Since(start)
	return st, nil
}

// Result is one matching message (deduplicated by Message-ID).
type Result struct {
	ID                                      int64 // index row id
	Path, Account, Folder, MessageID, Flags string
	Subject, From, Snippet                  string
	Date                                    time.Time
	Semantic                                bool // matched by meaning only (no keyword hit)
	// Event is when the message's event takes place (event: searches
	// only, else zero).
	Event  time.Time
	AllDay bool
}

// setEvent fills in Event for a result of q.
func (r *Result) setEvent(q *Query) {
	if o, ok := q.events[r.ID]; ok {
		r.Event, r.AllDay = o.start.Local(), o.allDay
	}
}

// When is the day to list the message under: its event's in event:
// searches, else the day it was sent.
func (r Result) When() time.Time {
	if !r.Event.IsZero() {
		return r.Event
	}
	return r.Date
}

// Title is the subject, after the event's time in event: searches.
func (r Result) Title() string {
	if r.Event.IsZero() || r.AllDay {
		return r.Subject
	}
	return r.Event.Format("15:04") + " " + r.Subject
}

// Search runs a query; results are ranked (bm25) when text terms are
// present, else newest first. With an Embedder and a limit, text queries
// are hybrid: keyword and semantic rankings merged by reciprocal rank
// fusion, so mail about the same thing matches without the exact words.
// Duplicates (same Message-ID) are merged. limit 0 = all results, without
// snippets (fast counting/listing).
func (x *Index) Search(ctx context.Context, query string, limit int) ([]Result, error) {
	return x.SearchSorted(ctx, query, limit, x.NewestFirst)
}

// SearchSorted is Search with the sort order given per call (safe for
// concurrent use with different orders).
func (x *Index) SearchSorted(ctx context.Context, query string, limit int, newest bool) ([]Result, error) {
	q, err := x.parse(ctx, query)
	if err != nil {
		return nil, err
	}
	where, args, match := q.sql()
	if where == "" && match == "" {
		return nil, fmt.Errorf("empty query")
	}
	semantic := ""
	if x.Embedder != nil && limit > 0 && q.events == nil {
		semantic = q.semanticText()
	}
	// Phase 1: ranked ids only (cheap even for 40k matches).
	var sqlq string
	if match != "" {
		sqlq = `SELECT d.id, coalesce(d.msgid,'') FROM fts JOIN docs d ON d.id = fts.rowid WHERE fts MATCH ?`
		args = append([]any{match}, args...)
		if where != "" {
			sqlq += " AND " + where
		}
		if newest {
			sqlq += " ORDER BY d.date DESC"
		} else {
			sqlq += " ORDER BY bm25(fts, 5.0, 3.0, 2.0, 1.0)"
		}
	} else {
		sqlq = `SELECT d.id, coalesce(d.msgid,'') FROM docs d WHERE ` + where + ` ORDER BY d.date DESC`
	}
	var about ranking
	var summaries map[int64]string
	if limit > 0 {
		if about, summaries, err = x.contextIDs(ctx, q, max(limit, fuseDepth)); err != nil {
			return nil, fmt.Errorf("context search: %w", err)
		}
	}
	kwLimit := limit
	if semantic != "" || len(about.ids) > 0 {
		kwLimit = max(limit, fuseDepth)
	}
	if q.events != nil {
		kwLimit = 0 // all of them: sorted by event time below
	}
	kw, err := x.rankedIDs(ctx, sqlq, args, kwLimit)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	ids := kw.ids
	if q.events != nil {
		q.byEventTime(ids)
		if limit > 0 && len(ids) > limit {
			ids = ids[:limit]
		}
	}
	exact := map[int64]bool{}
	for _, id := range kw.ids {
		exact[id] = true
	}
	var sem ranking
	if semantic != "" {
		if sem, err = x.semanticIDs(ctx, q, semantic, max(limit, fuseDepth)); err != nil {
			return nil, fmt.Errorf("semantic search: %w", err)
		}
	}
	if semantic != "" || len(about.ids) > 0 {
		ids = fuse(kw, about, sem, limit, newest)
	}
	// Phase 2: details (+ snippets when a limit is set) for those ids only.
	byID := map[int64]Result{}
	if limit > 0 && match != "" {
		if err := x.details(ctx, ids, match, byID); err != nil {
			return nil, err
		}
	}
	var rest []int64
	for _, id := range ids {
		if _, ok := byID[id]; !ok {
			rest = append(rest, id) // no snippet (no keyword hit, or no limit)
		}
	}
	if err := x.details(ctx, rest, "", byID); err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(ids))
	for _, id := range ids { // keep phase-1 order
		if r, ok := byID[id]; ok {
			r.Semantic = !exact[id]
			if s := summaries[id]; s != "" && r.Semantic {
				r.Snippet = s // says why it was found
			}
			r.setEvent(q)
			out = append(out, r)
		}
	}
	if newest && q.events == nil {
		sort.SliceStable(out, func(i, j int) bool { return out[i].Date.After(out[j].Date) })
	}
	return out, nil
}

// Terms returns a query's positive text terms (for highlighting).
func Terms(query string) []string {
	q, err := Parse(query)
	if err != nil {
		return nil
	}
	var out []string
	for _, g := range q.Groups {
		for _, t := range g {
			out = append(out, t.Text)
		}
	}
	return out
}

// fuseDepth is how many hits of each ranking take part in fusion.
const fuseDepth = 200

// Semantic-only matches must reach semanticMin and be within
// semanticSpread of the best one; weaker neighbors are noise (e.g. any
// mail from the same company).
const (
	semanticMin    = 0.45
	semanticSpread = 0.15
)

type ranking struct {
	ids  []int64
	keys []string // dedupe key (Message-ID or "#id") per id
}

func dedupeKey(id int64, msgid string) string {
	if msgid == "" {
		return fmt.Sprint("#", id)
	}
	return msgid
}

// rankedIDs runs a phase-1 query (id, msgid rows), deduplicating.
func (x *Index) rankedIDs(ctx context.Context, sqlq string, args []any, limit int) (ranking, error) {
	var r ranking
	rows, err := x.db.QueryContext(ctx, sqlq, args...)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var id int64
		var mid string
		if err := rows.Scan(&id, &mid); err != nil {
			return r, err
		}
		key := dedupeKey(id, mid)
		if seen[key] {
			continue
		}
		seen[key] = true
		r.ids = append(r.ids, id)
		r.keys = append(r.keys, key)
		if limit > 0 && len(r.ids) >= limit {
			break
		}
	}
	return r, rows.Err()
}

// semanticIDs ranks by vector similarity, keeping only messages that pass
// the query's non-text filters (account, folder, flags, dates, -terms).
func (x *Index) semanticIDs(ctx context.Context, q *Query, text string, k int) (ranking, error) {
	v := x.Embedder.Embed(text)
	hits, err := x.nearest(ctx, v, 4*k, semanticMin)
	if err != nil || len(hits) == 0 {
		return ranking{}, err
	}
	cut := hits[0].score - semanticSpread
	n := sort.Search(len(hits), func(i int) bool { return hits[i].score < cut })
	hits = hits[:n]
	fq := *q
	fq.Groups = nil
	where, args, _ := fq.sql()
	ok := map[int64]string{}
	for start := 0; start < len(hits); start += 500 {
		chunk := hits[start:min(start+500, len(hits))]
		ph := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		qa := make([]any, 0, len(chunk)+len(args))
		for _, h := range chunk {
			qa = append(qa, h.id)
		}
		sqlq := `SELECT d.id, coalesce(d.msgid,'') FROM docs d WHERE d.id IN (` + ph + `)`
		if where != "" {
			sqlq += " AND " + where
			qa = append(qa, args...)
		}
		rows, err := x.db.QueryContext(ctx, sqlq, qa...)
		if err != nil {
			return ranking{}, err
		}
		for rows.Next() {
			var id int64
			var mid string
			if err := rows.Scan(&id, &mid); err != nil {
				rows.Close()
				return ranking{}, err
			}
			ok[id] = mid
		}
		rows.Close()
	}
	var r ranking
	seen := map[string]bool{}
	for _, h := range hits {
		mid, pass := ok[h.id]
		if !pass {
			continue
		}
		key := dedupeKey(h.id, mid)
		if seen[key] {
			continue
		}
		seen[key] = true
		r.ids = append(r.ids, h.id)
		r.keys = append(r.keys, key)
		if len(r.ids) >= k {
			break
		}
	}
	return r, nil
}

// fuse merges the rankings by reciprocal rank fusion (k=60): keyword
// matches, refined by the other rankings, then semantic-only matches.
// Exact matches are never displaced by merely similar mail. Mail found by
// its notes (about) ranks among the keyword matches: those match any
// substring ("car insurance" finds "cardinfo"), so they can fill every
// place with noise. With newest, where the keyword matches are the latest
// ones, it comes after them instead. Keyed by Message-ID; a
// keyword-ranked copy is preferred.
func fuse(kw, about, sem ranking, limit int, newest bool) []int64 {
	const k = 60.0
	score := map[string]float64{}
	rep := map[string]int64{}
	order := slices.Clone(kw.keys)
	for i, key := range kw.keys {
		rep[key] = kw.ids[i]
		score[key] += 1 / (k + float64(i+1))
	}
	var extra []int64
	taken := map[string]bool{}
	for i, key := range about.keys {
		if _, ok := rep[key]; !ok {
			if newest {
				extra, taken[key] = append(extra, about.ids[i]), true
				continue
			}
			rep[key] = about.ids[i]
			order = append(order, key)
		}
		score[key] += 1 / (k + float64(i+1))
	}
	for i, key := range sem.keys {
		if _, ok := rep[key]; ok {
			score[key] += 1 / (k + float64(i+1))
		} else if !taken[key] {
			extra = append(extra, sem.ids[i])
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return score[order[i]] > score[order[j]] })
	out := make([]int64, 0, limit)
	for _, key := range order {
		out = append(out, rep[key])
	}
	out = append(out, extra...)
	return out[:min(limit, len(out))]
}

// details fills byID for ids; with match set, snippets come from FTS (and
// ids that don't match it are left out).
func (x *Index) details(ctx context.Context, ids []int64, match string, byID map[int64]Result) error {
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(start+500, len(ids))]
		ph := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		cargs := make([]any, 0, len(chunk)+1)
		var detail string
		if match != "" {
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
			return fmt.Errorf("search details: %w", err)
		}
		for r2.Next() {
			var r Result
			var id, date int64
			if err := r2.Scan(&id, &r.Path, &r.Account, &r.Folder, &r.MessageID, &r.Flags, &r.Subject, &r.From, &date, &r.Snippet); err != nil {
				r2.Close()
				return err
			}
			r.Date = time.Unix(date, 0)
			r.ID = id
			byID[id] = r
		}
		r2.Close()
		if err := r2.Err(); err != nil {
			return err
		}
	}
	return nil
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

// Copies lists every indexed copy of a message (all accounts and folders)
// by Message-ID, with or without its angle brackets.
func (x *Index) Copies(ctx context.Context, msgid string) ([]Result, error) {
	id := strings.Trim(strings.TrimSpace(msgid), "<>")
	if id == "" {
		return nil, nil
	}
	rows, err := x.db.QueryContext(ctx, `SELECT id, path, account, folder, coalesce(msgid,''), coalesce(flags,'')
		FROM docs WHERE msgid = ? OR msgid = ?`, id, "<"+id+">")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Result
	for rows.Next() {
		var r Result
		if err := rows.Scan(&r.ID, &r.Path, &r.Account, &r.Folder, &r.MessageID, &r.Flags); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
