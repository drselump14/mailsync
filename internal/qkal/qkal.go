// Package qkal adds events to the calendar with qkal (`qkal add`), which
// writes the event and syncs it.
package qkal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/ics"
)

// Event is an event to add. Times are in the zone they were given in.
type Event struct {
	Title  string
	Start  time.Time
	End    time.Time // zero: not known; of an all-day event, its last day
	AllDay bool
	Place  string
	Notes  string
	Every  string    // day, week, month, year ("" = once)
	Until  time.Time // the last day it repeats (zero: no end)

	Warn []string // what the reader should check before adding it
}

// NoteBreak is a line break in the notes of a quick-add line.
const NoteBreak = " ⏎ "

// Line is e in qkal's quick-add syntax. The title and place are quoted, so
// dates and times in them are not read as the event's.
func (e Event) Line(calendar string) string {
	start, end := e.Start, e.End
	if !e.AllDay { // qkal reads local times
		start = start.Local()
		if !end.IsZero() {
			end = end.Local()
		}
	}
	day := func(t time.Time) string { return t.Format("2006-01-02") }
	s := quote(e.Title) + " " + day(start)
	later := !end.IsZero() && day(end) > day(start)
	switch {
	case e.AllDay && later:
		s += " to " + day(end)
	case e.AllDay:
	case end.After(start):
		s += " " + start.Format("15:04") + "-" + end.Format("15:04")
		if later {
			s += " " + day(end)
		}
	default:
		s += " " + start.Format("15:04")
	}
	if e.Every != "" {
		s += " every " + e.Every
		if !e.Until.IsZero() {
			s += " until " + day(e.Until)
		}
	}
	if calendar != "" {
		s += " /" + calendar
	}
	if p := oneLine(e.Place); p != "" {
		s += " @ " + quote(p)
	}
	var notes []string
	for _, l := range strings.Split(e.Notes, "\n") {
		if l = oneLine(l); l != "" {
			notes = append(notes, l)
		}
	}
	if len(notes) > 0 {
		s += " :: " + strings.Join(notes, NoteBreak)
	}
	return s
}

func quote(s string) string {
	s = strings.NewReplacer(`"`, "'", "“", "'", "”", "'").Replace(oneLine(s))
	if s == "" {
		s = "Untitled"
	}
	return `"` + s + `"`
}

// oneLine drops control characters and runs of spaces.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// FromInvite is the event of a mail's calendar parts (msginfo.Calendars);
// ok is false when they hold none. A canceled event is an error.
func FromInvite(parts []string) (e Event, ok bool, err error) {
	var all []ics.Event
	canceled := false
	for _, p := range parts {
		for _, v := range ics.Parse(p) {
			switch {
			case v.Method == "REPLY" || v.Method == "COUNTER": // somebody's answer
			case v.Canceled:
				canceled = true
			default:
				all = append(all, v)
			}
		}
	}
	if len(all) == 0 {
		if canceled {
			return e, false, errors.New("this mail cancels the event")
		}
		return e, false, nil
	}
	v := all[0]
	uids := map[string]bool{}
	for _, x := range all {
		uids[x.UID] = true
		if x.UID == v.UID && x.RecurID.IsZero() && !v.RecurID.IsZero() {
			v = x // the series rather than a moved occurrence of it
		}
	}
	e = Event{Title: v.Summary, Start: v.Start, End: v.End, AllDay: v.AllDay, Place: v.Location}
	if v.AllDay {
		e.End = v.End.AddDate(0, 0, -1) // DTEND is the day after
	}
	if l := MeetingLink(v.Location + "\n" + v.Description); l != "" && !strings.Contains(v.Location, l) {
		e.Notes = l
	}
	if v.RRule != "" {
		if e.Every, e.Until, ok = repeat(v); !ok {
			e.Warn = append(e.Warn, "repeats in a way qkal add can't write: only this date is added")
		}
	}
	if len(v.RDates)+len(v.ExDates) > 0 {
		e.Warn = append(e.Warn, "the series has extra or skipped dates, not carried over")
	}
	if n := len(uids); n > 1 {
		e.Warn = append(e.Warn, fmt.Sprintf("the mail has %d events: this is the first", n))
	}
	return e, true, nil
}

// repeat is the rule of v as "every UNIT until DATE", when it is that plain.
func repeat(v ics.Event) (unit string, until time.Time, ok bool) {
	start := v.Start.In(ics.LoadZone(v.TZ))
	for _, kv := range strings.Split(strings.ToUpper(v.RRule), ";") {
		k, val, _ := strings.Cut(kv, "=")
		switch k {
		case "FREQ":
			unit = map[string]string{"DAILY": "day", "WEEKLY": "week", "MONTHLY": "month", "YEARLY": "year"}[val]
		case "UNTIL":
			if len(val) < 8 {
				return "", time.Time{}, false
			}
			t, err := time.ParseInLocation("20060102", val[:8], time.Local)
			if len(val) == 16 { // a UTC time: its day here
				if t, err = time.Parse("20060102T150405Z", val); err == nil {
					t = t.Local()
				}
			}
			if err != nil {
				return "", time.Time{}, false
			}
			until = t
		case "INTERVAL":
			if val != "1" {
				return "", time.Time{}, false
			}
		case "BYDAY":
			if !strings.Contains(v.RRule, "WEEKLY") || val != strings.ToUpper(start.Weekday().String()[:2]) {
				return "", time.Time{}, false
			}
		case "WKST", "":
		default:
			return "", time.Time{}, false
		}
	}
	return unit, until, unit != ""
}

var meeting = regexp.MustCompile(`https://(?:[\w-]+\.)*(?:zoom\.us|meet\.google\.com|teams\.microsoft\.com|teams\.live\.com|webex\.com|whereby\.com)/[^\s<>"'\\)\]]+`)

// MeetingLink is the first link to an online meeting in s.
func MeetingLink(s string) string { return strings.TrimRight(meeting.FindString(s), ".,;") }

// Cancelled is the exit status of `qkal add --text` closed without adding.
const Cancelled = 3

// Bin is qkal: on the PATH, or where it is installed (a LaunchAgent's PATH
// has neither).
func Bin() (string, error) {
	if p, err := exec.LookPath("qkal"); err == nil {
		return p, nil
	}
	for _, p := range []string{"/usr/local/bin/qkal", "/opt/homebrew/bin/qkal", os.ExpandEnv("$HOME/go/bin/qkal")} {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", errors.New("qkal is not installed")
}

// Add runs qkal on a quick-add line: with dry it only says how the line
// reads. out is the event as qkal read it, warn what it was unsure of.
func Add(ctx context.Context, line string, dry bool) (out, warn string, err error) {
	p, err := Bin()
	if err != nil {
		return "", "", err
	}
	flag := "-x"
	if dry {
		flag = "-n"
	}
	var so, se bytes.Buffer
	cmd := exec.CommandContext(ctx, p, "add", flag, line)
	cmd.Stdout, cmd.Stderr = &so, &se
	err = cmd.Run()
	out, warn = strings.TrimSpace(so.String()), strings.TrimSpace(se.String())
	if err != nil {
		if warn != "" {
			err = errors.New(warn)
		}
		return out, "", fmt.Errorf("qkal add: %w", err)
	}
	return out, warn, nil
}
