package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/drselump14/mailsync/internal/actlog"
	"github.com/drselump14/mailsync/internal/archive"
	"github.com/drselump14/mailsync/internal/inbox"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/msginfo"
	"github.com/drselump14/mailsync/internal/otp"
	"github.com/drselump14/mailsync/internal/todoist"
)

// junk folders are not searched: spam is where mail written to trick
// someone is.
func (s *mcpServer) junk(folder string) bool {
	switch folderKind(folder) {
	case kindSpam, kindTrash, kindDrafts:
		return true
	}
	return false
}

// stored is a mail the index found, when the AI may know of it.
func (s *mcpServer) stored(r index.Result) (m inbox.Message, data []byte, ok bool) {
	if len(s.cfg.MCP.Accounts) > 0 && !slices.Contains(s.cfg.MCP.Accounts, r.Account) {
		return m, nil, false
	}
	id := strings.Trim(r.MessageID, "<>")
	path := todoist.Locate(r.Path) // its flags may have changed since
	if id == "" || path == "" {
		return m, nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil || s.hidden(data) {
		return m, nil, false
	}
	in := msginfo.ParseAll(data)
	m = inbox.Message{ID: id, Subject: in.Subject, From: in.From, Date: r.Date, Account: r.Account, Path: path,
		Unread: !strings.ContainsRune(maildir.FlagsOf(filepath.Base(path)), 'S')}
	return m, data, true
}

func mcpFold(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(norm.NFKC.String(s)), " "))
}

func mcpHas(text, word string) bool { return strings.Contains(mcpFold(text), mcpFold(word)) }

// searchMail finds mail by words. The index knows what we hide, so a match
// there alone would tell of it ("is there mail with 4111…?"): every word
// must also be in the mail as the AI may see it.
func (s *mcpServer) searchMail(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Words, From, To, Subject, After, Before, Account string
		Unread                                           bool
		Limit                                            int
	}
	if err := mcpArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = 10
	}
	a.Limit = min(a.Limit, 50)
	type term struct{ field, word string }
	var terms []term
	var q []string
	for _, f := range []struct{ field, text string }{{"", a.Words}, {"from", a.From}, {"to", a.To}, {"subject", a.Subject}} {
		for _, w := range strings.Fields(strings.ReplaceAll(f.text, `"`, " ")) {
			terms = append(terms, term{f.field, w})
			if f.field != "" {
				q = append(q, f.field+`:"`+w+`"`)
			} else {
				q = append(q, `"`+w+`"`) // quoted: no operators
			}
		}
	}
	for _, d := range []struct{ k, v string }{{"after", a.After}, {"before", a.Before}} {
		if d.v == "" {
			continue
		}
		if _, err := time.Parse("2006-01-02", d.v); err != nil {
			return nil, errors.New("dates are YYYY-MM-DD")
		}
		q = append(q, d.k+":"+d.v)
	}
	if len(q) == 0 {
		return nil, errors.New("give words, from, to, subject, after or before")
	}
	if a.Unread {
		q = append(q, "is:unread")
	}
	if a.Account != "" {
		name := ""
		for _, c := range s.cfg.Accounts {
			if s.accountName(c.Name) == a.Account {
				name = c.Name
			}
		}
		if name == "" {
			return nil, errors.New("no such account")
		}
		q = append(q, `account:"`+name+`"`)
	}
	// More than asked for: some will be left out below.
	const look = 400
	rs, err := s.search(ctx, strings.Join(q, " "), look)
	if err != nil {
		return nil, err
	}
	out, more := []mcpListed{}, len(rs) == look
	for _, r := range rs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if s.junk(r.Folder) {
			continue
		}
		m, data, ok := s.stored(r)
		if !ok {
			continue
		}
		d, _ := msginfo.Readable(data, 1<<20)
		if otp.Find(d.Subject, d.Body) != "" {
			continue // being found would tell what it is about
		}
		in := msginfo.ParseAll(data)
		text := map[string]string{"from": s.clean(in.From + " " + in.Addr), "to": s.clean(in.To), "subject": s.clean(d.Subject)}
		text[""] = text["from"] + " " + text["to"] + " " + text["subject"] + " " + s.clean(d.Body)
		if slices.ContainsFunc(terms, func(t term) bool { return !mcpHas(text[t.field], t.word) }) {
			continue
		}
		if len(out) >= a.Limit {
			more = true
			break
		}
		l, _ := s.show(m)
		l.Folder, l.Unread = s.clean(r.Folder), m.Unread
		out = append(out, l)
	}
	return map[string]any{"mails": out, "more": more}, nil
}

