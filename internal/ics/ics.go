// Package ics reads the events of calendar invitations (iCalendar, RFC
// 5545) and works out when they take place.
package ics

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/teambition/rrule-go"
)

// Event is one VEVENT of an invitation.
type Event struct {
	UID      string
	Method   string // REQUEST, CANCEL, REPLY, PUBLISH... ("" when not given)
	Seq      int
	Stamp    time.Time // DTSTAMP: when this version was written
	Start    time.Time
	End      time.Time
	AllDay   bool
	TZ       string // zone of Start, for LoadZone
	RRule    string
	RDates   []time.Time
	ExDates  []time.Time
	RecurID  time.Time // the occurrence this replaces (zero: the whole series)
	Future   bool      // RecurID and everything after it
	Canceled bool

	Summary, Location, Description string
}

type line struct {
	name   string
	params map[string]string
	value  string
}

// unfold splits calendar text into content lines.
func unfold(s string) []line {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	s = strings.NewReplacer("\n ", "", "\n\t", "").Replace(s)
	var out []line
	for _, l := range strings.Split(s, "\n") {
		// The value starts at the first colon outside quotes.
		inQ, cut := false, -1
		for i, r := range l {
			if r == '"' {
				inQ = !inQ
			} else if r == ':' && !inQ {
				cut = i
				break
			}
		}
		if cut < 0 {
			continue
		}
		f := strings.Split(l[:cut], ";")
		p := map[string]string{}
		for _, kv := range f[1:] {
			k, v, _ := strings.Cut(kv, "=")
			p[strings.ToUpper(k)] = strings.Trim(v, `"`)
		}
		out = append(out, line{strings.ToUpper(strings.TrimSpace(f[0])), p, strings.TrimSpace(l[cut+1:])})
	}
	return out
}

