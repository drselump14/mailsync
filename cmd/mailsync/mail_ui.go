package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/drselump14/mailsync/internal/archive"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/ctl"
	"github.com/drselump14/mailsync/internal/inbox"
	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/msginfo"
	"github.com/drselump14/mailsync/internal/newsletter"
	"github.com/drselump14/mailsync/internal/views"
)

const mailHelp = `usage: mailsync mail [-u]

Inbox reader: every account's INBOX in one list, important mail on top
(see mailsync triage), with the selected message shown on the right.

  j/k ↓/↑     move             N/P  page the message down/up
  g/G         first/last       J/K  scroll the message by a line
  enter       open in neomutt  e    archive
  m           read/unread      A    mark all unread bulk mail read
  i / b       sender always important / always bulk (again: automatic)
  u           unread only      r    reload       q  quit

A message shown for 2 seconds is marked read.
`

// readAfter is how long a message stays selected before it is marked read.
var readAfter = 2 * time.Second

var (
	muSel    = lipgloss.NewStyle().Background(lipgloss.Color("24"))
	muUnread = lipgloss.NewStyle().Foreground(lipgloss.Color("11")).Bold(true)
	muImp    = lipgloss.NewStyle().Foreground(lipgloss.Color("10")).Bold(true)
	muDim    = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	muHead   = lipgloss.NewStyle().Bold(true)
	muKey    = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	muErr    = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	muFlash  = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
)

// mailCmd: mailsync mail [-u]
func mailCmd(cfgPath string, args []string) error {
	fs := flag.NewFlagSet("mail", flag.ContinueOnError)
	unread := fs.Bool("u", false, "start with unread mail only")
	fs.Usage = func() { fmt.Fprint(os.Stderr, mailHelp+"\nflags:\n"); fs.PrintDefaults() }
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	m := newMailModel(cfg)
	m.unreadOnly = *unread
	m.reload()
	_, err = tea.NewProgram(m, tea.WithAltScreen()).Run()
	return err
}

type mailItem struct {
	inbox.Message
	acct *config.Account
	cat  newsletter.Category
	why  string
	addr string
}

type classified struct {
	cat       newsletter.Category
	why, addr string
}

type mailModel struct {
	cfg         *config.Config
	sendersPath string
	senders     newsletter.Senders
	cls         map[string]classified // by file path
	all, items  []mailItem
	unreadOnly  bool
	cur, top    int
	scroll      int
	preview     map[string][]string // rendered preview lines, by path
	previewW    int
	sig         string
	flash       string
	flashErr    bool
	width       int
	height      int
	// tests: no daemon, no neomutt
	syncFn func(acct, folder string)
}

func newMailModel(cfg *config.Config) *mailModel {
	m := &mailModel{cfg: cfg, sendersPath: sendersFile(cfg), cls: map[string]classified{},
		preview: map[string][]string{}, width: 120, height: 30}
	m.syncFn = func(acct, folder string) {
		ctl.Call(cfg.General.Socket, ctl.Request{Cmd: "sync", Target: acct + "/" + folder}, 3*time.Second)
	}
	return m
}

type (
	mailTick    struct{}
	mailReadMsg struct{ path string }
	mailBackMsg struct{ err error }
)

func (m *mailModel) Init() tea.Cmd { return tea.Batch(mailTicker(), m.readLater()) }

func mailTicker() tea.Cmd {
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg { return mailTick{} })
}

// signature changes when an INBOX or the sender overrides change.
func (m *mailModel) signature() string {
	var b strings.Builder
	for i := range m.cfg.Accounts {
		dir := inbox.Dir(m.cfg, &m.cfg.Accounts[i])
		for _, sub := range []string{"new", "cur"} {
			if fi, err := os.Stat(filepath.Join(dir, sub)); err == nil {
				fmt.Fprintf(&b, "%d;", fi.ModTime().UnixNano())
			}
		}
	}
	if fi, err := os.Stat(m.sendersPath); err == nil {
		fmt.Fprintf(&b, "s%d", fi.ModTime().UnixNano())
	}
	return b.String()
}

