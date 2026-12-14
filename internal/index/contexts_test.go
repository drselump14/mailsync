package index

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func TestContextSearch(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	date := "Mon, 02 Nov 2026 10:00:00 +0900"
	put(t, work, "INBOX", "1.a:2,S", mkmail("clinic@x", "EPARK <e@epark.jp>", "me@work.com", "受付完了のお知らせ", date, "たかはしクリニック"))
	put(t, work, "INBOX", "2.a:2,S", mkmail("card@x", "Card <c@card.jp>", "me@work.com", "cardinfo", "Tue, 03 Nov 2026 10:00:00 +0900", "cardinfo appointments hospitality hospital appointment"))
	put(t, work, "INBOX", "3.a:2,S", mkmail("plain@x", "A <a@a.jp>", "me@work.com", "no notes", date, "nothing"))
	path := filepath.Join(dir, "contexts.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE email_ctx (id TEXT PRIMARY KEY, summary TEXT);
		CREATE VIRTUAL TABLE email_ctx_fts USING fts5(subject, sender, summary, key_facts, action_items, people_orgs);
		INSERT INTO email_ctx VALUES ('<clinic@x>', 'Hospital appointment confirmed for a car owner'), ('<gone@x>', 'Hospital appointment of deleted mail');
		INSERT INTO email_ctx_fts(rowid, summary) SELECT rowid, summary FROM email_ctx`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	x, err := Open(filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	ctx := context.Background()
	if _, err := x.Update(ctx, []Source{{"work", work}}, nil); err != nil {
		t.Fatal(err)
	}
	if x.Contexts, err = OpenContexts(path); err != nil || x.Contexts == nil {
		t.Fatal(x.Contexts, err)
	}
	for q, want := range map[string]string{
		"hospital appointment":                  "cardinfo|受付完了のお知らせ", // exact first on a tie
		"hospital confirm":                      "受付完了のお知らせ",          // a longer form of the word
		"car owner":                             "受付完了のお知らせ",
		"hospital appointment account:other":    "",
		"hospital appointment after:2026-11-03": "cardinfo",
		"hospital appointment -cardinfo":        "受付完了のお知らせ",
		"subject:hospital":                      "", // notes aren't the subject
		`"-" account:work nosuch`:               "",
	} {
		rs, err := x.Search(ctx, q, 10)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		var s []string
		for _, r := range rs {
			s = append(s, r.Subject)
			if r.Subject == "受付完了のお知らせ" && (!r.Semantic || !strings.HasPrefix(r.Snippet, "Hospital")) {
				t.Errorf("%q: %+v", q, r)
			}
		}
		if got := strings.Join(s, "|"); got != want {
			t.Errorf("%q: got %q, want %q", q, got, want)
		}
	}
	if c, err := OpenContexts(filepath.Join(dir, "none.db")); c != nil || err != nil {
		t.Errorf("missing file: %v, %v", c, err)
	}
}

func TestFuse(t *testing.T) {
	r := func(ids ...int64) (r ranking) {
		for _, id := range ids {
			r.ids, r.keys = append(r.ids, id), append(r.keys, string(rune('a'+id)))
		}
		return r
	}
	for _, tc := range []struct {
		name           string
		kw, about, sem ranking
		newest         bool
		want           []int64
	}{
		{"notes rank among keywords", r(1, 2, 3), r(8, 3), r(9), false, []int64{3, 1, 8, 2, 9}},
		{"newest: notes after keywords", r(1, 2), r(8), r(8, 9), true, []int64{1, 2, 8, 9}},
		{"similar mail only refines", r(1, 2), ranking{}, r(9, 2), false, []int64{2, 1, 9}},
	} {
		got := fuse(tc.kw, tc.about, tc.sem, 10, tc.newest)
		if len(got) != len(tc.want) {
			t.Fatalf("%s: %v, want %v", tc.name, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
				break
			}
		}
	}
}
