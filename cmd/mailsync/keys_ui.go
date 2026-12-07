package main

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/drselump14/mailsync/internal/utf7"
)

// Folder kinds, for which keys make sense on a mail.
const (
	kindInbox   = "inbox"
	kindSent    = "sent"
	kindDrafts  = "drafts"
	kindTrash   = "trash"
	kindSpam    = "spam"
	kindAll     = "all mail"
	kindStarred = "starred"
	kindOther   = ""
)

// folderNames maps folder names (lower case, [Gmail] prefix dropped;
// Gmail's Japanese ones as the server spells them) to their kind.
var folderNames = func() map[string]string {
	m := map[string]string{
		"inbox": kindInbox,
		"sent":  kindSent, "sent mail": kindSent, "sent messages": kindSent, "sent items": kindSent,
		"drafts": kindDrafts, "draft": kindDrafts,
		"trash": kindTrash, "deleted messages": kindTrash, "deleted items": kindTrash, "bin": kindTrash,
		"spam": kindSpam, "junk": kindSpam, "junk e-mail": kindSpam, "junk email": kindSpam,
		"all mail": kindAll, "all": kindAll, "archive": kindAll,
		"starred": kindStarred, "flagged": kindStarred,
	}
	for name, k := range map[string]string{
		"送信済みメール": kindSent, "下書き": kindDrafts, "ゴミ箱": kindTrash,
		"迷惑メール": kindSpam, "すべてのメール": kindAll, "スター付き": kindStarred,
	} {
		m[strings.ToLower(utf7.Encode(name))] = k
	}
	return m
}()

// folderKind is the kind of a folder by its (local or server) name.
func folderKind(f string) string {
	n := strings.ToLower(f)
	for _, p := range []string{"[gmail]/", "[gmail].", "[google mail]/", "[google mail]."} {
		n = strings.TrimPrefix(n, p)
	}
	return folderNames[n]
}

// itemKind is the kind of folder a list item is in (the live Inbox, or
// a search hit's folder).
func (m *mailModel) itemKind(it *mailItem) string {
	if it == nil {
		return kindOther
	}
	if it.folder == "" {
		if m.query == "" {
			return kindInbox
		}
		return folderKind(m.queryTitle)
	}
	return folderKind(it.folder)
}

// keyOff says why a key does nothing for the selected mail ("" when it
// does something): unsubscribe, spam and the sender keys are for mail
// sent to you, todo for mail to follow up, archive for Inbox mail.
func (m *mailModel) keyOff(k string, it *mailItem) string {
	if it == nil {
		return ""
	}
	kind := m.itemKind(it)
	in := func(ks ...string) bool {
		for _, x := range ks {
			if kind == x {
				return true
			}
		}
		return false
	}
	where := map[string]string{kindSent: "Sent", kindDrafts: "Drafts", kindTrash: "Trash", kindSpam: "Spam"}[kind]
	switch k {
	case "U":
		if in(kindSent, kindDrafts) {
			return "unsubscribe is for mail sent to you, not " + where
		}
	case "X":
		if in(kindSent, kindDrafts) {
			return "spam is for mail sent to you, not " + where
		}
		if in(kindSpam) {
			return "already in Spam"
		}
	case "i", "b":
		if in(kindSent, kindDrafts) {
			return "the sender of mail in " + where + " is you"
		}
	case "t":
		if in(kindDrafts, kindTrash, kindSpam) {
			return "todo is for mail to follow up, not " + where
		}
	case "e":
		if !m.canArchive(it) {
			return "e archives Inbox mail; this one is not in the Inbox"
		}
	}
	return ""
}

// ---- footer: the keys as chips ----

type hint struct {
	key, label string
	off        bool // shown in the help only, dimmed
}

