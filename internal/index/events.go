package index

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/drselump14/mailsync/internal/ics"
	"github.com/drselump14/mailsync/internal/msginfo"
)

// Calendar events found in mail, for event: searches. These tables are
// separate from docs (no schemaVersion bump, so no rebuild). events_todo
// lists the messages the next Update reads: new ones, added by a trigger,
// and on first use all of them (see queueEvents).
const eventSchema = `
CREATE TABLE IF NOT EXISTS events_todo (id INTEGER PRIMARY KEY);
CREATE TABLE IF NOT EXISTS events (
  doc INTEGER NOT NULL,          -- docs.id
  uid TEXT NOT NULL, method TEXT NOT NULL, canceled INTEGER NOT NULL,
  seq INTEGER NOT NULL, stamp INTEGER NOT NULL,
  start INTEGER NOT NULL, end INTEGER NOT NULL, allday INTEGER NOT NULL, tz TEXT NOT NULL,
  rrule TEXT NOT NULL, rdates TEXT NOT NULL, exdates TEXT NOT NULL,
  recurid INTEGER NOT NULL, future INTEGER NOT NULL,  -- recurid 0: the whole series
  PRIMARY KEY (doc, uid, recurid)
);
CREATE TRIGGER IF NOT EXISTS docs_ai_events AFTER INSERT ON docs BEGIN
  INSERT OR IGNORE INTO events_todo VALUES (new.id);
END;
CREATE TRIGGER IF NOT EXISTS docs_ad_events AFTER DELETE ON docs BEGIN
  DELETE FROM events WHERE doc = old.id;
  DELETE FROM events_todo WHERE id = old.id;
END;
`

// queueEvents lists every message in events_todo, once per index: those
// indexed before there was an events table.
func queueEvents(db *sql.DB) error {
	var done int // looked up first: a write waits for whoever is indexing
	if err := db.QueryRow(`SELECT count(*) FROM meta WHERE k = 'events'`).Scan(&done); err == nil && done > 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT OR IGNORE INTO meta VALUES ('events', '1')`)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO events_todo SELECT id FROM docs`); err != nil {
		return err
	}
	return tx.Commit()
}

func joinTimes(ts []time.Time) string {
	s := make([]string, len(ts))
	for i, t := range ts {
		s[i] = strconv.FormatInt(t.Unix(), 10)
	}
	return strings.Join(s, ",")
}

