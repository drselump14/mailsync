package index

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// Semantic search: one embedding per message (subject + start of body),
// stored int8-quantized (4-byte float32 scale + dim bytes) in vecs.
const vecSchema = `
CREATE TABLE IF NOT EXISTS vecs (id INTEGER PRIMARY KEY, v BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS meta (k TEXT PRIMARY KEY, v TEXT NOT NULL);
CREATE TRIGGER IF NOT EXISTS docs_ad_vec AFTER DELETE ON docs BEGIN
  DELETE FROM vecs WHERE id = old.id;
END;
`

// Embedder turns text into a unit-length vector.
type Embedder interface {
	Embed(text string) []float32
}

// Versioned embedders name their vector space (model, vocab). Vectors from
// different versions don't compare, so EmbedPending starts over on a change.
type Versioned interface {
	Version() string
}

// BatchEmbedder embeds many texts per call (the embedd service).
type BatchEmbedder interface {
	EmbedBatch(texts []string) ([][]float32, error)
}

const metaVecVersion = "vec_version"

// VecVersion is the embedder version the stored vectors came from ("" =
// unknown: made before versions were recorded, by the local model).
func (x *Index) VecVersion() string {
	var v string
	x.db.QueryRow(`SELECT v FROM meta WHERE k = ?`, metaVecVersion).Scan(&v)
	return v
}

// syncVecVersion drops all vectors when e's version differs from theirs.
// Unversioned vectors were made by the local model, so a local embedder just
// claims them. It returns how many vectors were dropped.
func (x *Index) syncVecVersion(ctx context.Context, e Embedder) (int64, error) {
	ve, ok := e.(Versioned)
	if !ok {
		return 0, nil
	}
	cur := ve.Version()
	if cur == "" {
		return 0, fmt.Errorf("embedder has no version")
	}
	old := x.VecVersion()
	if old == cur {
		return 0, nil
	}
	// make sure the new embedder works before dropping the old vectors
	if be, ok := e.(BatchEmbedder); ok {
		if _, err := be.EmbedBatch([]string{"probe"}); err != nil {
			return 0, err
		}
	}
	var dropped int64
	if old != "" || !strings.HasPrefix(cur, "local:") {
		res, err := x.db.ExecContext(ctx, `DELETE FROM vecs`)
		if err != nil {
			return 0, err
		}
		dropped, _ = res.RowsAffected()
	}
	_, err := x.db.ExecContext(ctx, `INSERT OR REPLACE INTO meta(k, v) VALUES (?, ?)`, metaVecVersion, cur)
	return dropped, err
}

// embedText is what a message's vector is computed from.
func embedText(subject, body string) string {
	return subject + "\n" + body
}

const embedBodyChars = 2000

const embedBatch = 250 // texts per BatchEmbedder call

func quantize(v []float32) []byte {
	var m float32
	for _, x := range v {
		m = max(m, float32(math.Abs(float64(x))))
	}
	b := make([]byte, 4+len(v))
	if m == 0 {
		return b
	}
	s := m / 127
	binary.LittleEndian.PutUint32(b, math.Float32bits(s))
	for i, x := range v {
		b[4+i] = byte(int8(math.Round(float64(x / s))))
	}
	return b
}

// dot of a float query with a quantized vector.
func dot(q []float32, b []byte) float32 {
	if len(b) != 4+len(q) {
		return 0
	}
	s := math.Float32frombits(binary.LittleEndian.Uint32(b))
	var acc float32
	v := b[4:]
	for i, x := range q {
		acc += x * float32(int8(v[i]))
	}
	return acc * s
}

