package searchui

import "testing"

// run feeds keys: in insert mode plain characters are typed; "<esc>",
// "<bs>" etc. are special keys.
func run(e *editor, keys ...string) {
	for _, k := range keys {
		name := k
		switch k {
		case "<esc>":
			name = "esc"
		case "<bs>":
			name = "backspace"
		case "<c-w>":
			name = "ctrl+w"
		}
		if e.normal {
			e.normalKey(name)
		} else if name == k && len([]rune(k)) == 1 {
			e.insertKey(k, []rune(k))
		} else {
			e.insertKey(name, nil)
		}
	}
}

func typed(e *editor, s string) {
	for _, r := range s {
		e.insertKey(string(r), []rune{r})
	}
}

func TestEditor(t *testing.T) {
	cases := []struct {
		name   string
		start  string
		keys   []string
		want   string
		cur    int
		normal bool
	}{
		{"esc moves back one", "google cloud", []string{"<esc>"}, "google cloud", 11, true},
		{"b D", "google cloud", []string{"<esc>", "b", "D"}, "google ", 6, true},
		{"dd", "google cloud", []string{"<esc>", "d", "d"}, "", 0, true},
		{"cc enters insert", "google cloud", []string{"<esc>", "c", "c"}, "", 0, false},
		{"0 dw", "google cloud platform", []string{"<esc>", "0", "d", "w"}, "cloud platform", 0, true},
		{"0 cw", "google cloud", []string{"<esc>", "0", "c", "w"}, " cloud", 0, false},
		{"b db", "a bb cc", []string{"<esc>", "b", "d", "b"}, "a cc", 2, true},
		{"0 x p", "abc", []string{"<esc>", "0", "x", "p"}, "bac", 1, true},
		{"A appends", "abc", []string{"<esc>", "0", "A"}, "abc", 3, false},
		{"I at start", "  abc", []string{"<esc>", "I"}, "  abc", 2, false},
		{"ctrl-w", "google cloud", []string{"<c-w>"}, "google ", 7, false},
		{"backspace", "abc", []string{"<bs>"}, "ab", 2, false},
		{"$ moves to last char", "abc", []string{"<esc>", "0", "$"}, "abc", 2, true},
		{"d$", "google cloud", []string{"<esc>", "0", "w", "d", "$"}, "google ", 6, true},
		{"S", "abc", []string{"<esc>", "S"}, "", 0, false},
	}
	for _, c := range cases {
		e := &editor{}
		typed(e, c.start)
		run(e, c.keys...)
		if e.String() != c.want || e.cur != c.cur || e.normal != c.normal {
			t.Errorf("%s: got %q cur=%d normal=%v, want %q cur=%d normal=%v",
				c.name, e.String(), e.cur, e.normal, c.want, c.cur, c.normal)
		}
	}
}

func TestEditorEffects(t *testing.T) {
	e := &editor{}
	typed(e, "x")
	e.normalKey("esc") // not reached: in insert mode esc goes through insertKey
	e.insertKey("esc", nil)
	if eff := e.normalKey("j"); eff != effDown {
		t.Fatalf("j = %v", eff)
	}
	e.normalKey("g")
	if eff := e.normalKey("g"); eff != effFirst {
		t.Fatalf("gg = %v", eff)
	}
	if eff := e.normalKey("G"); eff != effLast {
		t.Fatalf("G = %v", eff)
	}
	if eff := e.normalKey("q"); eff != effQuit {
		t.Fatalf("q = %v", eff)
	}
}
