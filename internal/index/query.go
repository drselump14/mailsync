package index

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Query is a parsed search query.
//
//	words            all must match (substring, any language)
//	"a phrase"       exact substring
//	-word            must not match
//	a OR b           either (between two terms)
//	from: to: subject: body:   restrict a term to a field
//	account: folder:           exact account / folder (folder: substring)
//	is:unread|read|flagged|replied|draft
//	after:YYYY-MM-DD before:YYYY-MM-DD   when it was sent
//	event:YYYY-MM-DD[..YYYY-MM-DD]       invitations to events on those days
type Query struct {
	Groups  [][]Term // AND of OR-groups
	Not     []Term
	Account string
	Folder  string
	Flags   map[byte]bool // required flags (true) / forbidden (false)
	After   time.Time
	Before  time.Time
	// Events taking place in [EventFrom, EventTo); zero: no such filter.
	EventFrom, EventTo time.Time
	events             map[int64]occurrence // the messages that match, see Index.parse
}

type Term struct {
	Field string // "" = any text field
	Text  string
}

var textFields = map[string]string{"from": "sender", "to": "recipients", "subject": "subject", "body": "body"}

func tokenize(s string) []string {
	var out []string
	var b strings.Builder
	inQ := false
	flush := func() {
		if b.Len() > 0 {
			out = append(out, b.String())
			b.Reset()
		}
	}
	for _, r := range s {
		switch {
		case r == '"':
			inQ = !inQ
			b.WriteRune(r)
		case unicode.IsSpace(r) && !inQ:
			flush()
		default:
			b.WriteRune(r)
		}
	}
	flush()
	return out
}

// Parse parses a query string.
func Parse(s string) (*Query, error) {
	q := &Query{Flags: map[byte]bool{}}
	toks := tokenize(s)
	for i := 0; i < len(toks); i++ {
		tok := toks[i]
		if tok == "OR" {
			continue // handled when the next term is read
		}
		neg := strings.HasPrefix(tok, "-") && len(tok) > 1
		if neg {
			tok = tok[1:]
		}
		field, val := "", tok
		if k, v, ok := strings.Cut(tok, ":"); ok && !strings.HasPrefix(tok, `"`) {
			lk := strings.ToLower(k)
			switch {
			case lk == "account":
				q.Account = unquote(v)
				continue
			case lk == "folder":
				q.Folder = unquote(v)
				continue
			case lk == "is":
				f, ok := map[string]byte{"unread": 'S', "read": 'S', "seen": 'S', "flagged": 'F', "starred": 'F', "replied": 'R', "draft": 'D'}[strings.ToLower(v)]
				if !ok {
					return nil, fmt.Errorf("unknown is:%s (unread, read, flagged, replied, draft)", v)
				}
				want := strings.ToLower(v) != "unread"
				if neg {
					want = !want
				}
				q.Flags[f] = want
				continue
			case lk == "after" || lk == "before":
				t, err := time.ParseInLocation("2006-01-02", v, time.Local)
				if err != nil {
					return nil, fmt.Errorf("%s: want YYYY-MM-DD, got %q", lk, v)
				}
				if lk == "after" {
					q.After = t
				} else {
					q.Before = t
				}
				continue
			case lk == "event":
				if neg {
					return nil, fmt.Errorf("event: can't be excluded")
				}
				first, last, ranged := strings.Cut(v, "..")
				if !ranged {
					last = first
				}
				from, err := time.ParseInLocation("2006-01-02", first, time.Local)
				to, err2 := time.ParseInLocation("2006-01-02", last, time.Local)
				if err != nil || err2 != nil || to.Before(from) {
					return nil, fmt.Errorf("event: want YYYY-MM-DD or YYYY-MM-DD..YYYY-MM-DD, got %q", v)
				}
				q.EventFrom, q.EventTo = from, to.AddDate(0, 0, 1)
				continue
			case textFields[lk] != "":
				field, val = textFields[lk], v
			}
		}
		val = unquote(val)
		if val == "" {
			continue
		}
		t := Term{Field: field, Text: val}
		switch {
		case neg:
			q.Not = append(q.Not, t)
		case i > 0 && toks[i-1] == "OR" && len(q.Groups) > 0:
			q.Groups[len(q.Groups)-1] = append(q.Groups[len(q.Groups)-1], t)
		default:
			q.Groups = append(q.Groups, []Term{t})
		}
	}
	return q, nil
}

