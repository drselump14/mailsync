package index

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func invitation(id, subj, method string, lines ...string) string {
	return "Message-ID: <" + id + ">\r\nFrom: Boss <boss@corp.jp>\r\nTo: me@work.com\r\nSubject: " + subj +
		"\r\nDate: Thu, 05 Mar 2026 08:00:00 +0000\r\nContent-Type: multipart/mixed; boundary=B\r\n\r\n" +
		"--B\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nInvitation from Google Calendar\r\n" +
		"--B\r\nContent-Type: text/calendar; charset=utf-8; method=" + method + "\r\n\r\n" +
		"BEGIN:VCALENDAR\r\nMETHOD:" + method + "\r\nBEGIN:VEVENT\r\n" + strings.Join(lines, "\r\n") +
		"\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n--B--\r\n"
}

func TestEventSearch(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	n := 0
	add := func(folder, msg string) {
		n++
		put(t, work, folder, string(rune('a'+n))+".x:2,S", msg)
	}
	const tz = ";TZID=Asia/Tokyo:"
	report := invitation("report@x", "report", "REQUEST", "UID:report", "SEQUENCE:1", "DTSTART"+tz+"20261225T150000", "DTEND"+tz+"20261225T160000")
	add("INBOX", report)
	add("archive", report) // a copy
	add("INBOX", invitation("isms@x", "isms", "REQUEST", "UID:isms", "DTSTART"+tz+"20261222T113000"))
	// Moved out of the week: only the latest version counts.
	add("INBOX", invitation("moved1@x", "moved old", "REQUEST", "UID:moved", "SEQUENCE:0", "DTSTART"+tz+"20261223T100000"))
	add("INBOX", invitation("moved2@x", "moved new", "REQUEST", "UID:moved", "SEQUENCE:1", "DTSTART"+tz+"20270110T100000"))
	// Canceled.
	add("INBOX", invitation("off1@x", "off", "REQUEST", "UID:off", "SEQUENCE:0", "DTSTART"+tz+"20261223T100000"))
	add("INBOX", invitation("off2@x", "off canceled", "CANCEL", "UID:off", "SEQUENCE:1", "DTSTART"+tz+"20261223T100000"))
	// Weekly on Wednesdays, with this week's occurrence moved to Thursday...
	add("INBOX", invitation("weekly1@x", "weekly", "REQUEST", "UID:weekly", "DTSTART"+tz+"20260617T140000", "RRULE:FREQ=WEEKLY;BYDAY=WE"))
	add("INBOX", invitation("weekly2@x", "weekly moved", "REQUEST", "UID:weekly", "RECURRENCE-ID"+tz+"20261223T140000", "DTSTART"+tz+"20261224T090000"))
	// ... and another with it canceled.
	add("INBOX", invitation("daily1@x", "standup", "REQUEST", "UID:daily", "DTSTART"+tz+"20260616T100000", "RRULE:FREQ=WEEKLY;BYDAY=TU"))
	add("INBOX", invitation("daily2@x", "standup canceled", "CANCEL", "UID:daily", "RECURRENCE-ID"+tz+"20261222T100000", "DTSTART"+tz+"20261222T100000"))
	// Split by "this and following events": the old part ends where the
	// new one starts, unless no mail says what the new one is.
	add("INBOX", invitation("split1@x", "split old", "REQUEST", "UID:split@google.com", "DTSTART"+tz+"20260601T180000", "RRULE:FREQ=WEEKLY;BYDAY=MO"))
	add("INBOX", invitation("split2@x", "split new", "REQUEST", "UID:split_R20261001T090000@google.com", "DTSTART"+tz+"20261002T180000", "RRULE:FREQ=WEEKLY;BYDAY=FR"))
	add("INBOX", invitation("kept1@x", "kept", "REQUEST", "UID:kept@google.com", "DTSTART"+tz+"20260601T190000", "RRULE:FREQ=WEEKLY;BYDAY=MO"))
	add("INBOX", invitation("kept2@x", "kept canceled", "CANCEL", "UID:kept_R20261005T100000@google.com", "RECURRENCE-ID"+tz+"20261012T190000", "DTSTART"+tz+"20261012T190000"))
	// The user's own meeting: only replies exist.
	add("INBOX", invitation("own@x", "Accepted: own", "REPLY", "UID:own", "DTSTART"+tz+"20261221T090000"))

	x, err := Open(filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	ctx := context.Background()
	if _, err := x.Update(ctx, []Source{{"work", work}}, nil); err != nil {
		t.Fatal(err)
	}
	list := func(q string, limit int) string {
		t.Helper()
		rs, err := x.Search(ctx, q, limit)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		var s []string
		for _, r := range rs {
			s = append(s, r.When().UTC().Format("02T15:04")+" "+r.Subject)
		}
		return strings.Join(s, "|")
	}
	week := "event:2026-12-21..2026-12-27"
	all := "21T00:00 Accepted: own|21T10:00 kept|22T02:30 isms|24T00:00 weekly moved|25T06:00 report|25T09:00 split new"
	for q, want := range map[string]string{
		week:                              all,
		week + " invitation":              all,
		week + " isms":                    "22T02:30 isms",
		week + " account:other":           "",
		"event:2026-12-25":                "25T06:00 report|25T09:00 split new",
		"event:2026-12-30":                "30T05:00 weekly",
		"event:2027-01-10":                "10T01:00 moved new",
		"event:2025-01-01":                "",
		"event:2026-12-25 folder:archive": "25T06:00 report",
	} {
		if got := list(q, 10); got != want {
			t.Errorf("%s:\n got %s\nwant %s", q, got, want)
		}
	}
	if got := list(week, 2); got != "21T00:00 Accepted: own|21T10:00 kept" {
		t.Errorf("limit: %s", got)
	}
	if p, err := x.Page(ctx, week, 1, 2); err != nil || len(p) != 2 || p[1].Subject != "isms" {
		t.Errorf("page: %+v, %v", p, err)
	}
	for _, q := range []string{"event:soon", "event:2026-12-27..2026-12-21", "-event:2026-12-21"} {
		if _, err := Parse(q); err == nil {
			t.Errorf("%s: no error", q)
		}
	}
}

// An index filled by a version without events gets them on the next update.
func TestEventsAddedToExistingIndex(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "INBOX", "1.a:2,S", invitation("i@x", "isms", "REQUEST", "UID:isms", "DTSTART:20261222T023000Z"))
	x, err := Open(filepath.Join(dir, "db", "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	ctx, srcs := context.Background(), []Source{{"work", filepath.Join(dir)}}
	if _, err := x.Update(ctx, srcs, nil); err != nil {
		t.Fatal(err)
	}
	// As an older version leaves it.
	if _, err := x.db.Exec(`DROP TRIGGER docs_ai_events; DROP TRIGGER docs_ad_events; DROP TABLE events; DROP TABLE events_todo; DELETE FROM meta WHERE k = 'events'`); err != nil {
		t.Fatal(err)
	}
	x.Close()
	if x, err = Open(filepath.Join(dir, "db", "index.db")); err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	if _, err := x.Update(ctx, srcs, nil); err != nil {
		t.Fatal(err)
	}
	if got := subjects(t, x, "event:2026-12-20..2026-12-24"); got != "isms" {
		t.Errorf("got %q", got)
	}
}