// reload rescans the INBOXes, keeping the selection on the same message.
func (m *mailModel) reload() {
	m.sig = m.signature()
	if s, err := newsletter.LoadSenders(m.sendersPath); err == nil {
		m.senders = s
	}
	accts := map[string]*config.Account{}
	for i := range m.cfg.Accounts {
		accts[m.cfg.Accounts[i].Name] = &m.cfg.Accounts[i]
	}
	seen := map[string]bool{}
	m.all = m.all[:0]
	for _, msg := range inbox.Messages(m.cfg) {
		c, ok := m.cls[msg.Path]
		if !ok {
			data, err := os.ReadFile(msg.Path)
			if err != nil {
				continue
			}
			c.cat, c.why = newsletter.Classify(data, m.senders)
			c.addr = msginfo.ParseAll(data).Addr
			m.cls[msg.Path] = c
		}
		seen[msg.Path] = true
		m.all = append(m.all, mailItem{Message: msg, acct: accts[msg.Account], cat: c.cat, why: c.why, addr: c.addr})
	}
	for p := range m.cls {
		if !seen[p] {
			delete(m.cls, p)
		}
	}
	for p := range m.preview {
		if !seen[p] {
			delete(m.preview, p)
		}
	}
	// Important first, newest first within each group.
	sort.SliceStable(m.all, func(i, j int) bool {
		return m.all[i].cat == newsletter.Important && m.all[j].cat != newsletter.Important
	})
	m.filter()
}

func (m *mailModel) selected() *mailItem {
	if m.cur < 0 || m.cur >= len(m.items) {
		return nil
	}
	return &m.items[m.cur]
}

// filter rebuilds the visible list, keeping the selected message.
func (m *mailModel) filter() {
	keep := ""
	if s := m.selected(); s != nil {
		keep = s.ID + "\x00" + s.Account
	}
	m.items = m.items[:0]
	for _, it := range m.all {
		if !m.unreadOnly || it.Unread || it.ID+"\x00"+it.Account == keep {
			m.items = append(m.items, it)
		}
	}
	cur := min(m.cur, len(m.items)-1)
	for i, it := range m.items {
		if it.ID+"\x00"+it.Account == keep {
			cur = i
			break
		}
	}
	m.cur = max(cur, 0)
	m.move(0)
}

func (m *mailModel) listHeight() int { return max(3, m.height-2) }
func (m *mailModel) listWidth() int  { return max(10, min(max(40, m.width*2/5), m.width-20)) }
func (m *mailModel) previewWidth() int {
	return max(10, m.width-m.listWidth()-3)
}

func (m *mailModel) move(d int) {
	old := m.cur
	m.cur = min(max(0, m.cur+d), len(m.items)-1)
	m.cur = max(m.cur, 0)
	if m.cur != old {
		m.scroll = 0
	}
	if m.cur < m.top {
		m.top = m.cur
	} else if m.cur >= m.top+m.listHeight() {
		m.top = m.cur - m.listHeight() + 1
	}
	m.top = max(0, min(m.top, len(m.items)-m.listHeight()))
}

// readLater marks the selected message read if it is still selected
// after readAfter.
func (m *mailModel) readLater() tea.Cmd {
	s := m.selected()
	if s == nil || !s.Unread {
		return nil
	}
	p := s.Path
	return tea.Tick(readAfter, func(time.Time) tea.Msg { return mailReadMsg{p} })
}

// setRead sets or clears the seen flag of item i and pushes it.
func (m *mailModel) setRead(it *mailItem, read bool) error {
	if it.Unread == !read {
		return nil
	}
	flags := maildir.FlagsOf(filepath.Base(it.Path))
	if read {
		flags += "S"
	} else {
		flags = strings.ReplaceAll(flags, "S", "")
	}
	np, err := maildir.RenameFlags(it.Path, maildir.NormFlags(flags))
	if err != nil {
		return err
	}
	if c, ok := m.cls[it.Path]; ok {
		delete(m.cls, it.Path)
		m.cls[np] = c
	}
	if lines, ok := m.preview[it.Path]; ok {
		delete(m.preview, it.Path)
		m.preview[np] = lines
	}
	it.Path, it.Unread = np, !read
	for i := range m.all {
		if m.all[i].ID == it.ID && m.all[i].Account == it.Account {
			m.all[i].Path, m.all[i].Unread = np, !read
		}
	}
	return nil
}

