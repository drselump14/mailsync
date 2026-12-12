package main

import (
	"bytes"
	"net/mail"
	"os"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/actlog"
)

// actions is the history of what was done with mail (summary.history),
// for smarter suggestions later; nil when it is off.
func (m *mailModel) actions() *actlog.Log {
	if m.actLog == nil && m.cfg.Summary.HistoryOn() {
		m.actLog = &actlog.Log{Path: stateFile(m.cfg, "actions.jsonl")}
	}
	return m.actLog
}

// event describes action on it now, before it is done (the file may move).
func (m *mailModel) event(it *mailItem, action string) actlog.Event {
	e := actlog.Event{Action: action, Source: "list", Account: it.Account, Folder: it.folder, MessageID: it.ID,
		From: it.addr, Subject: it.Subject, Category: string(it.cat), Why: it.why, Unread: it.Unread, Accepted: m.accepting}
	switch {
	case m.reading:
		e.Source = "reading"
	case m.sumOn():
		e.Source = "summary"
	}
	if m.source != "" { // mailsync act: the widget
		e.Source = m.source
	}
	if !it.Date.IsZero() {
		e.AgeHours = float64(time.Since(it.Date).Round(time.Minute)) / float64(time.Hour)
	}
	if _, r := m.sumRowOf(it); r != nil && r.line.Text != "" && !r.failed {
		e.Suggested, e.ByModel, e.Summary = r.suggested(), r.line.Action != "" && r.usual == "", r.line.Text
		if r.changed() {
			e.Changed, e.Accepted = true, false
		}
	}
	if data, err := os.ReadFile(it.Path); err == nil {
		if msg, err := mail.ReadMessage(bytes.NewReader(data)); err == nil {
			e.ListID = strings.Trim(strings.TrimSpace(msg.Header.Get("List-Id")), "<>")
			if i := strings.LastIndex(e.ListID, "<"); i >= 0 { // "Name <id>"
				e.ListID = strings.Trim(e.ListID[i:], "<>")
			}
		}
	}
	return e
}

// logAction records e; a failure to write is not worth bothering the reader.
func (m *mailModel) logAction(e actlog.Event) {
	if l := m.actions(); l != nil {
		_ = l.Add(e)
	}
}