func (s *mcpServer) listEvents(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct{ From, To string }
	if err := mcpArgs(raw, &a); err != nil {
		return nil, err
	}
	day := func(v string, def time.Time) (time.Time, error) {
		if v == "" {
			return def, nil
		}
		return time.ParseInLocation("2006-01-02", v, time.Local)
	}
	from, err := day(a.From, time.Now())
	to, err2 := day(a.To, from.AddDate(0, 0, 6))
	if err != nil || err2 != nil {
		return nil, errors.New("dates are YYYY-MM-DD")
	}
	if to.Format("20060102") < from.Format("20060102") || to.After(from.AddDate(1, 0, 1)) {
		return nil, errors.New("to must not be before from, nor more than a year after")
	}
	rs, err := s.search(ctx, "event:"+from.Format("2006-01-02")+".."+to.Format("2006-01-02"), 200)
	if err != nil {
		return nil, err
	}
	type event struct {
		Start  string `json:"start"`
		AllDay bool   `json:"all_day,omitempty"`
		mcpListed
	}
	out := []event{}
	for _, r := range rs {
		if s.junk(r.Folder) || r.Event.IsZero() {
			continue
		}
		m, _, ok := s.stored(r)
		if !ok {
			continue
		}
		e := event{Start: r.Event.Format("2006-01-02 15:04"), AllDay: r.AllDay}
		if r.AllDay {
			e.Start = r.Event.Format("2006-01-02")
		}
		e.mcpListed, _ = s.show(m)
		out = append(out, e)
	}
	return map[string]any{"events": out}, nil
}

func (s *mcpServer) addTodo(_ context.Context, raw json.RawMessage) (any, error) {
	return s.each(raw, func(m inbox.Message) error {
		if isTodo(m) { // the step would complete it
			return nil
		}
		_, err := actStep(s.model(), "todo", m.ID)
		return err
	})
}

const undoDays = 7

// aiSteps are the steps the AI took, oldest first, less those taken back.
// They come from the action history, so a later run can undo them too.
func aiSteps(evs []actlog.Event, since time.Time) []actlog.Event {
	var out []actlog.Event
	for _, e := range evs {
		if e.Source != "mcp" || e.MessageID == "" || e.At.Before(since) {
			continue
		}
		switch e.Action {
		case actlog.Archive, actlog.Read, actlog.Todo:
			out = append(out, e)
		case actlog.Undo:
			for i := len(out) - 1; i >= 0; i-- {
				if out[i].MessageID == e.MessageID && out[i].Account == e.Account {
					out = slices.Delete(out, i, i+1)
					break
				}
			}
		}
	}
	return out
}