func (m *mailModel) push(accts map[string]bool, folders ...string) tea.Cmd {
	sync := m.syncFn
	return func() tea.Msg {
		for a := range accts {
			for _, f := range folders {
				sync(a, f)
			}
		}
		return nil
	}
}

func (m *mailModel) setFlash(s string, err bool) { m.flash, m.flashErr = s, err }

func (m *mailModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width > 0 && msg.Height > 0 {
			m.width, m.height = msg.Width, msg.Height
		}
		m.move(0)
	case mailTick:
		if m.signature() != m.sig {
			m.reload()
		}
		return m, mailTicker()
	case mailBackMsg:
		if msg.err != nil {
			m.setFlash("neomutt: "+msg.err.Error(), true)
		}
		m.reload()
		return m, m.readLater()
	case mailReadMsg:
		s := m.selected()
		if s == nil || s.Path != msg.path || !s.Unread {
			return m, nil
		}
		if err := m.setRead(s, true); err != nil {
			m.setFlash("mark read: "+err.Error(), true)
			return m, nil
		}
		m.sig = m.signature()
		return m, m.push(map[string]bool{s.Account: true}, "INBOX")
	case tea.KeyMsg:
		return m.key(msg.String())
	}
	return m, nil
}

func (m *mailModel) key(k string) (tea.Model, tea.Cmd) {
	m.flash, m.flashErr = "", false
	prev := m.cur
	switch k {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "j", "down", "ctrl+n":
		m.move(1)
	case "k", "up", "ctrl+p":
		m.move(-1)
	case "g", "home":
		m.move(-len(m.items))
	case "G", "end":
		m.move(len(m.items))
	case "ctrl+d", "pgdown":
		m.move(m.listHeight() / 2)
	case "ctrl+u", "pgup":
		m.move(-m.listHeight() / 2)
	case "N":
		m.scroll += max(1, m.listHeight()-2)
	case "P":
		m.scroll = max(0, m.scroll-max(1, m.listHeight()-2))
	case "J":
		m.scroll++
	case "K":
		m.scroll = max(0, m.scroll-1)
	case "u":
		m.unreadOnly = !m.unreadOnly
		m.filter()
	case "r":
		m.cls = map[string]classified{}
		m.reload()
	case "m":
		s := m.selected()
		if s == nil {
			break
		}
		if err := m.setRead(s, s.Unread); err != nil {
			m.setFlash(err.Error(), true)
			break
		}
		m.sig = m.signature()
		return m, m.push(map[string]bool{s.Account: true}, "INBOX")
	case "A":
		accts := map[string]bool{}
		n := 0
		for i := range m.all {
			it := &m.all[i]
			if it.cat == newsletter.Bulk && it.Unread {
				if err := m.setRead(it, true); err != nil {
					m.setFlash(err.Error(), true)
					break
				}
				accts[it.Account] = true
				n++
			}
		}
		m.sig = m.signature()
		m.filter()
		if !m.flashErr {
			m.setFlash(fmt.Sprintf("%d bulk mails marked read", n), false)
		}
		return m, m.push(accts, "INBOX")
	case "e":
		return m, m.archive()
	case "i", "b":
		return m, m.override(map[string]newsletter.Category{"i": newsletter.Important, "b": newsletter.Bulk}[k])
	case "enter":
		s := m.selected()
		if s == nil {
			break
		}
		nm, err := exec.LookPath("neomutt")
		if err != nil {
			m.setFlash("neomutt not found in PATH", true)
			break
		}
		args := neomuttArgs(m.cfg, s.ID, s.Path)
		return m, tea.ExecProcess(exec.Command(nm, args[1:]...), func(err error) tea.Msg { return mailBackMsg{err} })
	}
	if m.cur != prev {
		return m, m.readLater()
	}
	return m, nil
}

