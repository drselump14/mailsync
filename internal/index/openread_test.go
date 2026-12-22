package index

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Queries open and run while another process is in the middle of a write.
func TestOpenWhileWriting(t *testing.T) {
	p := filepath.Join(t.TempDir(), "index.db")
	x, err := OpenRead(p) // not there yet: made
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	tx, err := x.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO events_todo VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	for name, open := range map[string]func(string) (*Index, error){"Open": Open, "OpenRead": OpenRead} {
		start := time.Now()
		r, err := open(p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, _, err := r.CountQuery(context.Background(), ""); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%s waited %s for the writer", name, d)
		}
		r.Close()
	}
}

// Counting by date reads an index only, never the rows with the bodies.
func TestCountCovered(t *testing.T) {
	x, err := Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	var id, parent, unused int
	var plan string
	rows, err := x.db.Query(`EXPLAIN QUERY PLAN SELECT count(DISTINCT coalesce(nullif(d.msgid,''), d.id)) FROM docs d WHERE d.date >= 0`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var all []string
	for rows.Next() {
		if err := rows.Scan(&id, &parent, &unused, &plan); err != nil {
			t.Fatal(err)
		}
		all = append(all, plan)
	}
	if s := strings.Join(all, "\n"); !strings.Contains(s, "COVERING INDEX") {
		t.Errorf("plan:\n%s", s)
	}
}
