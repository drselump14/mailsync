package qkal

import (
	"strings"
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

func TestLine(t *testing.T) {
	for _, c := range []struct {
		e    Event
		cal  string
		want string
	}{
		{Event{Title: "Dentist", Start: at("2026-12-21 14:00")}, "", `"Dentist" 2026-12-21 14:00`},
		{Event{Title: `Friday "fun" :: at 5`, Start: at("2026-12-21 14:00"), End: at("2026-12-21 15:30"), Place: "Bar\n 3F", Notes: "a\n\nb"}, "caps",
			`"Friday 'fun' :: at 5" 2026-12-21 14:00-15:30 /caps @ "Bar 3F" :: a ⏎ b`},
		{Event{Title: "Night bus", Start: at("2026-12-21 22:00"), End: at("2026-12-22 06:00")}, "", `"Night bus" 2026-12-21 22:00-06:00 2026-12-22`},
		{Event{Title: "Trip", Start: at("2026-12-24 00:00"), End: at("2026-12-28 00:00"), AllDay: true}, "", `"Trip" 2026-12-24 to 2026-12-28`},
		{Event{Title: "", Start: at("2026-12-24 00:00"), End: at("2026-12-24 00:00"), AllDay: true}, "", `"Untitled" 2026-12-24`},
		{Event{Title: "1:1", Start: at("2026-12-21 10:00"), Every: "week", Until: at("2027-03-01 00:00")}, "", `"1:1" 2026-12-21 10:00 every week until 2027-03-01`},
	} {
		if got := c.e.Line(c.cal); got != c.want {
			t.Errorf("got  %s\nwant %s", got, c.want)
		}
	}
}

func invite(method, body string) string {
	return "BEGIN:VCALENDAR\r\nMETHOD:" + method + "\r\nBEGIN:VEVENT\r\nUID:1\r\n" + body + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
}

func TestFromInvite(t *testing.T) {
	e, ok, err := FromInvite([]string{invite("REQUEST", "SUMMARY:Plan\\, Q1\r\nLOCATION:Room 3\r\n"+
		"DESCRIPTION:Join:\\nhttps://us02web.zoom.us/j/123?pwd=x\\nbye\r\nDTSTART:20261221T050000Z\r\nDTEND:20261221T060000Z\r\nRRULE:FREQ=WEEKLY;UNTIL=20270301")})
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if e.Title != "Plan, Q1" || e.Place != "Room 3" || e.Notes != "https://us02web.zoom.us/j/123?pwd=x" || e.Every != "week" ||
		e.Until.Format("2006-01-02") != "2027-03-01" || len(e.Warn) != 0 || !e.Start.Equal(time.Date(2026, 12, 21, 5, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v", e)
	}
	e, _, _ = FromInvite([]string{invite("PUBLISH", "SUMMARY:Trip\r\nDTSTART;VALUE=DATE:20261224\r\nDTEND;VALUE=DATE:20261226\r\nRRULE:FREQ=MONTHLY;BYDAY=2TU")})
	if !e.AllDay || e.End.Format("2006-01-02") != "2026-12-25" || e.Every != "" || len(e.Warn) != 1 {
		t.Fatalf("all day: %+v", e)
	}
	if _, ok, err := FromInvite([]string{invite("CANCEL", "DTSTART:20261221T050000Z")}); ok || err == nil || !strings.Contains(err.Error(), "cancels") {
		t.Fatal("canceled:", ok, err)
	}
	if _, ok, err := FromInvite([]string{invite("REPLY", "DTSTART:20261221T050000Z")}); ok || err != nil {
		t.Fatal("reply:", ok, err)
	}
}
