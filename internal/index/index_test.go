package index

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func put(t *testing.T, root, folder, name, msg string) string {
	t.Helper()
	sub := "cur"
	if !strings.Contains(name, ":2,") {
		sub = "new"
	}
	for _, s := range []string{"cur", "new", "tmp"} {
		os.MkdirAll(filepath.Join(root, folder, s), 0o700)
	}
	p := filepath.Join(root, folder, sub, name)
	if err := os.WriteFile(p, []byte(msg), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func mkmail(id, from, to, subj, date, body string) string {
	return "Message-ID: <" + id + ">\r\nFrom: " + from + "\r\nTo: " + to + "\r\nSubject: " + subj +
		"\r\nDate: " + date + "\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + body + "\r\n"
}

func subjects(t *testing.T, x *Index, q string) string {
	t.Helper()
	rs, err := x.Search(context.Background(), q, 0)
	if err != nil {
		t.Fatalf("%q: %v", q, err)
	}
	var s []string
	for _, r := range rs {
		s = append(s, r.Subject)
	}
	sort.Strings(s)
	return strings.Join(s, "|")
}

func TestIndexAndSearch(t *testing.T) {
	dir := t.TempDir()
	work, home := filepath.Join(dir, "work"), filepath.Join(dir, "home")
	put(t, work, "INBOX", "1.a,U=1:2,", mkmail("inv@x", "Billing <billing@acme.com>", "me@work.com", "Invoice INV-2026-0042",
		"Mon, 02 Nov 2026 10:00:00 +0900", "Please find attached the invoice for October. 請求書をお送りします。"))
	put(t, work, "archive", "2.a,U=2:2,S", mkmail("inv@x", "Billing <billing@acme.com>", "me@work.com", "Invoice INV-2026-0042",
		"Mon, 02 Nov 2026 10:00:00 +0900", "Please find attached the invoice for October. 請求書をお送りします。")) // same message in All Mail
	put(t, work, "archive", "3.a,U=3:2,FS", mkmail("mtg@x", "Tanaka <tanaka@corp.jp>", "me@work.com", "来週の会議について",
		"Tue, 10 Nov 2026 09:00:00 +0900", "会議の資料を共有します。agenda attached"))
	put(t, home, "INBOX", "4.a,U=4:2,S", mkmail("trip@x", "Mom <mom@home.org>", "me@home.org", "Trip photos",
		"Sun, 01 Feb 2026 12:00:00 +0900", "Photos from the beach trip. invoice not included"))
	x, err := Open(filepath.Join(dir, "idx", "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	srcs := []Source{{"work", work}, {"home", home}}
	st, err := x.Update(context.Background(), srcs, nil)
	if err != nil || st.Added != 4 {
		t.Fatalf("update: %v %+v", err, st)
	}

	for q, want := range map[string]string{
		"invoice":                   "Invoice INV-2026-0042|Trip photos", // dedup: INBOX+archive copy count once
		"voic":                      "Invoice INV-2026-0042|Trip photos", // mid-word substring
		"0042":                      "Invoice INV-2026-0042",
		"請求書":                       "Invoice INV-2026-0042", // Japanese, 3 chars (trigram)
		"会議":                        "来週の会議について",             // Japanese, 2 chars (LIKE fallback)
		`"the invoice for"`:         "Invoice INV-2026-0042",
		"invoice -beach":            "Invoice INV-2026-0042",
		"beach OR 会議":               "Trip photos|来週の会議について",
		"from:tanaka":               "来週の会議について",
		"subject:invoice":           "Invoice INV-2026-0042",
		"to:home.org":               "Trip photos",
		"invoice account:home":      "Trip photos",
		"folder:archive is:flagged": "来週の会議について",
		"is:unread":                 "Invoice INV-2026-0042", // INBOX copy has no S (dedup keeps first)
		"after:2026-11-05":          "来週の会議について",
		"before:2026-03-01":         "Trip photos",
		"agenda after:2026-01-01 before:2026-12-31": "来週の会議について",
	} {
		if got := subjects(t, x, q); got != want {
			t.Errorf("%-30q got %q want %q", q, got, want)
		}
	}
	fs, err := x.Folders(context.Background())
	if err != nil || len(fs) != 3 || fs[1] != (FolderStat{"work", "INBOX", 1, 1, 0}) || fs[0] != (FolderStat{"home", "INBOX", 1, 0, 0}) || fs[2].Starred != 1 {
		t.Errorf("folders %v %+v", err, fs)
	}
	if n, u, err := x.CountQuery(context.Background(), "account:work"); err != nil || n != 2 || u != 1 {
		t.Errorf("count account:work = %d, %d, %v (want 2 distinct, 1 unread)", n, u, err)
	}
	if p1, err := x.Page(context.Background(), "after:2000-01-01", 0, 2); err != nil || len(p1) != 2 || p1[0].Subject != "来週の会議について" {
		t.Errorf("page 1: %v %+v", err, p1)
	}
	if p2, _ := x.Page(context.Background(), "after:2000-01-01", 2, 2); len(p2) != 1 || p2[0].Subject != "Trip photos" {
		t.Errorf("page 2: %+v", p2) // 3 distinct messages (the invoice is in two folders)
	}
	if _, _, err := x.CountQuery(context.Background(), "invoice"); err == nil {
		t.Error("count with text terms should fail")
	}
	if rs, _ := x.Search(context.Background(), "請求書", 10); !strings.Contains(rs[0].Snippet, "[請求書]") {
		t.Errorf("snippet: %q", rs[0].Snippet)
	}

	// Flag change (rename) + deletion + new file: incremental update.
	os.Rename(filepath.Join(home, "INBOX", "cur", "4.a,U=4:2,S"), filepath.Join(home, "INBOX", "cur", "4.a,U=4:2,FS"))
	os.Remove(filepath.Join(work, "INBOX", "cur", "1.a,U=1:2,"))
	put(t, home, "INBOX", "5.a,U=5", mkmail("new@x", "Bob <bob@x.org>", "me@home.org", "Dinner tonight",
		"Wed, 02 Dec 2026 18:00:00 +0900", "ramen?"))
	st, err = x.Update(context.Background(), srcs, nil)
	if err != nil || st.Added != 1 || st.Renamed != 1 || st.Removed != 1 || st.Unchanged != 2 {
		t.Fatalf("incremental: %v %+v", err, st)
	}
	if got := subjects(t, x, "is:flagged account:home"); got != "Trip photos" {
		t.Errorf("flag via rename: %q", got)
	}
	if got := subjects(t, x, "ramen"); got != "Dinner tonight" {
		t.Errorf("new file: %q", got)
	}
	if n, _ := x.Count(); n != 4 {
		t.Errorf("count = %d", n)
	}
	// Updating only one account must not drop the other's rows.
	if st, _ := x.Update(context.Background(), srcs[:1], nil); st.Removed != 0 {
		t.Fatalf("partial update removed %d", st.Removed)
	}
}

func TestParseErrors(t *testing.T) {
	for _, q := range []string{"is:bogus", "after:yesterday"} {
		if _, err := Parse(q); err == nil {
			t.Errorf("%q accepted", q)
		}
	}
	q, _ := Parse(`from:"Bob Smith" -spam a OR b`)
	if len(q.Groups) != 2 || q.Groups[0][0] != (Term{"sender", "Bob Smith"}) || len(q.Groups[1]) != 2 || q.Not[0].Text != "spam" {
		t.Fatalf("%+v", q)
	}
	_ = time.Now
}

func TestGrams(t *testing.T) {
	if g := grams("会議の資料 PR go-live v2"); g != "会議 議の の資 資料 pr go v2" {
		t.Fatalf("grams = %q", g)
	}
	for in, want := range map[string]string{"会議": "会議", "PR": "pr", "株": "", "a会": ""} {
		if got := gramTerm(in); got != want {
			t.Errorf("gramTerm(%q) = %q want %q", in, got, want)
		}
	}
}

func TestAddresses(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "a")
	put(t, root, "INBOX", "1:2,S", mkmail("1@x", "Tanaka Taro <tanaka@corp.jp>", "me@x.com, Bob <bob@x.org>", "s1", "Mon, 02 Nov 2026 10:00:00 +0900", "b"))
	put(t, root, "INBOX", "2:2,S", mkmail("2@x", "Tanaka Taro <tanaka@corp.jp>", "me@x.com", "s2", "Mon, 02 Nov 2026 11:00:00 +0900", "b"))
	put(t, root, "sent", "3:2,S", mkmail("3@x", "Me <me@x.com>", "Tanaka-san <TANAKA@corp.jp>, Tanabe <tanabe@corp.jp>", "s3", "Mon, 02 Nov 2026 12:00:00 +0900", "b"))
	x, _ := Open(filepath.Join(dir, "i.db"))
	defer x.Close()
	x.Update(context.Background(), []Source{{"a", root}}, nil)
	got, err := x.Addresses(context.Background(), "tana", 10)
	if err != nil || len(got) != 2 || got[0].Email != "tanaka@corp.jp" || got[0].Count != 3 || got[0].Name != "Tanaka Taro" || got[1].Email != "tanabe@corp.jp" {
		t.Fatalf("%v %+v", err, got)
	}
	if got, _ := x.Addresses(context.Background(), "bo", 10); len(got) != 1 || got[0].Name != "Bob" {
		t.Fatalf("short query: %+v", got)
	}
}
