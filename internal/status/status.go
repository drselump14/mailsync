// Package status reads and writes offlineimap's LocalStatus-sqlite databases
// (db_version 2): status(id=UID, flags=sorted maildir letters, mtime, labels).
package status

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

type DB struct{ db *sql.DB }

func Open(p string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+p+"?_pragma=busy_timeout(10000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS metadata (key VARCHAR(50) PRIMARY KEY, value VARCHAR(128))`,
		`INSERT OR IGNORE INTO metadata VALUES('db_version', '2')`,
		`CREATE TABLE IF NOT EXISTS status (id INTEGER PRIMARY KEY, flags VARCHAR(50), mtime INTEGER, labels VARCHAR(256))`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			db.Close()
			return nil, fmt.Errorf("%s: %w", p, err)
		}
	}
	var v string
	if err := db.QueryRow(`SELECT value FROM metadata WHERE key='db_version'`).Scan(&v); err != nil || v != "2" {
		db.Close()
		return nil, fmt.Errorf("%s: unsupported LocalStatus db_version %q", p, v)
	}
	return &DB{db: db}, nil
}

func (d *DB) Close() error { return d.db.Close() }

// Load returns uid -> flags.
func (d *DB) Load() (map[uint32]string, error) {
	rows, err := d.db.Query(`SELECT id, flags FROM status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uint32]string{}
	for rows.Next() {
		var id int64
		var flags sql.NullString
		if err := rows.Scan(&id, &flags); err != nil {
			return nil, err
		}
		out[uint32(id)] = flags.String
	}
	return out, rows.Err()
}

// Apply writes sets and deletes in one transaction.
func (d *DB) Apply(set map[uint32]string, del []uint32) error {
	if len(set) == 0 && len(del) == 0 {
		return nil
	}
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if len(set) > 0 {
		st, err := tx.Prepare(`INSERT INTO status (id, flags, mtime, labels) VALUES (?, ?, 0, '')
			ON CONFLICT(id) DO UPDATE SET flags=excluded.flags`)
		if err != nil {
			return err
		}
		for uid, f := range set {
			if _, err := st.Exec(int64(uid), f); err != nil {
				return err
			}
		}
		st.Close()
	}
	if len(del) > 0 {
		st, err := tx.Prepare(`DELETE FROM status WHERE id=?`)
		if err != nil {
			return err
		}
		for _, uid := range del {
			if _, err := st.Exec(int64(uid)); err != nil {
				return err
			}
		}
		st.Close()
	}
	return tx.Commit()
}

// Reset deletes all rows (UIDVALIDITY reset).
func (d *DB) Reset() error {
	_, err := d.db.Exec(`DELETE FROM status`)
	return err
}