// EmbedPending computes vectors for messages that have none yet. If the
// embedder's version changed, every message is re-embedded.
func (x *Index) EmbedPending(ctx context.Context, e Embedder, progress func(done, total int)) (int, error) {
	if _, err := x.syncVecVersion(ctx, e); err != nil {
		return 0, err
	}
	var total int
	if err := x.db.QueryRowContext(ctx, `SELECT count(*) FROM docs d LEFT JOIN vecs v ON v.id = d.id WHERE v.id IS NULL`).Scan(&total); err != nil {
		return 0, err
	}
	done := 0
	workers := max(1, min(4, runtime.NumCPU()/2))
	for ctx.Err() == nil {
		rows, err := x.db.QueryContext(ctx, `SELECT d.id, coalesce(d.subject,''), substr(coalesce(d.body,''), 1, ?)
			FROM docs d LEFT JOIN vecs v ON v.id = d.id WHERE v.id IS NULL LIMIT 2000`, embedBodyChars)
		if err != nil {
			return done, err
		}
		type job struct {
			id   int64
			text string
			v    []byte
		}
		var jobs []job
		for rows.Next() {
			var j job
			var subj, body string
			if err := rows.Scan(&j.id, &subj, &body); err != nil {
				rows.Close()
				return done, err
			}
			j.text = embedText(subj, body)
			jobs = append(jobs, j)
		}
		rows.Close()
		if len(jobs) == 0 {
			break
		}
		var wg sync.WaitGroup
		errs := make([]error, workers)
		be, batch := e.(BatchEmbedder)
		for w := range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if !batch {
					for i := w; i < len(jobs); i += workers {
						jobs[i].v = quantize(e.Embed(jobs[i].text))
					}
					return
				}
				// contiguous share of jobs, sent in batches
				lo, hi := w*len(jobs)/workers, (w+1)*len(jobs)/workers
				for s := lo; s < hi; s += embedBatch {
					end := min(s+embedBatch, hi)
					texts := make([]string, 0, end-s)
					for _, j := range jobs[s:end] {
						texts = append(texts, j.text)
					}
					vs, err := be.EmbedBatch(texts)
					if err != nil {
						errs[w] = err
						return
					}
					for k, v := range vs {
						jobs[s+k].v = quantize(v)
					}
				}
			}()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return done, fmt.Errorf("embed: %w", err)
		}
		tx, err := x.db.BeginTx(ctx, nil)
		if err != nil {
			return done, err
		}
		ins, err := tx.Prepare(`INSERT OR REPLACE INTO vecs(id, v) VALUES (?, ?)`)
		if err != nil {
			tx.Rollback()
			return done, err
		}
		for _, j := range jobs {
			if _, err := ins.Exec(j.id, j.v); err != nil {
				tx.Rollback()
				return done, fmt.Errorf("store vector: %w", err)
			}
		}
		if err := tx.Commit(); err != nil {
			return done, err
		}
		done += len(jobs)
		if progress != nil {
			progress(done, total)
		}
	}
	return done, ctx.Err()
}

// VecCount returns how many messages have vectors.
func (x *Index) VecCount() (int, error) {
	var n int
	err := x.db.QueryRow(`SELECT count(*) FROM vecs`).Scan(&n)
	return n, err
}

type hit struct {
	id    int64
	score float32
}

// nearest returns up to k message ids whose vectors are closest to q
// (cosine >= minScore), best first.
func (x *Index) nearest(ctx context.Context, q []float32, k int, minScore float32) ([]hit, error) {
	rows, err := x.db.QueryContext(ctx, `SELECT id, v FROM vecs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []hit
	var raw sql.RawBytes
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if s := dot(q, raw); s >= minScore {
			hits = append(hits, hit{id, s})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	return hits[:min(k, len(hits))], nil
}

// semanticText: the free-text part of a query (field filters, negations
// and address fields carry no meaning to embed).
func (q *Query) semanticText() string {
	var parts []string
	for _, g := range q.Groups {
		for _, t := range g {
			if t.Field == "" || t.Field == "subject" || t.Field == "body" {
				parts = append(parts, t.Text)
			}
		}
	}
	return strings.Join(parts, " ")
}