// archive archives the selected message in every account it is in.
func (m *mailModel) archive() tea.Cmd {
	s := m.selected()
	if s == nil {
		return nil
	}
	var res []archive.Result
	var err error
	if s.ID != "" {
		res, err = archive.Archive(m.cfg, "<"+s.ID+">")
	} else if s.acct != nil {
		var r archive.Result
		r, err = archive.ArchiveFile(m.cfg, s.acct, s.Path)
		res = append(res, r)
	}
	if err != nil && !errors.Is(err, archive.ErrNotFound) {
		m.setFlash("archive: "+err.Error(), true)
	} else {
		m.setFlash("archived: "+s.Subject, false)
	}
	m.reload()
	sync := m.syncFn
	return func() tea.Msg {
		for _, r := range res {
			for _, f := range r.Folders {
				sync(r.Account, f)
			}
		}
		return nil
	}
}

// override makes the selected sender always cat, or automatic again if it
// already is.
func (m *mailModel) override(cat newsletter.Category) tea.Cmd {
	s := m.selected()
	if s == nil || s.addr == "" {
		m.setFlash("no sender address", true)
		return nil
	}
	senders, err := newsletter.LoadSenders(m.sendersPath)
	if err != nil {
		m.setFlash(err.Error(), true)
		return nil
	}
	key := strings.ToLower(s.addr)
	if senders[key] == cat {
		delete(senders, key)
		m.setFlash(key+": automatic", false)
	} else {
		senders[key] = cat
		m.setFlash(fmt.Sprintf("%s: always %s", key, cat), false)
	}
	if err := senders.Save(m.sendersPath); err != nil {
		m.setFlash(err.Error(), true)
		return nil
	}
	if m.cfg.Views.Triage { // keep neomutt's scores in step
		e := &views.Engine{Cfg: m.cfg, SendersPath: m.sendersPath, Log: slog.New(slog.DiscardHandler)}
		if err := e.WriteTriage(); err != nil {
			m.setFlash("triage.muttrc: "+err.Error(), true)
		}
	}
	m.cls = map[string]classified{}
	m.reload()
	return nil
}

// --- view ---

func (m *mailModel) View() string {
	lw, pw, lh := m.listWidth(), m.previewWidth(), m.listHeight()
	nUnread, nImp := 0, 0
	for _, it := range m.all {
		if it.Unread {
			nUnread++
			if it.cat == newsletter.Important {
				nImp++
			}
		}
	}
	title := muHead.Render(fmt.Sprintf("Inbox · %d", len(m.all))) +
		muDim.Render(fmt.Sprintf(" · %d unread · ", nUnread)) + muImp.Render(fmt.Sprintf("%d important", nImp))
	if m.unreadOnly {
		title += muDim.Render(" · unread only")
	}
	var b strings.Builder
	b.WriteString(ansi.Truncate(title, m.width, "…") + "\n")

	var right []string
	if s := m.selected(); s != nil {
		right = m.previewLines(s, pw)
		m.scroll = min(m.scroll, max(0, len(right)-lh))
		right = right[m.scroll:]
	}
	sep := muDim.Render("│")
	for r := 0; r < lh; r++ {
		left := strings.Repeat(" ", lw)
		if i := m.top + r; i < len(m.items) {
			left = m.row(i, lw)
		} else if len(m.items) == 0 && r == 0 {
			left = pad("  Inbox zero", lw)
		}
		line := ""
		if r < len(right) {
			line = right[r]
		}
		b.WriteString(left + " " + sep + " " + line + "\n")
	}
	foot := muDim.Render("j/k move · N/P page · enter neomutt · e archive · m read · A bulk read · i/b sender · u unread · q quit")
	if m.flash != "" {
		st := muFlash
		if m.flashErr {
			st = muErr
		}
		foot = st.Render(m.flash)
	}
	b.WriteString(ansi.Truncate(foot, m.width, "…"))
	return b.String()
}