func (s *mcpServer) undo(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Steps int `json:"steps"`
	}
	if err := mcpArgs(raw, &a); err != nil {
		return nil, err
	}
	if !s.cfg.Summary.HistoryOn() {
		return nil, errors.New("undo needs the action history, which the user has off (summary.history)")
	}
	evs, err := actlog.Load(stateFile(s.cfg, "actions.jsonl"))
	if err != nil {
		return nil, err
	}
	steps := aiSteps(evs, time.Now().AddDate(0, 0, -undoDays))
	if len(steps) == 0 {
		return nil, errors.New("nothing to undo")
	}
	type undone struct {
		Step   string     `json:"step"`
		Result string     `json:"result"`
		Mail   *mcpListed `json:"mail,omitempty"`
	}
	out := []undone{}
	res := map[string]any{}
	for range min(max(a.Steps, 1), maxRefs, len(steps)) {
		e := steps[len(steps)-1]
		steps = steps[:len(steps)-1]
		u := undone{Step: map[string]string{actlog.Archive: "archive", actlog.Read: "mark_read", actlog.Todo: "add_todo"}[e.Action], Result: "undone"}
		did, err := s.undoStep(ctx, e)
		if err != nil { // the rest came before it: stop
			res["failed"] = u.Step + ": " + s.safeErr(err)
			break
		}
		if !did {
			u.Result = "left alone: the mail was moved or changed since"
		}
		s.model().logAction(actlog.Event{Action: actlog.Undo, Source: "mcp", Account: e.Account, MessageID: e.MessageID, From: e.From, Subject: e.Subject})
		for _, m := range s.visible() {
			if m.ID == e.MessageID && m.Account == e.Account {
				l, _ := s.show(m)
				l.Unread, l.Todo = m.Unread, isTodo(m)
				u.Mail = &l
			}
		}
		out = append(out, u)
	}
	res["undone"] = out
	return res, nil
}

// undoStep takes e back; false when the mail is not as e left it.
func (s *mcpServer) undoStep(ctx context.Context, e actlog.Event) (bool, error) {
	m := s.model()
	acct := m.account(e.Account)
	if acct == nil {
		return false, nil
	}
	var at *inbox.Message
	for _, x := range inbox.Messages(s.cfg) {
		if x.ID == e.MessageID && x.Account == e.Account {
			at = &x
		}
	}
	if e.Action == actlog.Archive {
		if at != nil {
			return false, nil // back already
		}
		// Let the archiving reach the server first, or it would take the
		// mail out again.
		if err := m.syncWaitFn(acct.Name, []string{"INBOX", acct.ArchiveFolder}); err != nil {
			return false, err
		}
		var known []string
		if cs, err := s.copies(ctx, e.MessageID); err == nil {
			for _, c := range cs {
				if p := todoist.Locate(c.Path); c.Account == acct.Name && p != "" {
					known = append(known, p)
				}
			}
		}
		r, err := archive.Restore(s.cfg, acct, e.MessageID, e.At, known)
		if errors.Is(err, archive.ErrNotFound) {
			return false, nil
		}
		if r.File != "" {
			drive(m, m.pushArchived([]archive.Result{r}))
		}
		return err == nil, err
	}
	if at == nil {
		return false, nil
	}
	flags := maildir.FlagsOf(filepath.Base(at.Path))
	was := flags
	if e.Action == actlog.Todo {
		if !strings.ContainsRune(flags, 'F') {
			return false, nil // completed or unstarred
		}
		// The task first; its link too, as completing a task archives the mail.
		links := m.todoLinks()
		if l, ok := links.Get(e.Account, e.MessageID); ok {
			c, err := todoist.New(s.cfg.Todoist)
			if err != nil {
				return false, err
			}
			if err := links.Delete(e.Account, e.MessageID); err != nil {
				return false, err
			}
			if err := c.Close(ctx, l.TaskID); err != nil {
				return false, errors.Join(fmt.Errorf("todoist: %w", err), links.Put(l))
			}
		}
		flags = strings.ReplaceAll(flags, "F", "")
	}
	if e.Unread || e.Action == actlog.Read {
		flags = strings.ReplaceAll(flags, "S", "")
	}
	if flags == was {
		return false, nil
	}
	if _, err := maildir.RenameFlags(at.Path, maildir.NormFlags(flags)); err != nil {
		return false, err
	}
	drive(m, m.push(map[string]bool{e.Account: true}, "INBOX"))
	return true, nil
}
