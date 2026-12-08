package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/drselump14/mailsync/internal/actlog"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/summary"
)

func TestAct(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Summary: config.Summary{Endpoint: "http://127.0.0.1:1/v1", Model: "m"},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: ".",
			ArchiveFolder: "Archive", PushDeletes: true, PushNew: true}}}
	in := filepath.Join(root, "w", "INBOX")
	writeRaw(t, in, "new", "1,U=1", "Message-ID: <a@x>\nFrom: Tanaka <t@corp.jp>\nSubject: Plan\nDate: Wed, 02 Dec 2026 10:00:00 +0900\n\nPlease review.\n")
	writeRaw(t, in, "new", "2,U=2", "Message-ID: <b@x>\nFrom: Shop <s@shop.jp>\nSubject: Sale\nDate: Tue, 01 Dec 2026 10:00:00 +0900\n\nSale.\n")
	summary.OpenCache(summary.CachePath(cfg)).Put("m", "a@x", summary.Line{Action: summary.Todo, Text: "Asks for a review."})
	model := func() *mailModel {
		m := newMailModel(cfg)
		m.listView, m.source = true, "widget"
		m.syncFn = func(string, string) {}
		m.reload()
		return m
	}

	if err := actOn(model(), "accept", "a@x"); err != nil { // the suggestion: todo
		t.Fatal(err)
	}
	m := model()
	if it := m.items[m.itemIndex("a@x")]; !flagged(&it) || it.Unread {
		t.Fatalf("accept todo: %s", it.Path)
	}
	if err := actOn(model(), "accept", "b@x"); err == nil || !strings.Contains(err.Error(), "no suggestion") {
		t.Fatalf("no suggestion: %v", err)
	}
	if err := actOn(model(), "archive", "b@x"); err != nil {
		t.Fatal(err)
	}
	if m := model(); len(m.all) != 1 {
		t.Fatalf("archive: %d left", len(m.all))
	}
	if err := actOn(model(), "zap", "a@x"); err == nil {
		t.Fatal("unknown step")
	}
	if err := actOn(model(), "archive", "gone@x"); err == nil || !strings.Contains(err.Error(), "not in the Inbox") {
		t.Fatalf("missing: %v", err)
	}
	ev, err := actlog.Load(filepath.Join(root, "actions.jsonl"))
	if err != nil || len(ev) != 2 {
		t.Fatalf("history: %+v %v", ev, err)
	}
	if e := ev[0]; e.Action != "todo" || e.Source != "widget" || !e.Accepted || e.Suggested != "todo" {
		t.Fatalf("todo event: %+v", e)
	}
	if e := ev[1]; e.Action != "archive" || e.Source != "widget" || e.Accepted {
		t.Fatalf("archive event: %+v", e)
	}
}

func (m *mailModel) itemIndex(id string) int {
	for i := range m.items {
		if m.items[i].ID == id {
			return i
		}
	}
	return -1
}
