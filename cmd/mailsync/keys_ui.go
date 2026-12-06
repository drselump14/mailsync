package main

import (
	"fmt"
	"strings"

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
	muKey      = lipgloss.NewStyle().Foreground(c("0")).Background(c("3")).Bold(true)
	muKeyLabel = lipgloss.NewStyle().Foreground(c("250")).Background(c("0"))
	muKeyGap   = lipgloss.NewStyle().Background(c("0"))
	muKeyBadge = lipgloss.NewStyle().Foreground(c("0")).Background(c("6")).Bold(true)
	muKeyOff   = lipgloss.NewStyle().Foreground(c("240")).Background(c("235"))
	muHelpHead = lipgloss.NewStyle().Foreground(c("6")).Background(c("233")).Bold(true)
	muHelpText = lipgloss.NewStyle().Foreground(c("251")).Background(c("233"))
	muHelpDim  = lipgloss.NewStyle().Foreground(c("240")).Background(c("233"))
	muHelpBox  = lipgloss.NewStyle().Foreground(c("238")).Background(c("233"))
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
			{"e", "Archive", false}, {"t", "Todo", false}, {"U", "Unsubscribe", false}, {"X", "Spam", false},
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

// footBar draws the keys as chips that fit in w, the help key last.
func (m *mailModel) footBar(w int) string {
	name, hs := m.footHints()
	var b strings.Builder
	used := 0
	if name != "" {
		s := muKeyBadge.Render(" "+name+" ") + muKeyGap.Render(" ")
		b.WriteString(s)
		used += lipgloss.Width(s)
	}
	more := muKeyGap.Render(" ") + chip("?", "Keys")
	room := w - used - lipgloss.Width(more)
	for i, h := range hs {
		s := chip(h.key, h.label)
		if i > 0 {
			s = muKeyGap.Render("  ") + s
		}
		if lipgloss.Width(s) > room {
			break
		}
		b.WriteString(s)
		room -= lipgloss.Width(s)
	}
	b.WriteString(muKeyGap.Render(strings.Repeat(" ", max(0, room))))
	b.WriteString(more)
	return ansi.Truncate(b.String(), w, "")
}

// ---- help (?) ----

type helpGroup struct {
	title string
	keys  []hint
}

func (m *mailModel) helpGroups() []helpGroup {
	it := m.selected()
	pane := m.sumOn() && m.sumFocus && !m.reading
	off := func(k string) bool { return pane || m.keyOff(k, it) != "" }
	if pane { // the summary has the keys: only its own work
		return []helpGroup{
			{"Summary (it has the keys)", []hint{{"j/k ↓/↑", "next / previous suggestion (round)", false}, {"y", "take the step suggested", false},
				{"space", "check / uncheck a suggestion", false}, {"←/→ h/l", "change a suggestion's step", false},
				{"a", "check / uncheck all", false}, {"Y", "take the checked steps (asks)", false},
				{"e / t / U / X", "archive / todo / unsubscribe / spam instead", false}, {"enter", "open the mail", false},
				{"N/P", "scroll the pane", false}, {"tab / esc", "keys back to the list", false}, {"S", "hide the summary", false},
				{"q", "quit", false}}},
			{"List keys (tab first)", []hint{{"r / R / f / n", "reply, reply all, forward, new", off("r")},
				{"m / F", "read / unread, star", off("m")}, {"/ · c · B", "search, folder, sidebar", off("/")},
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
		{"Find", []hint{{"/", "search all mail (from: subject: is:unread after:)", false}, {"c", "change folder", false},
			{"B", "folder sidebar", false}, {"u", "unread only", false}, {"esc", "back to the Inbox", false}, {"ctrl+r", "reload", false}}},
		{"Summary (Inbox)", []hint{{"tab", "keys to the summary / the list", !m.inInbox()}, {"S", "show / hide the summary", !m.inInbox()},
			{"y", "take the step suggested", !m.inInbox()}, {"space", "check / uncheck a suggestion", !m.inInbox()},
			{"←/→ h/l", "change a suggestion's step", !m.inInbox()}, {"a", "check / uncheck all", !m.inInbox()},
			{"Y", "take the checked steps (asks)", !m.inInbox()}}},
	}
}

// helpView is the keys, in groups (two columns when there is room);
// those that do nothing for the selected mail are dimmed.
func (m *mailModel) helpView() string {
	w, h := m.width, m.height
	cols := 1
	if w >= 110 {
		cols = 2
	}
	colW := (w - 4) / cols
	keyW := 12
	var blocks [][]string
	for _, g := range m.helpGroups() {
		bl := []string{muHelpHead.Render(g.title)}
		for _, k := range g.keys {
			kst, tst := muKey, muHelpText
			label := k.label
			if k.off {
				kst, tst = muKeyOff, muHelpDim
				if pane := m.sumOn() && m.sumFocus && !m.reading; pane {
					label += " · tab first"
				} else {
					label += " · not here"
				}
			}
			key := kst.Render(" " + k.key + " ")
			pad := muHelpText.Render(strings.Repeat(" ", max(1, keyW-lipgloss.Width(key))))
			bl = append(bl, key+pad+tst.Render(ansi.Truncate(label, colW-keyW-2, "…")))
		}
		blocks = append(blocks, append(bl, ""))
	}
	// lay the groups out top to bottom, column after column
	var colLines [][]string
	per := 0
	for _, b := range blocks {
		per += len(b)
	}
	per = (per + cols - 1) / cols
	cur := []string{}
	for _, b := range blocks {
		if len(cur) > 0 && len(cur)+len(b) > per+2 && len(colLines) < cols-1 {
			colLines = append(colLines, cur)
			cur = []string{}
		}
		cur = append(cur, b...)
	}
	colLines = append(colLines, cur)
	rows := 0
	for _, c := range colLines {
		rows = max(rows, len(c))
	}
	title := " Keys "
	if it := m.selected(); it != nil {
		if k := m.itemKind(it); k != kindOther && k != kindInbox {
			title += "· in " + k + " "
		}
	}
	var out []string
	top := muHelpBox.Render("┌─") + muHelpHead.Render(title) + muHelpBox.Render(strings.Repeat("─", max(0, w-4-lipgloss.Width(title)))+"┐")
	out = append(out, top)
	for r := 0; r < rows && len(out) < h-2; r++ {
		line := ""
		for ci, c := range colLines {
			cell := ""
			if r < len(c) {
				cell = c[r]
			}
			cell = ansi.Truncate(cell, colW-1, "")
			if ci < len(colLines)-1 {
				cell += muHelpText.Render(strings.Repeat(" ", max(0, colW-lipgloss.Width(cell))))
			}
			line += cell
		}
		line = ansi.Truncate(line, w-4, "")
		out = append(out, muHelpBox.Render("│ ")+line+muHelpText.Render(strings.Repeat(" ", max(0, w-4-lipgloss.Width(line))))+muHelpBox.Render(" │"))
	}
	for len(out) < h-1 {
		out = append(out, muHelpBox.Render("│")+muHelpText.Render(strings.Repeat(" ", max(0, w-2)))+muHelpBox.Render("│"))
	}
	out = append(out, muHelpBox.Render("└"+strings.Repeat("─", max(0, w-2))+"┘"))
	hint := fmt.Sprintf(" any key closes · %s ", "dimmed: does nothing for the selected mail")
	out[len(out)-1] = muHelpBox.Render("└─") + muHelpDim.Render(hint) + muHelpBox.Render(strings.Repeat("─", max(0, w-4-lipgloss.Width(hint)))+"┘")
	return strings.Join(out, "\n")
}