func splitTimes(s string) (out []time.Time) {
	for _, f := range strings.Split(s, ",") {
		if n, err := strconv.ParseInt(f, 10, 64); err == nil {
			out = append(out, time.Unix(n, 0))
		}
	}
	return out
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// readEvents returns the events in a mail file. ok is false when the file
// can't be read (it was moved: the next Update has its new path).
func readEvents(path string) (es []ics.Event, ok bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	low := bytes.ToLower(data)
	if !bytes.Contains(low, []byte("text/calendar")) && !bytes.Contains(low, []byte("application/ics")) && !bytes.Contains(low, []byte(".ics")) {
		return nil, true
	}
	for _, c := range msginfo.Calendars(data) {
		es = append(es, ics.Parse(c)...)
	}
	return es, true
}

// updateEvents reads the calendar events of messages not read yet.
func (x *Index) updateEvents(ctx context.Context) error {
	last := int64(-1)
	for {
		type job struct {
			id   int64
			path string
			es   []ics.Event
			ok   bool
		}
		var jobs []*job
		rows, err := x.db.QueryContext(ctx, `SELECT d.id, d.path FROM events_todo t JOIN docs d ON d.id = t.id
			WHERE t.id > ? ORDER BY t.id LIMIT 2000`, last)
		if err != nil {
			return err
		}
		for rows.Next() {
			j := &job{}
			if err := rows.Scan(&j.id, &j.path); err != nil {
				rows.Close()
				return err
			}
			jobs = append(jobs, j)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(jobs) == 0 {
			return nil
		}
		last = jobs[len(jobs)-1].id
		const workers = 8
		var wg sync.WaitGroup
		for w := range workers {
			wg.Go(func() {
				for i := w; i < len(jobs) && ctx.Err() == nil; i += workers {
					jobs[i].es, jobs[i].ok = readEvents(jobs[i].path)
				}
			})
		}
		wg.Wait()
		tx, err := x.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		for _, j := range jobs {
			if !j.ok {
				continue
			}
			// The same event often comes twice (inline and as invite.ics).
			for _, e := range j.es {
				if _, err := tx.Exec(`INSERT OR IGNORE INTO events VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
					j.id, e.UID, e.Method, e.Canceled, e.Seq, unixOrZero(e.Stamp), e.Start.Unix(), e.End.Unix(), e.AllDay, e.TZ,
					e.RRule, joinTimes(e.RDates), joinTimes(e.ExDates), unixOrZero(e.RecurID), e.Future); err != nil {
					tx.Rollback()
					return fmt.Errorf("index events %s: %w", j.path, err)
				}
			}
			if _, err := tx.Exec(`DELETE FROM events_todo WHERE id = ?`, j.id); err != nil {
				tx.Rollback()
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
}

// occurrence is when a message's event takes place.
type occurrence struct {
	start  time.Time
	allDay bool
}

// invite is an event with the message it came in.
type invite struct {
	ics.Event
	doc   int64
	msgid string
}

// newer: a later version of the same event.
func (a invite) newer(b invite) bool {
	if a.Seq != b.Seq {
		return a.Seq > b.Seq
	}
	return a.Stamp.After(b.Stamp)
}

// eventsIn finds the messages whose event takes place in [from, to), with
// its first time there. Only the latest version of each event counts, and
// canceled ones don't.
func (x *Index) eventsIn(ctx context.Context, from, to time.Time) (map[int64]occurrence, error) {
	rows, err := x.db.QueryContext(ctx, `SELECT d.account, d.id, coalesce(d.msgid,''), e.uid, e.method, e.canceled, e.seq, e.stamp,
		e.start, e.end, e.allday, e.tz, e.rrule, e.rdates, e.exdates, e.recurid, e.future FROM events e JOIN docs d ON d.id = e.doc`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byEvent := map[string][]invite{}
	copies := map[string][]int64{} // a message's copies in several folders
	for rows.Next() {
		var acct, rdates, exdates string
		var stamp, start, end, recurid int64
		var v invite
		if err := rows.Scan(&acct, &v.doc, &v.msgid, &v.UID, &v.Method, &v.Canceled, &v.Seq, &stamp,
			&start, &end, &v.AllDay, &v.TZ, &v.RRule, &rdates, &exdates, &recurid, &v.Future); err != nil {
			return nil, err
		}
		v.Stamp, v.Start, v.End = time.Unix(stamp, 0), time.Unix(start, 0), time.Unix(end, 0)
		v.RDates, v.ExDates = splitTimes(rdates), splitTimes(exdates)
		if recurid != 0 {
			v.RecurID = time.Unix(recurid, 0)
		}
		k := acct + "\x00" + v.UID
		byEvent[k] = append(byEvent[k], v)
		mk := acct + "\x00" + dedupeKey(v.doc, v.msgid)
		if !slices.Contains(copies[mk], v.doc) {
			copies[mk] = append(copies[mk], v.doc)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// splits: where the later parts of a split series start.
	splits := map[string][]time.Time{}
	for k, vs := range byEvent {
		base, at := splitUID(k)
		if !at.IsZero() && slices.ContainsFunc(vs, func(v invite) bool { return v.RecurID.IsZero() && v.RRule != "" }) {
			splits[base] = append(splits[base], at)
		}
	}
	out := map[int64]occurrence{}
	for k, vs := range byEvent {
		acct, _, _ := strings.Cut(k, "\x00")
		base, at := splitUID(k)
		var ends time.Time
		for _, s := range splits[base] {
			if s.After(at) && (ends.IsZero() || s.Before(ends)) {
				ends = s
			}
		}
		for _, o := range resolve(vs, from, to) {
			if !ends.IsZero() && o.RRule != "" && !o.at.Before(ends) {
				continue // the next part has it
			}
			for _, id := range copies[acct+"\x00"+dedupeKey(o.doc, o.msgid)] {
				if old, ok := out[id]; !ok || o.at.Before(old.start) {
					out[id] = occurrence{o.at, o.AllDay}
				}
			}
		}
	}
	return out, nil
}

// Changing "this and following events" in Google Calendar ends a series
// and starts another, whose UID is the old one plus _R and its start in
// UTC. The old series' guests often get no mail that it ended.
var splitRE = regexp.MustCompile(`_R(\d{8}T\d{6})(@google\.com)$`)

func splitUID(uid string) (base string, at time.Time) {
	m := splitRE.FindStringSubmatchIndex(uid)
	if m == nil {
		return uid, time.Time{}
	}
	at, err := time.Parse("20060102T150405", uid[m[2]:m[3]])
	if err != nil {
		return uid, time.Time{}
	}
	return uid[:m[0]] + uid[m[4]:m[5]], at
}

type placed struct {
	invite
	at time.Time
}

// resolve works out when one event (all the mail about it) takes place in
// [from, to): the latest version of the series, with single occurrences
// moved or canceled.
func resolve(vs []invite, from, to time.Time) []placed {
	// Replies ("Accepted: ...") only count when they are all there is: the
	// meeting is the user's own.
	var said []invite
	for _, v := range vs {
		if v.Method != "REPLY" && v.Method != "COUNTER" && v.Method != "REFRESH" && v.Method != "DECLINECOUNTER" {
			said = append(said, v)
		}
	}
	if len(said) > 0 {
		vs = said
	}
	var series *invite
	single := map[int64]invite{}
	for _, v := range vs {
		if v.RecurID.IsZero() {
			if series == nil || v.newer(*series) {
				series = &v
			}
		} else if old, ok := single[v.RecurID.Unix()]; !ok || v.newer(old) {
			single[v.RecurID.Unix()] = v
		}
	}
	if series != nil && series.Canceled {
		return nil
	}
	var out []placed
	if series != nil {
		ts, err := series.Occurrences(from, to)
		if err != nil {
			ts = nil // a repeat rule we can't read: leave the event out
		}
	next:
		for _, t := range ts {
			if _, ok := single[t.Unix()]; ok {
				continue // moved, changed or canceled
			}
			for _, s := range single {
				if s.Future && s.Canceled && !t.Before(s.RecurID) {
					continue next
				}
			}
			out = append(out, placed{*series, t})
		}
	}
	for _, s := range single {
		if s.Canceled {
			continue
		}
		if series != nil && series.newer(s) {
			// The series changed since: the change only stands if the
			// series still has that occurrence.
			ts, _ := series.Occurrences(s.RecurID, s.RecurID.Add(time.Second))
			if !slices.ContainsFunc(ts, s.RecurID.Equal) {
				continue
			}
		}
		one := s
		one.RRule, one.RDates = "", nil
		if ts, _ := one.Occurrences(from, to); len(ts) > 0 {
			out = append(out, placed{s, ts[0]})
		}
	}
	return out
}

// parse is Parse, with the messages of an event: filter looked up.
func (x *Index) parse(ctx context.Context, s string) (*Query, error) {
	q, err := Parse(s)
	if err != nil || q.EventFrom.IsZero() {
		return q, err
	}
	q.events, err = x.eventsIn(ctx, q.EventFrom, q.EventTo)
	return q, err
}

// byEventTime sorts ids by when their event takes place, soonest first.
func (q *Query) byEventTime(ids []int64) {
	slices.SortStableFunc(ids, func(a, b int64) int { return q.events[a].start.Compare(q.events[b].start) })
}