var (
	muKey        = lipgloss.NewStyle().Foreground(c("0")).Background(c("3")).Bold(true)
	muKeyLabel   = lipgloss.NewStyle().Foreground(c("250")).Background(c("0"))
	muKeyGap     = lipgloss.NewStyle().Background(c("0"))
	muKeyBadge   = lipgloss.NewStyle().Foreground(c("0")).Background(c("6")).Bold(true)
	muKeyOff     = lipgloss.NewStyle().Foreground(c("240")).Background(c("235"))
	muHelpHead   = lipgloss.NewStyle().Foreground(c("6")).Background(c("233")).Bold(true)
	muHelpText   = lipgloss.NewStyle().Foreground(c("251")).Background(c("233"))
	muHelpDim    = lipgloss.NewStyle().Foreground(c("240")).Background(c("233"))
	muHelpBox    = lipgloss.NewStyle().Foreground(c("238")).Background(c("233"))
	muHelpSel    = lipgloss.NewStyle().Foreground(c("231")).Background(c("24")).Bold(true)
	muHelpPrompt = lipgloss.NewStyle().Foreground(c("12")).Background(c("233")).Bold(true)
	muHelpCursor = lipgloss.NewStyle().Background(c("250"))
)

func chip(k, label string) string {
	return muKey.Render(" "+k+" ") + muKeyLabel.Render(" "+label)
}

// footHints is the panel's name and its keys, most used first, those
// that do nothing for the selected mail left out.
func (m *mailModel) footHints() (string, []hint) {
	it := m.selected()
	keep := func(hs []hint) []hint {
		out := hs[:0]
		for _, h := range hs {
			if m.keyOff(h.key, it) == "" {
				out = append(out, h)
			}
		}
		return out
	}
	switch {
	case m.sideFocus:
		return "FOLDERS", []hint{{"j/k", "Move", false}, {"enter", "Open", false}, {"tab", "List", false}, {"B", "Hide", false}}
	case m.attMode:
		return "ATTACHMENTS", []hint{{"j/k", "Move", false}, {"enter", "Open", false}, {"s", "Save to ~/Downloads", false}, {"v", "Back", false}}
	case m.reading:
		hs := []hint{{"q", "Close", false}}
		if m.sumSide() {
			hs = append(hs, hint{"y", "Accept", false})
		}
		hs = append(hs, []hint{{"j/k", "Next/prev", false}, {"N/P", "Page", false}, {"r", "Reply", false}, {"R", "Reply all", false},
			{"f", "Forward", false}, {"e", "Archive", false}, {"m", "Unread", false}, {"t", "Todo", false}, {"F", "Star", false},
			{"v", "Attachments", false}, {"h", "Rendered/text", false}, {"I", "Images", false}, {"o", "Browser", false},
			{"U", "Unsubscribe", false}, {"X", "Spam", false}, {"J/K", "Line", false}}...)
		return "MAIL", keep(hs)
	case m.sumOn() && m.sumFocus:
		return "SUMMARY", keep([]hint{{"y", "Take", false}, {"space", "Check", false}, {"←/→", "Change", false}, {"Y", "Take checked", false},
			{"a", "All", false}, {"j/k", "Move", false}, {"enter", "Open", false},
			{"e", "Step: archive", false}, {"t", "Step: todo", false}, {"o", "Step: open", false}, {"U", "Step: unsubscribe", false}, {"X", "Step: spam", false},
			{"N/P", "Scroll", false}, {"tab", "List", false}, {"S", "Hide", false}, {"q", "Quit", false}})
	}
	hs := []hint{{"enter", "Open", false}, {"e", "Archive", false}, {"m", "Read", false}, {"t", "Todo", false}, {"F", "Star", false},
		{"r", "Reply", false}, {"R", "Reply all", false}, {"f", "Forward", false}, {"n", "New", false}, {"/", "Search", false},
		{"c", "Folder", false}}
	if m.inInbox() {
		hs = append(hs, hint{"tab", "Summary", false})
	}
	hs = append(hs, []hint{{"U", "Unsubscribe", false}, {"X", "Spam", false}, {"i/b", "Sender", false}, {"A", "Bulk read", false},
		{"u", "Unread only", false}, {"B", "Sidebar", false}, {"M", "neomutt", false}, {"q", "Quit", false}}...)
	for i := range hs { // i/b: one chip, one rule
		if hs[i].key == "i/b" && m.keyOff("i", it) != "" {
			hs[i].off = true
		}
	}
	out := keep(hs)
	name := "LIST"
	if !m.sumOn() {
		name = ""
	}
	n := out[:0]
	for _, h := range out {
		if !h.off {
			n = append(n, h)
		}
	}
	return name, n
}

