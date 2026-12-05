package searchui

import (
	"context"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/drselump14/mailsync/internal/index"
)

func press(m *model, key string) tea.Cmd {
	var k tea.KeyMsg
	switch key {
	case "enter":
		k = tea.KeyMsg{Type: tea.KeyEnter}
	case "ctrl+s":
		k = tea.KeyMsg{Type: tea.KeyCtrlS}
	default:
		k = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
	}
	_, cmd := m.key(k)
	return cmd
}

func TestAIMode(t *testing.T) {
	invoice := index.Result{Path: "/m/1", MessageID: "<1>", Subject: "Google Cloud invoice"}
	var searched, asked []string
	var opened []index.Result
	m := &model{
		opt: Options{
			Search: func(_ context.Context, q string, _ bool) ([]index.Result, error) {
				searched = append(searched, q)
				return nil, nil
			},
			Ask: func(_ context.Context, q string) ([]string, []index.Result, int, error) {
				asked = append(asked, q)
				return []string{`account:caps "Google Cloud" invoice`}, []index.Result{invoice}, 1, nil
			},
			Open: func(_, path string, _ bool, shown []index.Result) error {
				opened = shown
				return nil
			},
		},
		newest: true, preview: map[string]previewMsg{}, width: 100, height: 30,
	}

	if cmd := press(m, "ctrl+s"); cmd != nil || !m.ai {
		t.Fatalf("ctrl-s: ai=%v", m.ai)
	}
	// Typing a question schedules no search.
	if cmd := press(m, "tagihan gcp caps"); cmd != nil {
		t.Fatalf("typing in AI mode scheduled a search")
	}
	cmd := press(m, "enter")
	if cmd == nil {
		t.Fatal("enter did not ask")
	}
	m.Update(cmd())
	if len(asked) != 1 || asked[0] != "tagihan gcp caps" {
		t.Fatalf("asked %q", asked)
	}
	if len(m.rs) != 1 || !m.inList || m.searches[0] != `account:caps "Google Cloud" invoice` {
		t.Fatalf("after answer: rs=%d inList=%v searches=%q", len(m.rs), m.inList, m.searches)
	}
	// enter on the results opens the shown list, not a new search.
	if cmd := press(m, "enter"); cmd != nil {
		cmd()
	}
	if len(opened) != 1 || opened[0].Path != "/m/1" || len(searched) != 0 {
		t.Fatalf("open: shown=%v searched=%q", opened, searched)
	}

	// Back on the line with the same question, enter goes to the results
	// without asking again.
	m.inList = false
	if cmd := press(m, "enter"); cmd != nil || len(asked) != 1 {
		t.Fatalf("same question asked again")
	}

	// ctrl-s again: live keyword search of the line.
	if cmd := press(m, "ctrl+s"); cmd == nil || m.ai {
		t.Fatalf("leaving AI mode: ai=%v", m.ai)
	}
}

func TestAIModeUnavailable(t *testing.T) {
	m := &model{preview: map[string]previewMsg{}}
	press(m, "ctrl+s")
	if m.ai || m.flash == "" {
		t.Fatalf("ai=%v flash=%q", m.ai, m.flash)
	}
}

func TestAIModeAsksCurrentLine(t *testing.T) {
	var asked []string
	m := &model{
		opt: Options{
			Search: func(context.Context, string, bool) ([]index.Result, error) { return nil, nil },
			Ask: func(_ context.Context, q string) ([]string, []index.Result, int, error) {
				asked = append(asked, q)
				return []string{"x"}, []index.Result{{Path: "/m/1"}}, 1, nil
			},
		},
		newest: true, preview: map[string]previewMsg{}, width: 100, height: 30,
	}
	m.ed.set("tagihan gcp caps")
	cmd := press(m, "ctrl+s")
	if cmd == nil {
		t.Fatal("ctrl-s with text on the line did not ask")
	}
	m.Update(cmd())
	if len(asked) != 1 || asked[0] != "tagihan gcp caps" || len(m.rs) != 1 || !m.inList {
		t.Fatalf("asked %q, rs=%d inList=%v", asked, len(m.rs), m.inList)
	}
}
