package summary

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drselump14/mailsync/internal/ask"
)

type fake struct{ got []ask.Message }

func (f *fake) Chat(_ context.Context, msgs []ask.Message, _ int) (string, error) {
	f.got = msgs
	return "<think>hmm</think>\n \"Meeting moved to 3 pm.\" \n", nil
}

func TestMailAndText(t *testing.T) {
	raw := "From: Tanaka <t@corp.jp>\r\nSubject: Plan\r\n\r\nMoved to 3pm.\r\n> old quoted text\r\nSee https://example.com/" + strings.Repeat("x", 60) + "\r\n"
	text := Text([]byte(raw))
	if strings.Contains(text, "old quoted") || !strings.Contains(text, "<link>") || !strings.HasPrefix(text, "From: Tanaka <t@corp.jp>\nSubject: Plan\n") {
		t.Fatalf("text:\n%s", text)
	}
	f := &fake{}
	s, err := Mail(context.Background(), f, "English", text)
	if err != nil || s != (Line{Text: "Meeting moved to 3 pm."}) {
		t.Fatalf("%+v %v", s, err)
	}
	if !strings.Contains(f.got[0].Content, "English") || f.got[1].Content != text {
		t.Fatal(f.got)
	}
}

func TestCache(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	c := OpenCache(p)
	c.Put("m", "<a@x>", Line{Action: Todo, Text: "sum"})
	if s, ok := OpenCache(p).Get("m", "<a@x>"); !ok || s != (Line{Action: Todo, Text: "sum"}) {
		t.Fatal(s, ok)
	}
	// Another process (the daemon) writes: both lines survive, and c sees its line.
	other := OpenCache(p)
	time.Sleep(10 * time.Millisecond) // a new mtime
	other.Put("m", "<b@x>", Line{Text: "from the daemon"})
	if s, ok := c.Get("m", "<b@x>"); !ok || s.Text != "from the daemon" {
		t.Fatal("written by another process, not seen:", s, ok)
	}
	c.Put("m", "<c@x>", Line{Text: "c"})
	if _, ok := OpenCache(p).Get("m", "<b@x>"); !ok {
		t.Fatal("a write dropped the other process's line")
	}
	if _, ok := c.Get("other", "<a@x>"); ok {
		t.Fatal("model not part of the key")
	}
	if nth([]int64{5, 1, 4, 2}, 1) != 2 {
		t.Fatal("nth")
	}
}

func TestParseLine(t *testing.T) {
	for in, want := range map[string]Line{
		"Action: todo\nSummary: Asks you to sign the lease by Friday.":            {Todo, "Asks you to sign the lease by Friday."},
		"<think>x</think>**Action:** Archive.\n**Summary:** \"Sale ends today.\"": {Archive, "Sale ends today."},
		"action: open\nsummary: Aiko shares photos of the trip.":                  {Open, "Aiko shares photos of the trip."},
		"Just a sentence.": {"", "Just a sentence."},
	} {
		if got := parseLine(in); got != want {
			t.Errorf("%q: %+v, want %+v", in, got, want)
		}
	}
}

func TestTidy(t *testing.T) {
	got := tidy("Four mails came in.\n**Needs you:** - Review the plan (Aiko)\n- nothing\n- Review the plan (Aiko)")
	if got != "Four mails came in.\n\nNeeds you:\n- Review the plan (Aiko)" {
		t.Fatalf("%q", got)
	}
	if got := tidy("All quiet.\nNeeds you:\n- nothing"); got != "All quiet.\n\nNeeds you:\n- nothing" {
		t.Fatalf("%q", got)
	}
}
