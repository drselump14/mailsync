package ask

import (
	"context"
	"strings"
	"testing"

	"github.com/drselump14/mailsync/internal/index"
)

func TestDatesAhead(t *testing.T) {
	got := dates(day0) // Saturday 2026-12-05
	for _, want := range []string{
		"tomorrow = after 2026-12-06 before 2026-12-07",
		"next week = after 2026-12-07 before 2026-12-14",
		"Friday = after 2026-12-11 before 2026-12-12",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("dates lacks %q:\n%s", want, got)
		}
	}
}

func TestFindEvents(t *testing.T) {
	week := " event:2026-12-07..2026-12-13"
	for name, tc := range map[string]struct{ reply, want string }{
		"no topic":      {`{"queries": ["account:caps"], "after": "2026-12-07", "before": "2026-12-14", "event": true}`, "account:caps" + week},
		"no search":     {`{"queries": [], "after": "2026-12-07", "before": "2026-12-14", "event": true}`, strings.TrimSpace(week)},
		"topic":         {`{"queries": ["account:caps ISMS"], "after": "2026-12-07", "before": "2026-12-14", "event": true}`, "account:caps ISMS" + week + "|account:caps" + week},
		"no dates":      {`{"queries": [""], "event": true}`, "event:2026-12-05..2027-02-02"},
		"mail, as ever": {`{"queries": ["a"], "after": "2026-12-07"}`, "a after:2026-12-07"},
	} {
		t.Run(name, func(t *testing.T) {
			x := &fakeIndex{}
			if _, err := Find(context.Background(), fixedLLM(tc.reply), x, "q", nil, 10, day0); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(x.searched, "|"); got != tc.want {
				t.Errorf("searched %q, want %q", got, tc.want)
			}
		})
	}

	// Soonest first; mail the topic search missed comes after.
	x := &fakeIndex{matches: map[string][]index.Hit{
		"ISMS" + week:           {hit("late", 12), hit("soon", 8)},
		strings.TrimSpace(week): {hit("late", 12), hit("other", 7), hit("soon", 8)},
	}}
	f, err := Find(context.Background(), fixedLLM(`{"queries": ["ISMS"], "after": "2026-12-07", "before": "2026-12-14", "event": true}`), x, "q", nil, 10, day0)
	if err != nil || len(f.Results) != 3 || f.Core != 2 ||
		f.Results[0].ID != hit("soon", 8).ID || f.Results[1].ID != hit("late", 12).ID {
		t.Errorf("%+v, %v", f, err)
	}
}