func (m *mailModel) row(i, w int) string {
	it := m.items[i]
	sel := i == m.cur
	style := func(st lipgloss.Style) lipgloss.Style {
		if sel {
			return st.Background(muSel.GetBackground())
		}
		return st
	}
	dot := "  "
	if it.Unread {
		dot = "● "
	}
	label, labelSt := "bulk ", muDim
	if it.cat == newsletter.Important {
		label, labelSt = "imp  ", muImp
	}
	when := it.Date.Format("01-02")
	if y, mo, d := it.Date.Date(); time.Now().Year() == y && time.Now().Month() == mo && time.Now().Day() == d {
		when = it.Date.Format("15:04")
	}
	textSt := lipgloss.NewStyle()
	if it.Unread {
		textSt = muUnread
	} else if it.cat == newsletter.Bulk {
		textSt = muDim
	}
	segs := []struct {
		s  string
		st lipgloss.Style
	}{
		{dot, muUnread},
		{label, labelSt},
		{when + " ", muDim},
		{pad(fromName(it.From), 16) + " ", textSt},
		{it.Subject, textSt},
	}
	var line strings.Builder
	room := w
	for _, sg := range segs {
		if room <= 0 {
			break
		}
		t := ansi.Truncate(clean(sg.s), room, "…")
		room -= ansi.StringWidth(t)
		line.WriteString(style(sg.st).Render(t))
	}
	if room > 0 {
		line.WriteString(style(lipgloss.NewStyle()).Render(strings.Repeat(" ", room)))
	}
	return line.String()
}

// previewLines renders a message for a column w cells wide (cached).
func (m *mailModel) previewLines(it *mailItem, w int) []string {
	if m.previewW != w {
		m.preview, m.previewW = map[string][]string{}, w
	}
	if l, ok := m.preview[it.Path]; ok {
		return l
	}
	data, err := os.ReadFile(it.Path)
	if err != nil {
		return []string{muErr.Render(err.Error())}
	}
	d, names := msginfo.Readable(data, 256<<10)
	var out []string
	field := func(k, v string) {
		if v == "" {
			return
		}
		for j, l := range strings.Split(ansi.Wrap(clean(v), w-9, ""), "\n") {
			key := "         "
			if j == 0 {
				key = fmt.Sprintf("%-9s", k+":")
			}
			out = append(out, muKey.Render(key)+l)
		}
	}
	field("From", d.From)
	field("To", d.To)
	if d.Date > 0 {
		field("Date", time.Unix(d.Date, 0).Format("2006-01-02 15:04 Mon"))
	}
	field("Account", it.Account)
	for _, l := range strings.Split(ansi.Wrap(clean(d.Subject), w, ""), "\n") {
		out = append(out, muHead.Render(l))
	}
	why := string(it.cat)
	if it.why != "" {
		why += " · " + it.why
	}
	out = append(out, muDim.Render(ansi.Truncate(why, w, "…")))
	if len(names) > 0 {
		out = append(out, ansi.Truncate("📎 "+clean(strings.Join(names, ", ")), w, "…"))
	}
	out = append(out, muDim.Render(strings.Repeat("─", w)))
	body := strings.ReplaceAll(d.Body, "\r", "")
	blank := 0
	for _, l := range strings.Split(body, "\n") {
		l = strings.TrimRight(clean(strings.ReplaceAll(l, "\t", "    ")), " ")
		if l == "" { // at most one blank line in a row
			if blank++; blank > 1 {
				continue
			}
			out = append(out, "")
			continue
		}
		blank = 0
		out = append(out, strings.Split(ansi.Wrap(l, w, ""), "\n")...)
	}
	m.preview[it.Path] = out
	return out
}

// clean drops control characters (a message must not drive the terminal).
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, s)
}
