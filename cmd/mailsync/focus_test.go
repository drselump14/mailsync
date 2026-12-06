package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

func TestFocusBg(t *testing.T) {
	lipgloss.SetColorProfile(termenv.ANSI256)
	defer lipgloss.SetColorProfile(termenv.Ascii)
	for _, st := range []lipgloss.Style{muBase, muUnread, muRead, muSumTodo} {
		if out := focusBg(st.Render("x")); strings.Contains(out, ";233") || !strings.Contains(out, "48;5;236") {
			t.Errorf("%q", out)
		}
	}
	if out := focusBg(muSel.Render("x")); strings.Contains(out, "236") {
		t.Errorf("the cursor keeps its background: %q", out)
	}
}