// footBar is the panel's name and the help key: the keys themselves are
// in the help (?), searchable.
func (m *mailModel) footBar(w int) string {
	name, _ := m.footHints()
	left := ""
	if name != "" {
		left = muKeyBadge.Render(" "+name+" ") + muKeyGap.Render(" ")
	}
	more := chip("?", "Keys")
	gap := muKeyGap.Render(strings.Repeat(" ", max(0, w-lipgloss.Width(left)-lipgloss.Width(more))))
	return ansi.Truncate(left+gap+more, w, "")
}

// ---- help (?) ----

type helpGroup struct {
	title string
	keys  []hint
}

func (m *mailModel) helpGroups() []helpGroup {
	gs := m.keyGroups()
	switch name, hs := m.footHints(); name {
	case "FOLDERS", "ATTACHMENTS", "MAIL": // what the panel in front takes
		gs = append([]helpGroup{{"Here (" + strings.ToLower(name) + ")", hs}}, gs...)
	}
	return gs
}

func (m *mailModel) keyGroups() []helpGroup {
	it := m.selected()
	pane := m.sumOn() && m.sumFocus && !m.reading
	off := func(k string) bool { return pane || m.keyOff(k, it) != "" }
	if pane { // the summary has the keys: only its own work
		return []helpGroup{
			{"Summary (it has the keys)", []hint{{"j/k ↓/↑", "next / previous suggestion (round)", false}, {"y", "take the step suggested", false},
				{"space", "check / uncheck a suggestion", false}, {"←/→ h/l", "change a suggestion's step", false},
				{"a", "check / uncheck all", false}, {"Y", "take the checked steps (asks)", false},
				{"e / t / o / U / X", "set the step: archive / todo / open / unsubscribe / spam (the mail untouched until y / Y)", false}, {"enter", "open the mail", false},
				{"N/P", "scroll the pane", false}, {"tab / esc", "keys back to the list", false}, {"S", "hide the summary", false},
				{"q", "quit", false}}},
			{"List keys (tab first)", []hint{{"r / R / f / n", "reply, reply all, forward, new", off("r")},
				{"m / F", "read / unread, star", off("m")}, {"/ \\ · c · B", "search here/all, folder, sidebar", off("/")},
				{"v · h · o · M", "attachments, HTML, browser, neomutt", off("v")}, {"i / b · A · u", "sender, bulk read, unread only", off("i")}}},
		}
	}
	return []helpGroup{
		{"Move", []hint{{"j/k ↓/↑", "next / previous mail", false}, {"g/G", "first / last", false},
			{"ctrl+d/u", "half a page", false}, {"enter", "open the mail on the right", false},
			{"N/P · J/K", "page / line through the open mail", false}, {"q", "close the mail · quit", false}}},
		{"Mail", []hint{{"e", "archive (Inbox mail)", off("e")}, {"m", "read / unread", false},
			{"t", "todo: star + Todoist task; on one: done", off("t")}, {"F", "star / unstar, only that", false},
			{"U", "unsubscribe (asks)", off("U")}, {"X", "spam: to the spam folder (asks)", off("X")},
			{"i / b", "sender always important / bulk", off("i")}, {"A", "mark bulk (or a folder's) unread mail read", false}}},
		{"Write", []hint{{"n", "new mail", false}, {"r / R", "reply / reply to all", false}, {"f", "forward", false}}},
		{"Look", []hint{{"v", "attachments", false}, {"h", "HTML rendered / as text", false}, {"I", "remote images on/off", false},
			{"o", "open in the browser", false}, {"M", "open in neomutt", false}}},
		{"Find", []hint{{"/", "search this folder (live, preview, ctrl-s: AI)", false}, {"\\", "search all mail", false}, {"c", "change folder", false},
			{"B", "folder sidebar", false}, {"u", "unread only", false}, {"esc", "back to the Inbox", false}, {"ctrl+r", "reload", false}}},
		{"Summary (Inbox)", []hint{{"tab", "keys to the summary / the list", !m.inInbox()}, {"S", "show / hide the summary", !m.inInbox()},
			{"y", "take the step suggested", !m.inInbox()}, {"space", "check / uncheck a suggestion", !m.inInbox()},
			{"←/→ h/l", "change a suggestion's step", !m.inInbox()},
			{"e t o U X", "in the summary: set the step (y / Y take it)", !m.inInbox()}, {"a", "check / uncheck all", !m.inInbox()},
			{"Y", "take the checked steps (asks)", !m.inInbox()}}},
	}
}

