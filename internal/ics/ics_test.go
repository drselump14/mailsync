package ics

import (
	"strings"
	"testing"
	"time"
)

func cal(method string, events ...string) string {
	return "BEGIN:VCALENDAR\r\nMETHOD:" + method + "\r\nBEGIN:VTIMEZONE\r\nTZID:Tokyo Standard Time\r\nBEGIN:STANDARD\r\n" +
		"DTSTART:16010101T000000\r\nTZOFFSETFROM:+0900\r\nTZOFFSETTO:+0900\r\nEND:STANDARD\r\nEND:VTIMEZONE\r\n" +
		strings.Join(events, "") + "END:VCALENDAR\r\n"
}

func ev(lines ...string) string {
	return "BEGIN:VEVENT\r\nUID:u1\r\n" + strings.Join(lines, "\r\n") + "\r\nEND:VEVENT\r\n"
}

func day(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02", s, LoadZone("Asia/Tokyo"))
	if err != nil {
		panic(err)
	}
	return t
}

func TestParse(t *testing.T) {
	es := Parse(cal("REQUEST", ev("DTSTART;TZID=Asia/Tokyo:20261222T113000", "DTEND;TZID=Asia/Tokyo:20261222T120000",
		"SEQUENCE:2", "SUMMARY:a long", "  folded title", "BEGIN:VALARM", "UID:alarm", "DURATION:PT5M", "END:VALARM")))
	if len(es) != 1 {
		t.Fatalf("%d events", len(es))
	}
	e := es[0]
	if e.UID != "u1" || e.Seq != 2 || e.Method != "REQUEST" || e.Canceled ||
		!e.Start.Equal(time.Date(2026, 12, 22, 2, 30, 0, 0, time.UTC)) || e.End.Sub(e.Start) != 30*time.Minute {
		t.Errorf("%+v", e)
	}
	// Outlook's zone names use the offset the file defines.
	e = Parse(cal("REQUEST", ev(`DTSTART;TZID="Tokyo Standard Time":20261222T113000`, "DURATION:PT1H30M")))[0]
	if !e.Start.Equal(time.Date(2026, 12, 22, 2, 30, 0, 0, time.UTC)) || e.End.Sub(e.Start) != 90*time.Minute {
		t.Errorf("outlook zone: %+v", e)
	}
	if e = Parse(cal("REQUEST", ev("DTSTART;VALUE=DATE:20261222")))[0]; !e.AllDay || e.End.Sub(e.Start) != 24*time.Hour {
		t.Errorf("all day: %+v", e)
	}
	if e = Parse(cal("CANCEL", ev("DTSTART:20261222T023000Z")))[0]; !e.Canceled {
		t.Errorf("cancel: %+v", e)
	}
	if es = Parse(cal("REQUEST", ev("SUMMARY:no start"))); len(es) != 0 {
		t.Errorf("no start: %+v", es)
	}
}

func TestOccurrences(t *testing.T) {
	for name, tc := range map[string]struct {
		lines []string
		want  string
	}{
		"once in range":     {[]string{"DTSTART;TZID=Asia/Tokyo:20261222T113000"}, "12-22 11:30"},
		"once before":       {[]string{"DTSTART;TZID=Asia/Tokyo:20261220T113000"}, ""},
		"first day counts":  {[]string{"DTSTART;TZID=Asia/Tokyo:20261221T000000"}, "12-21 00:00"},
		"end is exclusive":  {[]string{"DTSTART;TZID=Asia/Tokyo:20261228T000000"}, ""},
		"running at start":  {[]string{"DTSTART;TZID=Asia/Tokyo:20261220T230000", "DURATION:PT2H"}, "12-20 23:00"},
		"weekly":            {[]string{"DTSTART;TZID=Asia/Tokyo:20260617T100000", "RRULE:FREQ=WEEKLY;BYDAY=MO,WE"}, "12-21 10:00,12-23 10:00"},
		"weekly until date": {[]string{"DTSTART;TZID=Asia/Tokyo:20260617T100000", "RRULE:FREQ=WEEKLY;UNTIL=20261223;BYDAY=WE,FR"}, "12-23 10:00"},
		"ended":             {[]string{"DTSTART;TZID=Asia/Tokyo:20260617T100000", "RRULE:FREQ=WEEKLY;UNTIL=20261001T000000Z"}, ""},
		"excluded day":      {[]string{"DTSTART;TZID=Asia/Tokyo:20260617T100000", "RRULE:FREQ=WEEKLY;BYDAY=MO,WE", "EXDATE;TZID=Asia/Tokyo:20261221T100000"}, "12-23 10:00"},
		"every other week":  {[]string{"DTSTART;TZID=Asia/Tokyo:20261111T153000", "RRULE:FREQ=WEEKLY;WKST=MO;INTERVAL=2;BYDAY=WE"}, "12-23 15:30"},
		"last friday":       {[]string{"DTSTART;TZID=Asia/Tokyo:20260130T150000", "RRULE:FREQ=MONTHLY;BYDAY=-1FR"}, "12-25 15:00"},
	} {
		t.Run(name, func(t *testing.T) {
			e := Parse(cal("REQUEST", ev(tc.lines...)))[0]
			ts, err := e.Occurrences(day("2026-12-21"), day("2026-12-28"))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, o := range ts {
				got = append(got, o.In(LoadZone("Asia/Tokyo")).Format("01-02 15:04"))
			}
			if s := strings.Join(got, ","); s != tc.want {
				t.Errorf("got %q, want %q", s, tc.want)
			}
		})
	}
}
