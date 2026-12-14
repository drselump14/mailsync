package summary

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/ask"
	"github.com/drselump14/mailsync/internal/msginfo"
	"github.com/drselump14/mailsync/internal/qkal"
)

// maxEventBody is how much of a mail is read for its event: the date and
// place often come after a long greeting.
const maxEventBody = 6000

// ErrNoEvent: the mail is about no event with a date.
var ErrNoEvent = errors.New("no event with a date in this mail")

// Event is the calendar event a raw message is about: its invitation's when
// it has one (no model asked), else as the model reads the text.
func (s *Summer) Event(ctx context.Context, data []byte) (qkal.Event, error) {
	d, _ := msginfo.Readable(data, 64<<10)
	e, ok, err := qkal.FromInvite(msginfo.Calendars(data))
	if err != nil {
		return e, err
	}
	if !ok {
		sent := time.Now()
		if d.Date > 0 {
			sent = time.Unix(d.Date, 0)
		}
		err := s.with(ctx, func(c Chatter, _ string) error {
			var err error
			e, err = FindEvent(ctx, c, s.Lang(), text(data, maxEventBody), sent)
			return err
		})
		if err != nil {
			return e, err
		}
	}
	if strings.TrimSpace(e.Title) == "" {
		e.Title = d.Subject
	}
	if l := qkal.MeetingLink(d.Body); l != "" && !strings.Contains(e.Place+e.Notes, l) {
		e.Notes = strings.TrimSpace(e.Notes + "\n" + l)
	}
	e.Notes = strings.TrimSpace(e.Notes + "\nMail: " + d.Subject + " (" + Name(d.From) + ")")
	last := e.End
	if last.IsZero() {
		last = e.Start
	}
	if e.AllDay {
		last = last.AddDate(0, 0, 1)
	}
	if e.Every == "" && last.Before(time.Now()) {
		e.Warn = append(e.Warn, "this date is in the past")
	}
	return e, nil
}

// FindEvent has the model read the event out of a mail's text, sent at sent
// (what "tomorrow" in it counts from).
func FindEvent(ctx context.Context, c Chatter, lang, text string, sent time.Time) (qkal.Event, error) {
	sent = sent.Local()
	out, err := c.Chat(ctx, []ask.Message{
		{Role: "system", Content: "You read the calendar event out of an email. Answer in exactly these lines and nothing else:\n\n" +
			"Event: yes | no\n" +
			"Title: <what it is, in " + lang + ", at most 8 words, no date or time>\n" +
			"Start: <YYYY-MM-DD HH:MM, or YYYY-MM-DD when no time is given>\n" +
			"End: <the same form, or - when not given>\n" +
			"Zone: <IANA time zone, only when the email names one for the time, else ->\n" +
			"Place: <address, room or venue as written, or ->\n" +
			"Notes: <booking number, what to bring, or the like, one line, or ->\n\n" +
			"Event yes: an appointment, meeting, reservation, trip, delivery, or deadline the reader has on a date. " +
			"Event no: no date is given, or only the date of a past purchase or of the email itself. " +
			"With several events, take the main one. Times are 24-hour. Work out relative dates from when the email was sent. " +
			"Use only facts written in the email; never invent a time or place."},
		{Role: "user", Content: "Sent: " + sent.Format("Monday 2006-01-02 15:04") + "\n" + text},
	}, 400)
	if err != nil {
		return qkal.Event{}, err
	}
	return parseEvent(out)
}

// parseEvent reads the model's reply.
func parseEvent(out string) (qkal.Event, error) {
	f := map[string]string{}
	for _, ln := range strings.Split(strings.ReplaceAll(stripThink(out), "**", ""), "\n") {
		k, v, ok := strings.Cut(ln, ":")
		k = strings.ToLower(strings.TrimSpace(k))
		if v = clean(v); !ok || v == "-" || f[k] != "" {
			continue
		}
		f[k] = v
	}
	var e qkal.Event
	if strings.HasPrefix(strings.ToLower(f["event"]), "no") || f["start"] == "" {
		return e, ErrNoEvent
	}
	loc := time.Local
	if z := f["zone"]; z != "" {
		if l, err := zone(z); err == nil {
			loc = l
		} else {
			e.Warn = append(e.Warn, "time zone "+z+" not understood: the time is as written")
		}
	}
	start, day, err := eventTime(f["start"], loc)
	if err != nil {
		return e, fmt.Errorf("the model gave no usable date: %q", f["start"])
	}
	e.Title, e.Start, e.AllDay, e.Place, e.Notes = f["title"], start, day, f["place"], f["notes"]
	if f["end"] != "" {
		if end, endDay, err := eventTime(f["end"], loc); err == nil && endDay == day && !end.Before(start) {
			e.End = end
		} else {
			e.Warn = append(e.Warn, "end not understood: "+f["end"])
		}
	}
	return e, nil
}

func eventTime(s string, loc *time.Location) (t time.Time, day bool, err error) {
	s = strings.Replace(s, "T", " ", 1)
	for _, l := range []string{"2006-01-02 15:04", "2006-01-02 15:04:05"} {
		if t, err = time.ParseInLocation(l, s, loc); err == nil {
			return t, false, nil
		}
	}
	t, err = time.ParseInLocation("2006-01-02", s, time.Local)
	return t, true, err
}

// zone is an IANA zone or an offset ("+09:00").
func zone(s string) (*time.Location, error) {
	if t, err := time.Parse("-07:00", s); err == nil {
		_, off := t.Zone()
		return time.FixedZone(s, off), nil
	}
	return time.LoadLocation(s)
}