// unescape reads a TEXT value.
func unescape(s string) string {
	return strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\N`, "\n", `\,`, ",", `\;`, ";").Replace(s)
}

// LoadZone returns the zone for an IANA name or a "+09:00" offset; ""
// is local time.
func LoadZone(name string) *time.Location {
	if name == "" {
		return time.Local
	}
	if t, err := time.Parse("-07:00", name); err == nil {
		_, off := t.Zone()
		return time.FixedZone(name, off)
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.Local
}

// zoneName maps a TZID to a name LoadZone knows. Names that aren't IANA
// ones (Outlook's "Tokyo Standard Time") use the offset the file defines.
func zoneName(tzid string, offsets map[string]string) string {
	tzid = strings.TrimPrefix(tzid, "/")
	if tzid == "" {
		return ""
	}
	if _, err := time.LoadLocation(tzid); err == nil {
		return tzid
	}
	return offsets[tzid]
}

func parseTime(l line, offsets map[string]string) (t time.Time, zone string, allDay bool, err error) {
	v := l.value
	if l.params["VALUE"] == "DATE" || len(v) == 8 {
		t, err = time.ParseInLocation("20060102", v, time.Local)
		return t, "", true, err
	}
	if strings.HasSuffix(v, "Z") {
		t, err = time.Parse("20060102T150405Z", v)
		return t, "UTC", false, err
	}
	zone = zoneName(l.params["TZID"], offsets)
	t, err = time.ParseInLocation("20060102T150405", v, LoadZone(zone))
	return t, zone, false, err
}

func parseTimes(l line, offsets map[string]string) (out []time.Time) {
	for _, v := range strings.Split(l.value, ",") {
		one := l
		one.value = strings.TrimSpace(v)
		if t, _, _, err := parseTime(one, offsets); err == nil {
			out = append(out, t)
		}
	}
	return out
}

// duration reads a DURATION (P1DT2H30M, P2W).
func duration(s string) time.Duration {
	var total time.Duration
	n, inTime := 0, false
	for _, r := range strings.TrimPrefix(s, "+") {
		switch {
		case r >= '0' && r <= '9':
			n = n*10 + int(r-'0')
			continue
		case r == 'T':
			inTime = true
		case r == 'W':
			total += time.Duration(n) * 7 * 24 * time.Hour
		case r == 'D':
			total += time.Duration(n) * 24 * time.Hour
		case r == 'H':
			total += time.Duration(n) * time.Hour
		case r == 'M' && inTime:
			total += time.Duration(n) * time.Minute
		case r == 'S':
			total += time.Duration(n) * time.Second
		}
		n = 0
	}
	return total
}

// Parse returns the events in calendar text. Events without a usable
// start are left out.
func Parse(s string) []Event {
	lines := unfold(s)
	// File-wide facts first: METHOD and the zones' standard offsets.
	method, tzid, inStd := "", "", false
	offsets := map[string]string{}
	for _, l := range lines {
		switch {
		case l.name == "METHOD":
			method = strings.ToUpper(l.value)
		case l.name == "TZID":
			tzid = l.value
		case l.name == "BEGIN" || l.name == "END":
			inStd = l.name == "BEGIN" && strings.EqualFold(l.value, "STANDARD")
		case l.name == "TZOFFSETTO" && inStd && len(l.value) >= 5:
			offsets[tzid] = l.value[:3] + ":" + l.value[3:5]
		}
	}
	var out []Event
	var e Event
	var dur time.Duration
	depth := 0 // 1 inside a VEVENT, more inside its VALARMs
	for _, l := range lines {
		if l.name == "BEGIN" {
			if strings.EqualFold(l.value, "VEVENT") {
				e, dur, depth = Event{Method: method, Canceled: method == "CANCEL"}, 0, 1
			} else if depth > 0 {
				depth++
			}
			continue
		}
		if l.name == "END" && depth > 0 {
			depth--
			if depth == 0 && e.UID != "" && !e.Start.IsZero() {
				if e.End.IsZero() {
					e.End = e.Start.Add(dur)
					if dur == 0 && e.AllDay {
						e.End = e.Start.AddDate(0, 0, 1)
					}
				}
				out = append(out, e)
			}
			continue
		}
		if depth != 1 {
			continue
		}
		switch l.name {
		case "UID":
			e.UID = l.value
		case "SUMMARY":
			e.Summary = unescape(l.value)
		case "LOCATION":
			e.Location = unescape(l.value)
		case "DESCRIPTION":
			e.Description = unescape(l.value)
		case "SEQUENCE":
			e.Seq, _ = strconv.Atoi(l.value)
		case "DTSTAMP":
			e.Stamp, _, _, _ = parseTime(l, offsets)
		case "DTSTART":
			if t, zone, day, err := parseTime(l, offsets); err == nil {
				e.Start, e.TZ, e.AllDay = t, zone, day
			}
		case "DTEND":
			if t, _, _, err := parseTime(l, offsets); err == nil {
				e.End = t
			}
		case "DURATION":
			dur = duration(l.value)
		case "RRULE":
			e.RRule = l.value
		case "RDATE":
			e.RDates = append(e.RDates, parseTimes(l, offsets)...)
		case "EXDATE":
			e.ExDates = append(e.ExDates, parseTimes(l, offsets)...)
		case "RECURRENCE-ID":
			if t, _, _, err := parseTime(l, offsets); err == nil {
				e.RecurID, e.Future = t, l.params["RANGE"] == "THISANDFUTURE"
			}
		case "STATUS":
			if strings.EqualFold(l.value, "CANCELLED") {
				e.Canceled = true
			}
		}
	}
	return out
}

// overlaps reports whether an event at start takes place in [from, to).
func (e Event) overlaps(start, from, to time.Time) bool {
	end := start.Add(e.End.Sub(e.Start))
	return start.Before(to) && (!start.Before(from) || end.After(from))
}

// Occurrences lists the event's start times in [from, to), repeats
// included. An event already running at from counts.
func (e Event) Occurrences(from, to time.Time) ([]time.Time, error) {
	if e.RRule == "" && len(e.RDates) == 0 {
		if e.overlaps(e.Start, from, to) {
			return []time.Time{e.Start}, nil
		}
		return nil, nil
	}
	loc := LoadZone(e.TZ)
	start := e.Start.In(loc)
	var set rrule.Set
	if e.RRule != "" {
		opt, err := rrule.StrToROptionInLocation(e.RRule, loc)
		if err != nil {
			return nil, fmt.Errorf("rrule %q: %w", e.RRule, err)
		}
		opt.Dtstart = start
		// UNTIL as a date includes that day.
		if _, v, ok := strings.Cut(e.RRule, "UNTIL="); ok {
			if v, _, _ = strings.Cut(v, ";"); len(v) == 8 {
				opt.Until = opt.Until.AddDate(0, 0, 1).Add(-time.Second)
			}
		}
		r, err := rrule.NewRRule(*opt)
		if err != nil {
			return nil, fmt.Errorf("rrule %q: %w", e.RRule, err)
		}
		set.RRule(r)
	} else {
		set.RDate(start)
	}
	for _, t := range e.RDates {
		set.RDate(t.In(loc))
	}
	for _, t := range e.ExDates {
		set.ExDate(t.In(loc))
	}
	var out []time.Time
	for _, t := range set.Between(from.Add(-max(0, e.End.Sub(e.Start))), to, true) {
		if e.overlaps(t, from, to) {
			out = append(out, t)
		}
	}
	return out, nil
}
