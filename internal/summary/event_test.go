package summary

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/drselump14/mailsync/internal/ask"
)

type eventLLM struct {
	reply string
	got   []ask.Message
}

func (f *eventLLM) Chat(_ context.Context, msgs []ask.Message, _ int) (string, error) {
	f.got = msgs
	return f.reply, nil
}

func TestFindEvent(t *testing.T) {
	sent := time.Date(2026, 12, 14, 10, 0, 0, 0, time.Local)
	c := &eventLLM{reply: "Event: yes\nTitle: Dentist\nStart: 2026-12-21 14:00\nEnd: 2026-12-21 15:00\nZone: +00:00\nPlace: Shinjuku: 3F\nNotes: -"}
	e, err := FindEvent(context.Background(), c, "English", "Subject: x", sent)
	if err != nil || e.Title != "Dentist" || e.Place != "Shinjuku: 3F" || e.Notes != "" || e.AllDay ||
		!e.Start.Equal(time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)) || e.End.Sub(e.Start) != time.Hour {
		t.Fatalf("%+v %v", e, err)
	}
	if !strings.HasPrefix(c.got[1].Content, "Sent: Monday 2026-12-14 10:00\n") {
		t.Fatalf("%q", c.got[1].Content)
	}
	for _, r := range []string{"Event: no\nTitle: -\nStart: -", "", "Event: yes\nStart: -"} {
		if _, err := parseEvent(r); !errors.Is(err, ErrNoEvent) {
			t.Errorf("%q: %v", r, err)
		}
	}
	if _, err := parseEvent("Event: yes\nStart: next week"); err == nil {
		t.Error("no date")
	}
	e, err = parseEvent("Event: yes\nTitle: Pay\nStart: 2026-12-25\nEnd: soon\nZone: Mars")
	if err != nil || !e.AllDay || !e.End.IsZero() || len(e.Warn) != 2 {
		t.Fatalf("%+v %v", e, err)
	}
}
