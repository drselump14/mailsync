package searchui

import "unicode"

// editor is a one-line text field with vim-style modes.
type editor struct {
	text    []rune
	cur     int // cursor position (0..len(text))
	normal  bool
	pending string // operator awaiting a motion: "d", "c", "g"
	reg     []rune // last deleted text (for p/P)
}

// effect of a key on the surroundings of the editor.
type effect int

const (
	effNone    effect = iota
	effDown           // j
	effUp             // k
	effFirst          // gg
	effLast           // G
	effQuit           // q / esc in normal mode
	effUnknown        // key not handled by the editor
)

func (e *editor) String() string { return string(e.text) }

func (e *editor) set(s string) {
	e.text = []rune(s)
	e.cur = len(e.text)
}

func (e *editor) clamp() {
	hi := len(e.text)
	if e.normal && hi > 0 {
		hi-- // normal mode: cursor sits on a character
	}
	e.cur = min(max(0, e.cur), hi)
}

func isWord(r rune) bool { return !unicode.IsSpace(r) }

// motion positions (vim-like, with "word" = run of non-space).
func (e *editor) nextWord(p int) int {
	n := len(e.text)
	for p < n && isWord(e.text[p]) {
		p++
	}
	for p < n && !isWord(e.text[p]) {
		p++
	}
	return p
}

func (e *editor) prevWord(p int) int {
	for p > 0 && !isWord(e.text[p-1]) {
		p--
	}
	for p > 0 && isWord(e.text[p-1]) {
		p--
	}
	return p
}

func (e *editor) wordEnd(p int) int {
	n := len(e.text)
	if p < n {
		p++
	}
	for p < n && !isWord(e.text[p]) {
		p++
	}
	for p < n-1 && isWord(e.text[p+1]) {
		p++
	}
	return min(p, max(n-1, 0))
}

func (e *editor) firstNonBlank() int {
	p := 0
	for p < len(e.text) && unicode.IsSpace(e.text[p]) {
		p++
	}
	return p
}

// del removes [a,b) into the register.
func (e *editor) del(a, b int) {
	a, b = max(0, min(a, b)), min(len(e.text), max(a, b))
	if a >= b {
		return
	}
	e.reg = append([]rune(nil), e.text[a:b]...)
	e.text = append(e.text[:a:a], e.text[b:]...)
	e.cur = a
}

func (e *editor) insertRunes(rs []rune) {
	t := make([]rune, 0, len(e.text)+len(rs))
	t = append(t, e.text[:e.cur]...)
	t = append(t, rs...)
	t = append(t, e.text[e.cur:]...)
	e.text = t
	e.cur += len(rs)
}

func (e *editor) toInsert() { e.normal, e.pending = false, "" }

func (e *editor) toNormal() {
	e.normal, e.pending = true, ""
	if e.cur > 0 {
		e.cur-- // like vim: leaving insert moves back one
	}
	e.clamp()
}

// insertKey handles a key in insert mode. key is a bubbletea key string
// ("a", "backspace", "ctrl+w", ...) and runes the typed text.
func (e *editor) insertKey(key string, runes []rune) effect {
	switch key {
	case "esc":
		e.toNormal()
	case "backspace", "ctrl+h":
		if e.cur > 0 {
			e.text = append(e.text[:e.cur-1:e.cur-1], e.text[e.cur:]...)
			e.cur--
		}
	case "delete", "ctrl+d":
		if e.cur < len(e.text) {
			e.text = append(e.text[:e.cur:e.cur], e.text[e.cur+1:]...)
		}
	case "ctrl+w", "alt+backspace":
		e.del(e.prevWord(e.cur), e.cur)
	case "ctrl+u":
		e.del(0, e.cur)
	case "ctrl+k":
		e.del(e.cur, len(e.text))
	case "left", "ctrl+b":
		e.cur = max(0, e.cur-1)
	case "right", "ctrl+f":
		e.cur = min(len(e.text), e.cur+1)
	case "home", "ctrl+a":
		e.cur = 0
	case "end", "ctrl+e":
		e.cur = len(e.text)
	case "alt+b":
		e.cur = e.prevWord(e.cur)
	case "alt+f":
		e.cur = e.nextWord(e.cur)
	case "down", "ctrl+n", "ctrl+j":
		return effDown
	case "up", "ctrl+p":
		return effUp
	default:
		if len(runes) == 0 {
			return effUnknown
		}
		e.insertRunes(runes)
	}
	return effNone
}

// normalKey handles a key in normal mode.
func (e *editor) normalKey(key string) effect {
	defer e.clamp()
	if op := e.pending; op != "" {
		e.pending = ""
		if op == "g" {
			if key == "g" {
				return effFirst
			}
			return effNone
		}
		// operator + motion
		var a, b int
		switch key {
		case op: // dd / cc: whole line
			a, b = 0, len(e.text)
		case "w":
			a, b = e.cur, e.nextWord(e.cur)
			if op == "c" { // cw behaves like ce
				b = e.wordEnd(e.cur) + 1
			}
		case "e":
			a, b = e.cur, e.wordEnd(e.cur)+1
		case "b":
			a, b = e.prevWord(e.cur), e.cur
		case "$":
			a, b = e.cur, len(e.text)
		case "0", "^":
			a, b = 0, e.cur
		case "h":
			a, b = e.cur-1, e.cur
		case "l":
			a, b = e.cur, e.cur+1
		default:
			return effNone
		}
		e.del(a, b)
		if op == "c" {
			e.toInsert()
		}
		return effNone
	}
	switch key {
	case "esc", "q":
		return effQuit
	case "h", "left":
		e.cur--
	case "l", "right":
		e.cur++
	case "w":
		e.cur = e.nextWord(e.cur)
	case "b":
		e.cur = e.prevWord(e.cur)
	case "e":
		e.cur = e.wordEnd(e.cur)
	case "0", "home":
		e.cur = 0
	case "^":
		e.cur = e.firstNonBlank()
	case "$", "end":
		e.cur = len(e.text)
	case "x", "delete":
		e.del(e.cur, e.cur+1)
	case "X":
		e.del(e.cur-1, e.cur)
	case "D":
		e.del(e.cur, len(e.text))
	case "C":
		e.del(e.cur, len(e.text))
		e.toInsert()
	case "s":
		e.del(e.cur, e.cur+1)
		e.toInsert()
	case "S":
		e.del(0, len(e.text))
		e.toInsert()
	case "p":
		if len(e.reg) > 0 {
			e.cur = min(e.cur+1, len(e.text))
			e.insertRunes(e.reg)
			e.cur--
		}
	case "P":
		if len(e.reg) > 0 {
			e.insertRunes(e.reg)
			e.cur--
		}
	case "i":
		e.toInsert()
	case "a":
		e.toInsert()
		e.cur = min(e.cur+1, len(e.text))
		return effNone
	case "A":
		e.toInsert()
		e.cur = len(e.text)
		return effNone
	case "I":
		e.toInsert()
		e.cur = e.firstNonBlank()
	case "d", "c", "g":
		e.pending = key
	case "j", "down", "ctrl+n":
		return effDown
	case "k", "up", "ctrl+p":
		return effUp
	case "G":
		return effLast
	default:
		return effUnknown
	}
	return effNone
}
