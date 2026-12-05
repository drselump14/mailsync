package main

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/drselump14/mailsync/internal/newsletter"
)

func key(s string) tea.KeyMsg {
	if s == " " {
		return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func TestNewslettersUIConfirm(t *testing.T) {
	ss := []newsletter.Sender{
		{Addr: "a@x.jp", Name: "A", Count: 3, Info: newsletter.Info{Newsletter: true, OneClick: true, URL: "https://x.jp/u"}},
		{Addr: "b@x.jp", Name: "B", Count: 2, Info: newsletter.Info{Newsletter: true}},
		{Addr: "c@x.jp", Name: "C", Count: 1, Info: newsletter.Info{Newsletter: true, URL: "https://x.jp/c"}},
	}
	m := &nlModel{ctx: context.Background(), ss: ss, marked: map[int]bool{}, result: map[int]string{}, failed: map[int]bool{}, width: 100, height: 20}
	m.Update(key(" ")) // mark A
	m.Update(key(" ")) // mark B (no link)
	m.Update(key(" ")) // mark C
	if len(m.marked) != 3 {
		t.Fatalf("marked %v", m.marked)
	}
	m.Update(key("u"))
	if len(m.confirm) != 2 || m.confirm[0] != 0 || m.confirm[1] != 2 {
		t.Fatalf("confirm %v, want rows with a link [0 2]", m.confirm)
	}
	if v := m.View(); !strings.Contains(v, "Unsubscribe from 2: A, C") {
		t.Fatalf("view lacks prompt:\n%s", v)
	}
	m.Update(key("n"))
	if m.confirm != nil || len(m.queue) != 0 {
		t.Fatal("n must cancel without unsubscribing")
	}
	m.cur = 1
	m.marked = map[int]bool{}
	m.Update(key("u"))
	if m.confirm != nil {
		t.Fatal("sender without link must not ask")
	}
}