// helpRow is one line of the help: a group's title or a key.
type helpRow struct {
	head string
	h    hint
}

// helpRows lists the keys matching the help's search: every word typed
// is in the key, its description or its group's title.
func (m *mailModel) helpRows() (rows []helpRow, keys []int) {
	words := strings.Fields(strings.ToLower(string(m.helpQuery)))
	for _, g := range m.helpGroups() {
		head := false
		for _, k := range g.keys {
			text := strings.ToLower(g.title + " " + k.key + " " + k.label)
			ok := true
			for _, w := range words {
				if !strings.Contains(text, w) {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
			if !head {
				rows = append(rows, helpRow{head: g.title})
				head = true
			}
			keys = append(keys, len(rows))
			rows = append(rows, helpRow{h: k})
		}
	}
	return rows, keys
}

// runKey is the key a help line stands for, when it is one key ("" for
// lines like "j/k" or "r / R" that name several).
func runKey(k string) string {
	if strings.ContainsAny(k, " ·") || (k != "/" && strings.Contains(k, "/")) {
		return ""
	}
	return k
}

// helpKey is the help's keys: type to search, ↑/↓ choose, enter runs the
// key chosen, esc clears the search, then closes.
func (m *mailModel) helpKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	_, keys := m.helpRows()
	switch msg.Type {
	case tea.KeyCtrlC:
		return m, tea.Quit
	case tea.KeyEsc:
		if len(m.helpQuery) > 0 {
			m.helpQuery, m.helpSel = nil, 0
			return m, nil
		}
		m.helpOn = false
	case tea.KeyEnter:
		m.helpOn = false
		if m.helpSel < len(keys) {
			rows, _ := m.helpRows()
			if k := runKey(rows[keys[m.helpSel]].h.key); k != "" {
				m.helpQuery, m.helpSel = nil, 0
				return m.key(k)
			}
		}
	case tea.KeyUp, tea.KeyCtrlP, tea.KeyCtrlK:
		if m.helpSel > 0 {
			m.helpSel--
		}
	case tea.KeyDown, tea.KeyCtrlN, tea.KeyCtrlJ, tea.KeyTab:
		if m.helpSel < len(keys)-1 {
			m.helpSel++
		}
	case tea.KeyBackspace:
		if len(m.helpQuery) > 0 {
			m.helpQuery = m.helpQuery[:len(m.helpQuery)-1]
			m.helpSel = 0
		}
	case tea.KeyCtrlU:
		m.helpQuery, m.helpSel = nil, 0
	case tea.KeySpace:
		m.helpQuery = append(m.helpQuery, ' ')
		m.helpSel = 0
	case tea.KeyRunes:
		if string(msg.Runes) == "?" && len(m.helpQuery) == 0 {
			m.helpOn = false // ? again closes
			return m, nil
		}
		m.helpQuery = append(m.helpQuery, msg.Runes...)
		m.helpSel = 0
	}
	if !m.helpOn {
		m.helpQuery, m.helpSel = nil, 0
	}
	return m, nil
}

// helpModal is the keys in a box over the screen: a search line, then the
// keys matching it in their groups; those that do nothing for the
// selected mail dimmed.
func (m *mailModel) helpModal() []string {
	w := min(m.width-4, 78)
	inner := w - 4
	keyW := 14
	rows, keys := m.helpRows()
	sel := -1
	if m.helpSel < len(keys) {
		sel = keys[m.helpSel]
	}
	pane := m.sumOn() && m.sumFocus && !m.reading
	var body []string
	selLine := 0
	for i, r := range rows {
		if r.head != "" {
			if len(body) > 0 {
				body = append(body, muHelpText.Render(strings.Repeat(" ", inner)))
			}
			body = append(body, muHelpHead.Render(ansi.Truncate(r.head, inner, "…"))+muHelpText.Render(strings.Repeat(" ", max(0, inner-lipgloss.Width(r.head)))))
			continue
		}
		k := r.h
		kst, tst := muKey, muHelpText
		label := k.label
		if k.off {
			kst, tst = muKeyOff, muHelpDim
			if pane {
				label += " · tab first"
			} else {
				label += " · not here"
			}
		}
		mark := muHelpText.Render("  ")
		if i == sel {
			tst = muHelpSel
			mark = muHelpSel.Render("▌ ")
			selLine = len(body)
		}
		key := kst.Render(" " + k.key + " ")
		pad := tst.Render(strings.Repeat(" ", max(1, keyW-lipgloss.Width(key))))
		text := ansi.Truncate(label, inner-keyW-2, "…")
		line := mark + key + pad + tst.Render(text)
		body = append(body, line+tst.Render(strings.Repeat(" ", max(0, inner-lipgloss.Width(line)))))
	}
	if len(rows) == 0 {
		body = append(body, muHelpDim.Render(ansi.Truncate("no key matches", inner, "")+strings.Repeat(" ", max(0, inner-14))))
	}
	// the box: as tall as the keys, at most the screen less a margin
	room := max(3, m.height-6)
	top := 0
	if len(body) > room {
		top = min(max(0, selLine-room/2), len(body)-room)
		body = body[top : top+room]
	}
	title := " Keys "
	if it := m.selected(); it != nil {
		if k := m.itemKind(it); k != kindOther && k != kindInbox {
			title += "· in " + k + " "
		}
	}
	line := func(s string) string {
		return muHelpBox.Render("│ ") + ansi.Truncate(s, inner, "") + muHelpText.Render(strings.Repeat(" ", max(0, inner-lipgloss.Width(s)))) + muHelpBox.Render(" │")
	}
	out := []string{muHelpBox.Render("┌─") + muHelpHead.Render(title) + muHelpBox.Render(strings.Repeat("─", max(0, w-3-lipgloss.Width(title)))+"┐")}
	q := muHelpPrompt.Render("› ") + muHelpText.Render(string(m.helpQuery)) + muHelpCursor.Render(" ")
	if len(m.helpQuery) == 0 {
		q = muHelpPrompt.Render("› ") + muHelpCursor.Render(" ") + muHelpDim.Render(" search the keys: archive, reply, summary…")
	}
	out = append(out, line(q), line(muHelpBox.Render(strings.Repeat("─", inner))))
	for _, b := range body {
		out = append(out, line(b))
	}
	hint := " ↑/↓ choose · enter runs it · esc closes "
	if len(m.helpQuery) > 0 {
		hint = " ↑/↓ choose · enter runs it · esc clears "
	}
	out = append(out, muHelpBox.Render("└─")+muHelpDim.Render(hint)+muHelpBox.Render(strings.Repeat("─", max(0, w-3-lipgloss.Width(hint)))+"┘"))
	return out
}

// overlay draws box over the middle of the screen s.
func overlay(s string, box []string, w, h int) string {
	lines := strings.Split(s, "\n")
	for len(lines) < h {
		lines = append(lines, "")
	}
	bw := 0
	for _, b := range box {
		bw = max(bw, lipgloss.Width(b))
	}
	x, y := max(0, (w-bw)/2), max(0, (h-len(box))/2)
	for i, b := range box {
		if y+i >= len(lines) {
			break
		}
		l := lines[y+i]
		left := ansi.Truncate(l, x, "")
		left += strings.Repeat(" ", max(0, x-lipgloss.Width(left)))
		right := ansi.TruncateLeft(l, x+bw, "")
		lines[y+i] = left + "\x1b[0m" + b + "\x1b[0m" + right
	}
	return strings.Join(lines, "\n")
}