func unquote(s string) string { return strings.Trim(s, `"`) }

// short terms can't use the trigram index and fall back to LIKE.
func short(s string) bool { return utf8.RuneCountInString(s) < 3 }

func ftsString(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func likeString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

// ftsTerm renders a term for FTS5 MATCH, or "" if it is too short.
func ftsTerm(t Term) string {
	if short(t.Text) {
		return ""
	}
	if t.Field != "" {
		return "{" + t.Field + "} : " + ftsString(t.Text)
	}
	return ftsString(t.Text)
}

// shortTerm renders a 1–2 character term: via the grams index when it
// can (CJK bigram / short word, then a LIKE check for field-restricted
// terms), else a LIKE scan.
func shortTerm(t Term, args *[]any) string {
	g := gramTerm(t.Text)
	if g == "" {
		return likeTerm(t, args)
	}
	*args = append(*args, ftsString(g))
	cond := "d.id IN (SELECT rowid FROM grams WHERE grams MATCH ?)"
	if t.Field != "" {
		cond += " AND " + likeTerm(t, args)
	}
	return "(" + cond + ")"
}

// longTerm renders a 3+ character term as a subquery on the trigram index.
func longTerm(t Term, args *[]any) string {
	*args = append(*args, ftsTerm(t))
	return "d.id IN (SELECT rowid FROM fts WHERE fts MATCH ?)"
}

// likeTerm renders a term as a LIKE condition on docs (d.).
func likeTerm(t Term, args *[]any) string {
	cols := []string{"subject", "sender", "recipients", "body"}
	if t.Field != "" {
		cols = []string{t.Field}
	}
	var ors []string
	for _, c := range cols {
		ors = append(ors, "d."+c+` LIKE ? ESCAPE '\'`)
		*args = append(*args, likeString(t.Text))
	}
	return "(" + strings.Join(ors, " OR ") + ")"
}

// sql builds the WHERE clause (over docs d) and whether FTS is used.
func (q *Query) sql() (where string, args []any, match string) {
	var conds, fts []string
	for _, g := range q.Groups {
		allLong := true
		for _, t := range g {
			if short(t.Text) {
				allLong = false
			}
		}
		if allLong {
			var parts []string
			for _, t := range g {
				parts = append(parts, ftsTerm(t))
			}
			fts = append(fts, "("+strings.Join(parts, " OR ")+")")
			continue
		}
		var ors []string
		for _, t := range g {
			if short(t.Text) {
				ors = append(ors, shortTerm(t, &args))
			} else {
				ors = append(ors, longTerm(t, &args))
			}
		}
		conds = append(conds, "("+strings.Join(ors, " OR ")+")")
	}
	var nots []string
	for _, t := range q.Not {
		if s := ftsTerm(t); s != "" && len(fts) > 0 {
			nots = append(nots, s) // FTS5 NOT is binary: (a AND b) NOT c
		} else if short(t.Text) {
			conds = append(conds, "NOT "+shortTerm(t, &args))
		} else {
			conds = append(conds, "NOT "+longTerm(t, &args))
		}
	}
	if q.Account != "" {
		conds = append(conds, "d.account = ?")
		args = append(args, q.Account)
	}
	if q.Folder != "" {
		conds = append(conds, "d.folder LIKE ? ESCAPE '\\'")
		args = append(args, likeString(q.Folder))
	}
	for f, want := range q.Flags {
		if want {
			conds = append(conds, "instr(d.flags, ?) > 0")
		} else {
			conds = append(conds, "instr(d.flags, ?) = 0")
		}
		args = append(args, string(f))
	}
	if !q.After.IsZero() {
		conds = append(conds, "d.date >= ?")
		args = append(args, q.After.Unix())
	}
	if !q.Before.IsZero() {
		conds = append(conds, "d.date < ?")
		args = append(args, q.Before.Unix())
	}
	if !q.EventFrom.IsZero() {
		ids := make([]string, 0, len(q.events))
		for id := range q.events {
			ids = append(ids, strconv.FormatInt(id, 10))
		}
		conds = append(conds, "d.id IN ("+strings.Join(ids, ",")+")")
	}
	match = strings.Join(fts, " AND ")
	for _, n := range nots {
		match = "(" + match + ") NOT " + n
	}
	return strings.Join(conds, " AND "), args, match
}
