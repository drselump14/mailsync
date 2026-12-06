package actlog

import (
	"path/filepath"
	"testing"
)

func TestLog(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "a", "actions.jsonl")}
	l.Add(Event{Action: Archive, From: "News@Shop.example", Suggested: Archive, Accepted: true})
	l.Add(Event{Action: Archive, From: "news@shop.example"})
	l.Add(Event{Action: Todo, From: "boss@corp.example"})
	ev, err := Load(l.Path)
	if err != nil || len(ev) != 3 || ev[0].Domain != "shop.example" || ev[0].At.IsZero() || !ev[0].Accepted {
		t.Fatalf("%+v %v", ev, err)
	}
	if n := By(ev, func(e Event) string { return e.From })["news@shop.example"][Archive]; n != 2 {
		t.Fatalf("tally %d", n)
	}
	if ev, err := Load(filepath.Join(t.TempDir(), "none")); err != nil || ev != nil {
		t.Fatal("missing file")
	}
}
