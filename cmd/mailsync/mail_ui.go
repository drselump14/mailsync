package main

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log/slog"
	"math"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/drselump14/mailsync/internal/actlog"
	"github.com/drselump14/mailsync/internal/archive"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/ctl"
	"github.com/drselump14/mailsync/internal/inbox"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/kittyimg"
	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/msginfo"
	"github.com/drselump14/mailsync/internal/newsletter"
	"github.com/drselump14/mailsync/internal/qkal"
	"github.com/drselump14/mailsync/internal/searchui"
	"github.com/drselump14/mailsync/internal/summary"
	"github.com/drselump14/mailsync/internal/todoist"
	"github.com/drselump14/mailsync/internal/views"
)

const mailHelp = `usage: mailsync tui [-u]

Inbox reader: every account's INBOX in one list, important mail on top
(see mailsync triage); the selected mail is previewed on the right (not
marked read); enter opens it.

  j/k ↓/↑     move             enter open the mail on the right (q closes)
  g/G         first/last       J/K  scroll the mail previewed; N/P a page
  In an open mail j/k scroll it and J/K open the next/previous mail.
  z           the open mail alone, the whole width (z again: beside the list)
  e           archive (Inbox mail only: not in Sent, All Mail, Starred, ...)
  m           read/unread      A    Inbox: mark all unread bulk mail read;
                                    a folder/search: mark all its unread mail read (asks)
  i / b       sender always important / always bulk (again: automatic)
  a (v)       attachments      O (o) open the HTML version in the browser
  U           unsubscribe from the sender (asks first)
  S           show/hide the inbox summary under the list (shown and focused
              at launch, summary.pane; tab/esc: back to the list):
              a local model (Osaurus) sums up the unread mail: an overview
              and the next steps; focused, j/k move, y takes the selected
              mail's step (arch/open/todo/unsb/spam), space checks/unchecks it,
              l (→) opens a menu to pick its step and take it, ← changes it, h toggles HTML, t/o/U/X set it at once (todo, open,
              unsubscribe, spam), e archives the mail at once, a checks/unchecks
              all, Y takes the checked steps at once (no asking, unsubscribe and
              spam included); questions come in a box in the middle; while focused the
              list's mail keys do nothing (q quits); in the pane only y/Y touch
              the mail, enter opens it (its summary under the preview, where
              e archive, t todo, U unsubscribe, X spam act at once); S hides it; an open
              Inbox mail shows its summary, pane hidden or not (y takes the
              step), and S there goes back to the list with the pane;
              Inbox only: other folders and searches have no summary
  X           mark as spam: moved to the spam folder on the server (asks)
Keys that make no sense where the mail is do nothing and are not offered:
archive outside the Inbox, unsubscribe/spam/sender (i, b) on your own mail
(Sent, Drafts), spam in Spam, todo in Drafts, Trash and Spam.
  F           star / unstar (only that: no Todoist, no archive)
  t           todo: starred and read (a Todoist task with todoist.enabled);
              on a todo: done (task closed, unstarred, archived)
  E           event: the appointment in the mail (its invitation, or read by the
              summary's model) to the calendar with qkal: its add screen
              opens in a kitty window, filled in; enter adds, esc esc cancels
              (calendar.run: another command instead, or "here")
  H           HTML mail rendered (kitty) or as text
A mail is marked read when it is opened (or moved to while one is open).
  I           remote images on/off for this mail (default: mail.remote_images)
  /           search this folder (the INBOX from the Inbox) on neomutt's search
              screen (live results, preview, ctrl-s: AI mode); enter lists
              the results; esc: back
  \           the same, all mail
  c / C       change folder: a picker (j/k, enter; i or / filters), unread first;
              B shows the folder sidebar, the keys in it (again: hides it)
  tab         into the sidebar (shown if hidden) and back to the list; in it
              j/k move, enter opens the folder
  ?           the keys in a box: type to search, ↑/↓ choose, enter runs it,
              esc clears the search, then closes
  n           new mail         r/R  reply / reply to all
  f           forward          ctrl+r reload
  u           unread only      q    quit

Writing mail, as neomutt: To, Cc, Bcc and Subject are asked one by one
(tab completes an address, again for the next match; enter: next; esc:
cancel), then the editor ($EDITOR, nvim) opens the draft: those headers
(Attach: PATH lines attach files), a blank line, the text. After you save
and quit: y sends, e edits again, d discards.

In the attachment list: enter open (default app), s save to ~/Downloads,
v/q back. HTML-only mail is shown as text with w3m when it is installed.

`

// Colours are what neomutt draws with the darnir theme: everything on a
// dark (233) background, light grey text, bold yellow unread mail, grey
// read mail, a bold cyan-on-black cursor, yellow-on-black bars, and the
// pager's headers (blue From/To, purple Date/Subject) on a 235 band.
func c(n string) lipgloss.Color { return lipgloss.Color(n) }

var (
	muBase   = lipgloss.NewStyle().Foreground(c("251")).Background(c("233"))
	muSel    = lipgloss.NewStyle().Foreground(c("6")).Background(c("0")).Bold(true)
	muUnread = muBase.Foreground(c("3")).Bold(true)
	muRead   = muBase.Foreground(c("244"))
	muSep    = muBase.Foreground(c("238"))
	muBar    = lipgloss.NewStyle().Foreground(c("3")).Background(c("0"))
	muBarHi  = lipgloss.NewStyle().Foreground(c("2")).Background(c("0"))
	muHdr    = lipgloss.NewStyle().Background(c("235")).Bold(true)
	muFrom   = muHdr.Foreground(c("39"))
	muSubj   = muHdr.Foreground(c("165"))
	muOther  = muHdr.Foreground(c("222"))
	muAttach = muBase.Foreground(c("165")).Bold(true)
	muQuote  = muBase.Foreground(c("39"))
	muSig    = muBase.Foreground(c("81"))
	muMsg    = lipgloss.NewStyle().Foreground(c("82")).Background(c("235"))
	muErr    = lipgloss.NewStyle().Foreground(c("196")).Background(c("235"))
	// sidebar colours from ~/.mutt/config/sidebar/muttrc
	muSide     = muBase.Foreground(c("245"))
	muSideNew  = lipgloss.NewStyle().Foreground(c("2")).Background(c("0"))
	muSideHead = muBase.Foreground(c("251")).Bold(true)
	muSideCur  = lipgloss.NewStyle().Foreground(c("0")).Background(c("8"))
	muSideOpen = lipgloss.NewStyle().Foreground(c("6")).Background(c("0")).Bold(true)
	muSideDiv  = lipgloss.NewStyle().Foreground(c("8")).Background(c("0"))
)

// fill pads s (already styled) to w cells with st's background.
func fill(s string, w int, st lipgloss.Style) string {
	if n := w - ansi.StringWidth(s); n > 0 {
		return s + st.Render(strings.Repeat(" ", n))
	}
	return s
}

// mailCmd: mailsync tui [-u]
func mailCmd(cfgPath string, args []string) error {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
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
	return runMail(cfg, *unread, "", "")
}

// runMail runs the mail TUI; with a message (id, path) it opens on that
// mail, being read: in the Inbox when it is there, else on its own.
func runMail(cfg *config.Config, unread bool, id, path string) error {
	m := newMailModel(cfg)
	m.unreadOnly = unread
	m.sumWant = cfg.Summary.PaneOn()
	m.listView = !m.sumWant // the summary view, unless summaries are off
	m.reload()
	if id != "" {
		m.openOn(id, path)
	}
	_, err := tea.NewProgram(m, tea.WithAltScreen()).Run()
	m.runSync(m.flushPending()) // the step still waiting: done before leaving
	if m.idx != nil {
		if c, ok := m.idx.Embedder.(interface{ Close() error }); ok {
			c.Close()
		}
		m.idx.Close()
	}
	for _, r := range m.renders { // free the terminal's copies
		if r.id != 0 {
			fmt.Print(kittyimg.Delete(r.id))
		}
	}
	return err
}

type mailItem struct {
	inbox.Message
	folder string // search results: the folder it was found in
	acct   *config.Account
	cat    newsletter.Category
	why    string
	addr   string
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
	bodyH       int                 // the open or previewed mail's lines on screen, when last drawn
	preview     map[string][]string // rendered preview lines, by path
	previewW    int
	sig         string
	flash       string
	flashErr    bool
	width       int
	height      int
	confirm     *newsletter.Sender // waiting for y/n to unsubscribe
	confirmRead *bulkRead          // waiting for y/n to mark a folder read
	htmlView    bool               // preview the HTML part even when there is a plain one
	reading     bool               // a mail is open, full screen (enter; q back)
	// Inline HTML rendering (kitty + mailsync-html).
	rich         bool   // show HTML mail rendered, as an image
	renderer     string // mailsync-html
	cellW, cellH int
	renders      map[string]*rendered // by renderKey
	remote       map[string]bool      // paths allowed to load remote content
	nextID       uint32
	pendingTx    string // kitty escapes to send with the next frame
	// Search (/): results from the full-text index replace the list.
	query   string // the search shown ("" = the inbox)
	results []mailItem
	idx     *index.Index
	idxErr  error
	idxOnce sync.Once
	embOnce sync.Once
	// Sidebar (B, tab): the cross-account views and every folder.
	side       []sideEntry
	sideOn     bool
	sideFocus  bool
	sideCur    int
	sideTop    int
	sideOpen   int    // entry shown in the list (0 = Inbox, -1 = a search)
	queryTitle string // the open folder's name ("" = a typed search)
	opening    bool   // that folder's first page is on its way
	counting   bool   // and its size
	paged      int    // rows of it read from the index so far

	searchNewest bool           // the search is sorted newest first (the search UI's toggle)
	searchAI     bool           // the list is AI mode's pick: not searched again
	pickPath     string         // select this mail when the search comes back
	searchTyped  string         // the search as typed (query adds its scope)
	searchScope  string         // the folder's query the search is limited to ("" = all mail)
	searchLabel  string         // that folder's name
	asker        searchui.Asker // AI mode of the search UI (nil: none)
	askOnce      bool           // asker was set up
	ticks        int
	total        int  // the open folder's size (-1: unknown)
	loading      bool // a further page is on its way
	// Folder picker (C), like wtui's chat search: a centred list, unread
	// first, that opens in normal mode (j/k) and filters after i, a or /.
	pick         bool
	pickTyping   bool
	pickInput    []rune
	pickSel      int
	attMode      bool
	focus        bool // z: an open mail alone, the whole width (kept from mail to mail)
	atts         []msginfo.Attachment
	attCur       int
	comp         *composeState // a mail being written (c, r, R, f)
	sum          *sumState     // unread mail summed up by a local model: the summary view
	sumGen       int
	summer       *summary.Summer
	sumWant      bool               // summaries wanted: made for the Inbox, kept up with it
	listView     bool               // L: the plain list (as neomutt's), not the summary view
	source       string             // mailsync act: where the step came from (history)
	sumTried     string             // the list a summary was last tried for (nothing to sum up: not again)
	sumScroll    int                // the summary view's list, scrolled (lines)
	helpOn       bool               // ? : the keys in a searchable box
	helpQuery    []rune             // what is typed in it
	helpSel      int                // the key chosen (of those matching)
	confirmBatch *sumBatch          // Y: waiting for which suggestions to take at once
	actOn        bool               // l in the summary view: the action menu shown
	actSel       int                // its selected step
	sumExtra     map[string]*sumRow // lines of mail outside the summary's set, by account+ID
	tdLinks      *todoist.Links
	syncWaitFn   todoist.SyncWait // sync and wait (completing a todo: unstar before archiving)
	unsubArchive string           // archive this file once its sender is unsubscribed from
	confirmSpam  *mailItem        // waiting for y/n to move a mail to spam
	spamEv       actlog.Event
	unsubEv      *actlog.Event // the unsubscribe asked for, logged once done
	actLog       *actlog.Log
	accepting    bool        // the action under way is a suggestion taken with y
	pending      *sumPending // the last step taken, done in a while (u: undo)
	pendGen      int
	sumHead      string            // a group's title selected (its step): Y takes the group
	sumFold      map[string]bool   // groups folded or unfolded by hand
	triage       bool              // T: one mail at a time
	usual        map[string]string // a sender's usual step, from the history
	cal          *calAsk           // E: an event waiting to be added to the calendar
	// tests: no daemon, no browser, no editor, no sending, no calendar
	calFn   calFunc
	editFn  func(path string, line int) tea.Cmd
	sendFn  func(cmd string, rcpt []string, msg []byte) error
	syncFn  func(acct, folder string)
	openFn  func(path string) error
	saveDir string
	w3m     string
}

func newMailModel(cfg *config.Config) *mailModel {
	m := &mailModel{cfg: cfg, sendersPath: sendersFile(cfg), cls: map[string]classified{},
		preview: map[string][]string{}, width: 120, height: 30, openFn: openURL}
	if home, err := os.UserHomeDir(); err == nil {
		m.saveDir = filepath.Join(home, "Downloads")
	}
	m.w3m, _ = exec.LookPath("w3m")
	m.renders, m.remote = map[string]*rendered{}, map[string]bool{}
	if kittyimg.Supported() {
		m.renderer = findRenderer()
		m.cellW, m.cellH = kittyimg.CellSize()
		m.rich = m.renderer != "" && m.cellW > 0
	}
	m.editFn, m.sendFn, m.calFn = m.edit, sendmail, qkal.Add
	m.nextID = 0x4d5300 // "MS": ids are 24-bit (the placeholder colour)
	m.syncFn = func(acct, folder string) {
		target := acct // "" folder: the whole account
		if folder != "" {
			target += "/" + folder
		}
		ctl.Call(cfg.General.Socket, ctl.Request{Cmd: "sync", Target: target}, 3*time.Second)
	}
	m.syncWaitFn = syncWait(cfg.General.Socket)
	return m
}

type (
	mailTick    struct{}
	mailReadMsg struct{ path string }
	mailTxDone  struct{}
	mailSide    struct {
		entries []sideEntry
		err     error
	}
	mailBulkFound struct {
		b   *bulkRead
		err error
	}
	mailBulkDone struct {
		n     int
		accts map[string]bool
		err   error
	}
	mailFound struct {
		query   string
		results []mailItem
		offset  int // >0: a further page of a folder
		total   int // the folder's size (-1: unknown)
		read    int // a page: rows the index gave, files gone since included
		err     error
	}
	mailCount struct { // a folder's size, counted after its first page is shown
		query string
		total int
		err   error
	}
	mailRender struct {
		key, file string
		rows      int
		err       error
	}
	mailUnsub struct {
		who, how string
		err      error
	}
)

func (m *mailModel) Init() tea.Cmd { return tea.Batch(mailTicker(), m.readLater(), m.loadSide()) }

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

// maildirSeen: the file's maildir flags (after ":2,") include S.
func maildirSeen(path string) bool {
	_, flags, ok := strings.Cut(filepath.Base(path), ":2,")
	return ok && strings.ContainsRune(flags, 'S')
}

// openOn opens the mail with Message-ID id (file path): selected in the
// Inbox when it is there, else listed on its own; and being read.
func (m *mailModel) openOn(id, path string) {
	for _, it := range m.items {
		if it.ID == id {
			m.selectPath(it.Path)
			m.reading, m.scroll, m.focus = true, 0, true // opened on its own: alone
			return
		}
	}
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	d, _ := msginfo.Readable(data, 4<<10)
	it := mailItem{Message: inbox.Message{ID: id, Subject: d.Subject, From: d.From, Path: path,
		Unread: !maildirSeen(path)}}
	if d.Date > 0 {
		it.Date = time.Unix(d.Date, 0)
	}
	m.listView = true // the summary view is the Inbox's
	m.query, m.queryTitle, m.results, m.total = "id:"+id, "Message", []mailItem{it}, 1
	m.cur, m.top = 0, 0
	m.filter()
	m.reading, m.scroll, m.focus = true, 0, true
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
	src := m.all
	if m.query != "" {
		src = m.results
	}
	for _, it := range src {
		if m.hidden(it.Path) {
			continue
		}
		if !m.unreadOnly || it.Unread || it.ID+"\x00"+it.Account == keep {
			m.items = append(m.items, it)
		}
	}
	if len(m.items) == 0 { // the open mail was the last one
		m.reading, m.triage = false, false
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

func (m *mailModel) listHeight() int {
	return max(3, m.height-1-m.footN()) // the title, the footer
}

// pageH is how far N and P go: the mail's lines on screen when last drawn,
// two kept in sight.
func (m *mailModel) pageH() int {
	h := m.bodyH
	if h == 0 {
		h = m.listHeight()
	}
	return max(1, h-2)
}

// footN is the footer's height: one line in the summary view (its keys
// on the selected row), two elsewhere.
func (m *mailModel) footN() int {
	if m.sumOn() && m.comp == nil {
		return 1
	}
	return 2
}
func (m *mailModel) sideWidth() int {
	if !m.sideOn || m.width < 80 || m.comp != nil {
		return 0
	}
	return min(28, max(18, m.width/6))
}

// mainWidth: the room right of the sidebar (and its divider).
func (m *mailModel) mainWidth() int {
	if sw := m.sideWidth(); sw > 0 {
		return m.width - sw - 1
	}
	return m.width
}

// empty: the list has no mail: a message in the middle instead of the
// list, the preview and the overview.
func (m *mailModel) empty() bool { return len(m.items) == 0 && !m.attMode && m.comp == nil }

// emptyLines is that message, centred in h lines w wide.
func (m *mailModel) emptyLines(w, h int) []string {
	head, sub := "Inbox zero", "nothing to do"
	switch {
	case m.opening:
		head, sub = "Loading "+m.queryTitle+"…", ""
	case !m.inInbox():
		head, sub = "No mail here", ""
		if m.unreadOnly && len(m.results) > 0 {
			head, sub = "No unread mail", "u: show all"
		}
	case m.unreadOnly && (m.query == "" && len(m.all) > 0 || m.query != "" && len(m.results) > 0):
		head, sub = "No unread mail", "u: show all"
	}
	out := make([]string, h)
	for i := range out {
		out[i] = fill("", w, muBase)
	}
	put := func(i int, s string, st lipgloss.Style) {
		if i < h {
			s = ansi.Truncate(s, w, "…")
			out[i] = fill(muBase.Render(strings.Repeat(" ", (w-ansi.StringWidth(s))/2))+st.Render(s), w, muBase)
		}
	}
	mid := max(0, (h-2)/2)
	put(mid, head, muSumArch.Bold(true))
	put(mid+1, sub, muRead)
	return out
}

// peek: the selected mail is previewed on the right of the list from the
// start, following the cursor (in the list or the summary), without being
// marked read; there is room for it from 100 columns.
func (m *mailModel) peek() bool {
	return len(m.items) > 0 && !m.reading && !m.attMode && m.comp == nil && m.mainWidth() >= 100
}

// The list shares the width with the mail on the right: previewed (peek)
// or opened (enter). A narrow screen, or a mail being written, gives one
// of them the whole width.
func (m *mailModel) listWidth() int {
	w := m.mainWidth()
	if !m.reading && !m.attMode && !m.peek() {
		return max(10, w)
	}
	if m.alone() {
		return 0
	}
	if m.sumOn() { // the summary view, browsing: its summaries need the room
		return max(10, w/2)
	}
	if m.query != "" && m.peek() { // browsing a folder or a search: dates and whole subjects
		return w * 45 / 100
	}
	return max(10, min(max(24, w*15/100), w-20)) // a mail open (either view), or the Inbox's list view: 15%
}

// alone: the open mail is shown by itself (z), no list beside it.
func (m *mailModel) alone() bool { return m.focus && (m.reading || m.attMode) && m.comp == nil }

func (m *mailModel) previewWidth() int {
	if m.comp != nil || m.alone() {
		return max(10, m.mainWidth())
	}
	return max(10, m.mainWidth()-m.listWidth()-3)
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

// readLater marks the message read once it is open (as neomutt does);
// moving through the list leaves mail unread.
func (m *mailModel) readLater() tea.Cmd {
	s := m.selected()
	if !m.reading || s == nil || !s.Unread {
		return nil
	}
	p := s.Path
	return func() tea.Msg { return mailReadMsg{p} }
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
	m.movedPath(it, np)
	return nil
}

// movedPath follows a rename of it's file (flags changed) everywhere.
func (m *mailModel) movedPath(it *mailItem, np string) {
	old := it.Path
	read := strings.ContainsRune(maildir.FlagsOf(filepath.Base(np)), 'S')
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
	for i := range m.results {
		if m.results[i].Path == old {
			m.results[i].Path, m.results[i].Unread = np, !read
		}
	}
	if m.sum != nil {
		for i := range m.sum.rows {
			if m.sum.rows[i].path == old {
				m.sum.rows[i].path = np
			}
		}
	}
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
	model, cmd := m.update(msg)
	if rc := m.renderCmd(); rc != nil {
		cmd = tea.Batch(cmd, rc)
	}
	if mc := m.moreCmd(); mc != nil {
		cmd = tea.Batch(cmd, mc)
	}
	if sc := m.sumAuto(); sc != nil {
		cmd = tea.Batch(cmd, sc)
	}
	return model, cmd
}

func (m *mailModel) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case mailRender:
		r := m.renders[msg.key]
		if r == nil {
			os.Remove(msg.file)
			return m, nil
		}
		r.busy, r.err = false, msg.err
		if msg.err == nil {
			m.nextID++
			r.id, r.rows = m.nextID, msg.rows
			m.pendingTx += kittyimg.Transmit(r.id, msg.file, r.cols, r.rows)
			return m, tea.Tick(300*time.Millisecond, func(time.Time) tea.Msg { return mailTxDone{} })
		}
		return m, nil
	case mailBulkFound:
		switch {
		case msg.err != nil:
			m.setFlash("count: "+msg.err.Error(), true)
		case len(msg.b.paths) == 0:
			m.setFlash("nothing unread in "+msg.b.title, false)
		default:
			m.confirmRead = msg.b
		}
		return m, nil
	case mailBulkDone:
		if msg.err != nil {
			m.setFlash(fmt.Sprintf("marked %d read, then: %v", msg.n, msg.err), true)
		} else {
			m.setFlash(fmt.Sprintf("%d mails marked read · sending to the server", msg.n), false)
		}
		for i := range m.results {
			m.results[i].Unread = false
		}
		m.filter()
		cmds := []tea.Cmd{m.push(msg.accts, ""), m.loadSide()}
		if m.query != "" {
			cmds = append(cmds, m.search(m.query, m.queryTitle != ""))
		}
		return m, tea.Batch(cmds...)
	case mailSearched:
		return m, m.searched(msg)
	case mailFound:
		if msg.query != m.query {
			return m, nil // an older search
		}
		if msg.offset > 0 { // the next page of a folder
			m.loading = false
			if msg.err != nil {
				m.setFlash("loading more: "+msg.err.Error(), true)
			} else if msg.offset == m.paged {
				m.paged += msg.read
				have := map[string]bool{} // mail that came or went meanwhile shifts the pages
				for i := range m.results {
					have[m.results[i].Path] = true
				}
				for _, it := range msg.results {
					if !have[it.Path] {
						m.results = append(m.results, it)
					}
				}
				if msg.read < pageSize {
					m.total = m.paged // the end: the index may have fewer than counted
				}
				m.filter()
			}
			return m, nil
		}
		m.total, m.loading, m.opening, m.counting, m.paged = msg.total, false, false, false, msg.read
		var count tea.Cmd
		if msg.err != nil {
			m.setFlash("search: "+msg.err.Error(), true)
			m.query = ""
		} else {
			m.results = msg.results
			if msg.read == pageSize { // there may be more
				m.counting, count = true, m.countCmd()
			}
			if m.queryTitle != "" {
				m.setFlash("esc: back to the Inbox", false)
			} else {
				m.setFlash(fmt.Sprintf("%d found · esc: back to the Inbox", len(msg.results)), false)
			}
		}
		m.cur, m.top = 0, 0
		m.filter()
		if m.pickPath != "" {
			m.selectPath(m.pickPath)
			m.pickPath = ""
		}
		return m, tea.Batch(m.readLater(), count)
	case mailCount:
		if msg.query == m.query && m.counting {
			m.counting = false
			if m.total = msg.total; msg.err != nil { // the pages tell where it ends
				m.total = math.MaxInt
			}
		}
		return m, nil
	case mailTxDone:
		m.pendingTx = ""
		return m, nil
	case pendTick:
		if m.pending != nil && m.pending.gen == msg.gen {
			return m, m.flushPending()
		}
		return m, nil
	case tea.WindowSizeMsg:
		if msg.Width > 0 && msg.Height > 0 {
			m.width, m.height = msg.Width, msg.Height
		}
		if m.rich {
			if w, h := kittyimg.CellSize(); w > 0 && (w != m.cellW || h != m.cellH) {
				m.cellW, m.cellH = w, h // font size changed
				m.dropRenders()
			}
		}
		m.move(0)
	case mailTick:
		if m.signature() != m.sig {
			m.reload()
		}
		if m.ticks++; m.sideOn && m.ticks%15 == 0 { // counts every 30s
			return m, tea.Batch(mailTicker(), m.loadSide())
		}
		return m, mailTicker()
	case mailSide:
		if msg.err != nil {
			m.setFlash("sidebar: "+msg.err.Error(), true)
			return m, nil
		}
		m.side = msg.entries
		m.sideCur = min(m.sideCur, max(0, len(m.side)-1))
		return m, nil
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
	case mailEdited:
		return m.edited(msg)
	case mailSent:
		return m.sent(msg)
	case mailAddrs:
		m.gotAddrs(msg)
		return m, nil
	case mailSumLine:
		return m, m.gotSumLine(msg)
	case mailTodoist:
		if msg.err != nil {
			m.setFlash("todo starred, but Todoist: "+msg.err.Error(), true)
		} else {
			m.setFlash("todo, in Todoist: "+msg.subject, false)
		}
		return m, nil
	case mailTodoDone:
		if msg.err != nil {
			m.setFlash("complete: "+msg.err.Error(), true)
		} else {
			m.setFlash("done: "+msg.subject, false)
		}
		m.reload()
		return m, nil
	case mailCal:
		m.gotCal(msg)
		return m, nil
	case mailCalPlugin:
		m.gotCalPlugin(msg)
		return m, nil
	case mailCalAdded:
		m.gotCalAdded(msg)
		return m, nil
	case mailBatchDone:
		return m, m.gotBatch(msg)
	case mailSumExtra:
		m.gotSumExtra(msg)
		return m, nil
	case mailSumOverview:
		m.gotSumOverview(msg)
		return m, nil
	case mailUnsub:
		if msg.err != nil {
			m.setFlash("unsubscribe "+msg.who+": "+msg.err.Error(), true)
			m.unsubArchive, m.unsubEv = "", nil
			break
		}
		m.setFlash("unsubscribed from "+msg.who+" ("+msg.how+") · e archives this mail", false)
		if e := m.unsubEv; e != nil {
			m.unsubEv = nil
			m.logAction(*e)
		}
		if p := m.unsubArchive; p != "" { // from the summary: archived, on to the next
			m.unsubArchive = ""
			return m, m.sumDone(p, "unsubscribed", func(it *mailItem) tea.Cmd {
				cmd := m.archiveItem(it)
				m.setFlash("unsubscribed from "+msg.who+" and archived", false)
				return cmd
			})
		}
	case mailSpamDone:
		if msg.err != nil {
			m.setFlash("spam: "+msg.err.Error(), true)
			break
		}
		m.setFlash("moved to "+msg.folder+": "+msg.subject, false)
		m.logAction(msg.ev)
		cmd := m.sumDone(msg.path, "spam", nil)
		m.reload()
		return m, tea.Batch(cmd, m.push(map[string]bool{msg.account: true}, "INBOX"))
	case tea.KeyMsg:
		if m.comp != nil {
			return m.composeKey(msg)
		}
		if m.confirmRead != nil {
			b := m.confirmRead
			m.confirmRead = nil
			if msg.String() != "y" && msg.String() != "Y" {
				m.setFlash("cancelled", false)
				return m, nil
			}
			m.setFlash(fmt.Sprintf("marking %d mails read…", len(b.paths)), false)
			return m, markAllRead(b)
		}
		if b := m.confirmBatch; b != nil {
			m.confirmBatch = nil
			return m, m.batchKey(b, msg.String())
		}
		if c := m.confirmSpam; c != nil {
			m.confirmSpam = nil
			if msg.String() != "y" && msg.String() != "Y" {
				m.setFlash("cancelled", false)
				return m, nil
			}
			m.setFlash("moving to spam…", false)
			return m, m.reportSpam(*c, m.spamEv)
		}
		if m.confirm != nil {
			s := *m.confirm
			m.confirm = nil
			if msg.String() != "y" && msg.String() != "Y" {
				m.unsubArchive, m.unsubEv = "", nil
				m.setFlash("cancelled", false)
				return m, nil
			}
			m.setFlash("unsubscribing from "+s.Addr+"…", false)
			cfg := m.cfg
			return m, func() tea.Msg {
				how, err := unsubscribe(context.Background(), cfg, s)
				return mailUnsub{who: s.Addr, how: how, err: err}
			}
		}
		if m.actOn {
			return m.actMenuKey(msg.String())
		}
		if m.helpOn {
			return m.helpKey(msg)
		}
		if m.cal != nil {
			return m, m.calKey(msg)
		}
		if m.pick {
			return m.pickKey(msg)
		}
		if m.sideActive() {
			return m.sideKey(msg.String())
		}
		if m.attMode {
			return m.attKey(msg.String())
		}
		return m.key(msg.String())
	}
	return m, nil
}

func (m *mailModel) key(k string) (tea.Model, tea.Cmd) {
	m.flash, m.flashErr = "", false
	prev := m.cur
	if m.reading && (k == "q" || k == "esc") { // close the message pane
		m.reading, m.triage = false, false
		m.preview = map[string][]string{}
		m.scroll = 0
		return m, nil
	}
	if k == "?" {
		m.helpOn = true
		return m, nil
	}
	switch k { // keys that make no sense for the selected mail's folder
	case "U", "X", "i", "b", "t", "e":
		if why := m.keyOff(k, m.selected()); why != "" {
			m.setFlash(why, false)
			return m, nil
		}
	}
	if m.sumOn() || m.sumSide() { // the summary view or an open mail: y, Y, e, t, U, X…; the rest as in the list
		if cmd, ok := m.sumKey(k); ok {
			return m, cmd
		}
	}
	switch k {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "/": // the search UI neomutt has (mailsync search -i), in this folder
		return m, m.openSearch(true)
	case "\\": // the same, all mail
		return m, m.openSearch(false)
	case "esc":
		if m.query != "" {
			m.backToInbox()
		}
	case "B":
		if m.sideOn {
			m.hideSide()
			return m, nil
		}
		return m, m.enterSide()
	case "tab": // into the sidebar; tab there: back to the list
		return m, m.enterSide()
	case "c", "C": // folders: the picker
		m.pick, m.pickTyping, m.pickInput, m.pickSel = true, false, nil, 0
		if len(m.side) == 0 {
			return m, m.loadSide()
		}
		return m, nil
	case "L": // the list view ⇄ the summary view (the Inbox)
		if !m.inInbox() {
			m.setFlash("the summary view is for the Inbox", false)
			return m, nil
		}
		switch {
		case m.reading: // from an open mail: back to the summary view
			m.reading, m.preview, m.scroll = false, map[string][]string{}, 0
			m.listView = false
		case m.listView || m.sum != nil:
			m.listView = !m.listView
		} // else the summary view without a summary yet: made now
		m.move(0)
		if !m.listView && m.sum == nil {
			m.sumWant = true
			return m, m.startSummary(false)
		}
		return m, nil
	case "j", "down", "ctrl+n": // an open mail: through its text; J/K go to the others
		if m.reading {
			m.scroll++
		} else {
			m.move(1)
		}
	case "k", "up", "ctrl+p":
		if m.reading {
			m.scroll = max(0, m.scroll-1)
		} else {
			m.move(-1)
		}
	case "g", "home":
		m.move(-len(m.items))
	case "G", "end":
		m.move(len(m.items))
	case "ctrl+d", "pgdown":
		m.move(m.listHeight() / 2)
	case "ctrl+u", "pgup":
		m.move(-m.listHeight() / 2)
	case "N":
		m.scroll += m.pageH()
	case "P":
		m.scroll = max(0, m.scroll-m.pageH())
	case "J", "shift+down": // the other way round: the preview's text, or the next mail
		if m.reading {
			m.move(1)
		} else {
			m.scroll++
		}
	case "K", "shift+up":
		if m.reading {
			m.move(-1)
		} else {
			m.scroll = max(0, m.scroll-1)
		}
	case "u":
		m.unreadOnly = !m.unreadOnly
		m.filter()
	case "ctrl+r":
		m.cls = map[string]classified{}
		m.reload()
	case "n", "r", "R", "f":
		var ev *actlog.Event
		if s := m.selected(); s != nil && k != "n" {
			e := m.event(s, map[string]string{"r": actlog.Reply, "R": actlog.ReplyAll, "f": actlog.Forward}[k])
			ev = &e
		}
		cmd := m.startCompose(k)
		if m.comp != nil {
			m.comp.ev = ev
		}
		return m, cmd
	case "m":
		s := m.selected()
		if s == nil {
			break
		}
		ev := m.event(s, map[bool]string{true: actlog.Read, false: actlog.Unread}[s.Unread])
		if err := m.setRead(s, s.Unread); err != nil {
			m.setFlash(err.Error(), true)
			break
		}
		m.logAction(ev)
		m.sig = m.signature()
		folder := "INBOX"
		if s.folder != "" { // a search hit: its account in full
			folder = ""
		}
		return m, m.push(map[string]bool{s.Account: true}, folder)
	case "A":
		if m.query != "" { // a folder or a search: all of its unread mail
			m.setFlash("counting unread mail…", false)
			return m, m.findUnread()
		}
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
	case "t": // todo (Todoist too), or done when it is one
		if s := m.selected(); s != nil {
			return m, m.todoToggle(s)
		}
	case "E": // its event, to the calendar (qkal)
		return m, m.calStart()
	case "F": // star / unstar only (t is the todo)
		if s := m.selected(); s != nil {
			return m, m.toggleStar(s)
		}
	case "H":
		m.preview = map[string][]string{}
		if m.renderer != "" && m.cellW > 0 {
			if m.rich = !m.rich; m.rich {
				m.setFlash("HTML mail shown rendered (H: as text)", false)
			} else {
				m.setFlash("HTML mail shown as text (H: rendered)", false)
			}
			break
		}
		if m.htmlView = !m.htmlView; m.htmlView {
			m.setFlash("showing the HTML version of mail as text (H: plain text)", false)
		} else {
			m.setFlash("showing the plain text version when there is one", false)
		}
	case "I":
		s := m.selected()
		if s == nil || !m.rich {
			break
		}
		on := !m.remoteOn(s.Path)
		m.remote[s.Path] = on
		m.preview = map[string][]string{}
		if on {
			m.setFlash("loading remote images: the sender can see you opened this mail", false)
		} else {
			m.setFlash("remote images off for this mail", false)
		}
	case "U":
		if s := m.selected(); s != nil {
			m.askUnsubscribe(s)
		}
	case "X":
		if s := m.selected(); s != nil {
			cp := *s
			m.confirmSpam, m.spamEv = &cp, m.event(s, actlog.Spam)
		}
	case "a", "v": // the attachments (v as before)
		s := m.selected()
		if s == nil {
			break
		}
		data, err := os.ReadFile(s.Path)
		if err != nil {
			m.setFlash(err.Error(), true)
			break
		}
		if m.atts = mailAtts(data); len(m.atts) == 0 {
			m.setFlash("no attachments", false)
			break
		}
		m.attMode, m.attCur = true, 0
	case "o", "O": // O: also in the summary view, where o plans a step
		s := m.selected()
		if s == nil {
			break
		}
		data, err := os.ReadFile(s.Path)
		if err != nil {
			m.setFlash(err.Error(), true)
			break
		}
		h := browserHTML(data)
		if h == "" {
			m.setFlash("no HTML version", false)
			break
		}
		p, err := m.writeTemp("message.html", []byte(h))
		if err == nil {
			err = m.openFn(p)
		}
		if err != nil {
			m.setFlash("open: "+err.Error(), true)
		}
	case "i", "b":
		return m, m.override(map[string]newsletter.Category{"i": newsletter.Important, "b": newsletter.Bulk}[k])
	case "z": // the open mail alone, the whole width ⇄ beside the list
		if !m.reading {
			if m.selected() == nil {
				break
			}
			m.logAction(m.event(m.selected(), actlog.Open))
			m.reading, m.scroll = true, 0
			m.focus = true
			return m, m.readLater()
		}
		m.focus = !m.focus
		m.preview = map[string][]string{}
		return m, nil
	case "enter": // from the list: beside it (z: alone)
		if m.selected() == nil {
			break
		}
		m.logAction(m.event(m.selected(), actlog.Open))
		m.reading, m.scroll, m.focus = true, 0, false
		return m, m.readLater()
	}
	if m.cur != prev {
		return m, m.readLater()
	}
	return m, nil
}

// archive archives the selected message in every account it is in.
func (m *mailModel) archive() tea.Cmd {
	s := m.selected()
	if s != nil && !m.canArchive(s) {
		where := s.folder
		if where == "" {
			where = m.queryTitle
		}
		m.setFlash("e archives Inbox mail; this one is in "+where+", not in the Inbox", false)
		return nil
	}
	return m.archiveItem(s)
}

// canArchive: archiving means taking a mail out of the Inbox, so it is
// for the Inbox list, and elsewhere (a folder, a search) only for a mail
// that still has a copy in its account's INBOX. Sent, All Mail, Starred,
// Trash and the like have nothing to archive.
func (m *mailModel) canArchive(it *mailItem) bool {
	if m.inInbox() || it.folder == "inbox" {
		return true
	}
	if it.ID == "" {
		return false
	}
	x, err := m.openIndex()
	if err != nil {
		return false
	}
	cs, err := x.Copies(context.Background(), it.ID)
	if err != nil {
		return false
	}
	for _, c := range cs {
		if c.Account == it.Account && strings.EqualFold(c.Folder, "INBOX") {
			if _, err := os.Stat(c.Path); err == nil {
				return true
			}
		}
	}
	return false
}

func (m *mailModel) archiveItem(s *mailItem) tea.Cmd {
	if s == nil {
		return nil
	}
	res, err := m.archiveOne(s)
	switch {
	case errors.Is(err, archive.ErrNotFound):
		m.setFlash("not in the Inbox", false)
		return nil
	case err != nil:
		m.setFlash("archive: "+err.Error(), true)
	default:
		m.setFlash("archived: "+s.Subject, false)
	}
	m.reload()
	return m.pushArchived(res)
}

// archiveOne archives a mail (logged), without reloading the list.
func (m *mailModel) archiveOne(s *mailItem) ([]archive.Result, error) {
	ev := m.event(s, actlog.Archive)
	var res []archive.Result
	var err error
	if s.ID != "" {
		res, err = archive.Archive(m.cfg, "<"+s.ID+">")
	} else if s.acct != nil {
		var r archive.Result
		r, err = archive.ArchiveFile(m.cfg, s.acct, s.Path)
		res = append(res, r)
	}
	if err == nil {
		m.logAction(ev)
	}
	return res, err
}

// pushArchived syncs the folders archiving changed.
func (m *mailModel) pushArchived(res []archive.Result) tea.Cmd {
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
	v := m.view()
	if m.helpOn {
		v = overlay(v, m.helpModal(), m.width, m.height)
	} else if m.actOn {
		v = overlay(v, m.actMenu(), m.width, m.height)
	} else if title, body, keys := m.confirmText(); title != "" {
		v = overlay(v, m.confirmBox(title, body, keys), m.width, m.height)
	}
	return v
}

func (m *mailModel) view() string {
	if m.pick {
		return m.pickTx() + m.pickView()
	}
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
	info := fmt.Sprintf(" Inbox: %d messages (%d unread, %d important)", len(m.all), nUnread, nImp)
	if m.query != "" {
		shown := m.query
		if m.searchTyped != "" {
			shown = m.searchTyped
			if m.searchLabel != "" {
				shown += " in " + m.searchLabel
			}
		}
		info = fmt.Sprintf(" Search: %s · %d found", shown, len(m.results))
		if m.queryTitle != "" {
			n := m.total
			if n < len(m.results) {
				n = len(m.results)
			}
			info = fmt.Sprintf(" %s: %d messages", m.queryTitle, n)
			if m.opening {
				info = " " + m.queryTitle
			} else if m.counting || n == math.MaxInt {
				info = fmt.Sprintf(" %s: %d messages loaded, more as you scroll", m.queryTitle, len(m.results))
			} else if m.paged < n {
				info += fmt.Sprintf(" (%d loaded, more as you scroll)", len(m.results))
			}
		}
	}
	if m.unreadOnly {
		info += " · unread only"
	}
	sumView := m.sumOn()
	if m.triage && m.reading && m.sum != nil {
		info = m.triageTitle()
	}
	if sumView {
		info = m.sumTitle()
	}
	title := ansi.Truncate(muBar.Render("───[")+muBarHi.Render(info+" ")+muBar.Render("]"), m.width, "")
	var b strings.Builder
	b.WriteString(m.pendingTx)
	b.WriteString(title + muBar.Render(strings.Repeat("─", max(0, m.width-ansi.StringWidth(title)))) + "\n")

	var panel []string // the overview, under the list and the preview
	if sumView && !m.empty() {
		panel = m.sumPanel(m.mainWidth(), lh)
	}
	bh := lh - len(panel) // what is left for them
	m.bodyH = bh
	var right []string
	if m.comp != nil {
		right = m.compLines(pw)
	} else if m.attMode {
		right = m.attLines(pw)
	} else if m.sumSide() || (sumView && m.peek()) {
		if !sumView || m.sumHead == "" { // a group's title selected: no mail to show
			right = m.sumRight(pw, bh)
		}
	} else if s := m.selected(); s != nil && (m.reading || m.peek()) {
		right = m.previewLines(s, pw)
		m.scroll = min(m.scroll, max(0, len(right)-bh))
		right = right[m.scroll:]
	}
	var sumLines []string
	if sumView {
		sumLines = m.sumListLines(lw, bh)
	}
	var none []string
	if m.empty() {
		none = m.emptyLines(m.mainWidth(), lh)
	}
	split := m.comp == nil && (m.attMode || m.reading || m.peek())
	sep := muSep.Render("│")
	for r := 0; r < lh; r++ {
		if sw := m.sideWidth(); sw > 0 {
			b.WriteString(m.sideRow(r, sw) + muSideDiv.Render("│"))
		}
		if none != nil {
			b.WriteString(none[r] + "\n")
			continue
		}
		if r >= bh {
			b.WriteString(panel[r-bh] + "\n")
			continue
		}
		line := ""
		if r < len(right) {
			line = right[r]
		}
		if m.comp != nil || m.alone() {
			b.WriteString(fill(line, pw, muBase) + "\n")
			continue
		}
		left := muBase.Render(strings.Repeat(" ", lw))
		switch {
		case sumView:
			left = sumLines[r]
		case m.top+r < len(m.items):
			left = m.row(m.top+r, lw)
		}
		if !split {
			b.WriteString(left + "\n")
			continue
		}
		b.WriteString(left + muBase.Render(" ") + sep + muBase.Render(" ") + fill(line, pw, muBase) + "\n")
	}
	foot, fst := "", muBar
	if m.comp != nil {
		m.flash, m.flashErr = m.composeFoot()
	}
	if sumView && m.sideActive() && m.flash == "" { // the keys go to the sidebar
		b.WriteString(m.footLines(m.width, 1)[0])
		return b.String()
	}
	if sumView && m.comp == nil { // one line: what Y will do (or the message), ? on the right
		b.WriteString(m.sumFoot(m.width))
		return b.String()
	}
	if m.flash == "" {
		b.WriteString(strings.Join(m.footLines(m.width, 2), "\n"))
		return b.String()
	}
	if m.flash != "" {
		foot, fst = m.flash, muMsg
		if m.flashErr {
			fst = muErr
		}
	}
	foot = ansi.Truncate(clean(foot), m.width, "…")
	b.WriteString(fill(fst.Render(foot), m.width, fst) + "\n" + m.footLines(m.width, 1)[0]) // the message over the keys
	return b.String()
}

func (m *mailModel) row(i, w int) string {
	it := m.items[i]
	sel := i == m.cur && (m.sumHead == "" || !m.sumOn()) // a group's title selected instead
	selSt := muSel
	style := func(st lipgloss.Style) lipgloss.Style {
		if sel {
			return selSt
		}
		return st
	}
	dot := "  "
	if it.Unread {
		dot = "● "
	}
	if strings.ContainsRune(maildir.FlagsOf(filepath.Base(it.Path)), 'F') { // flagged (todo)
		dot = dot[:len(dot)-1] + "!"
		if !it.Unread {
			dot = " !"
		}
	}
	label := "bulk "
	switch {
	case it.folder != "":
		label = pad(ansi.Truncate(clean(it.folder), 7, "…"), 7) + " "
	case it.cat == newsletter.Important:
		label = "imp  "
	}
	labelSt := muRead
	if it.Unread {
		labelSt = muUnread
	}
	if m.inInbox() {
		if l, st, ok := m.sumLabel(&it); ok {
			label, labelSt = l, st
		}
	} else if m.oneFolder() { // the title names it
		label = ""
	}
	if m.sumOn() { // room for a check box and a step changed (✎todo)
		label = pad(label, 6)
	}
	when := it.Date.Format("01-02")
	if y, mo, d := it.Date.Date(); time.Now().Year() == y && time.Now().Month() == mo && time.Now().Day() == d {
		when = it.Date.Format("15:04")
	}
	textSt := muRead
	if it.Unread {
		textSt = muUnread
	}
	fromW := 16
	if w < 70 && !m.sumOn() { // a narrow list beside a mail: the subject gets the room
		label, fromW = "", 12
		if w < 45 {
			when, fromW = "", 10
		}
	}
	if when != "" {
		when += " "
	}
	segs := []struct {
		s  string
		st lipgloss.Style
	}{
		{dot, textSt},
		{label, labelSt},
		{when, textSt},
		{pad(fromName(it.From), fromW) + " ", textSt},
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
		line.WriteString(style(muBase).Render(strings.Repeat(" ", room)))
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
	field := func(k, v string, vs lipgloss.Style) {
		if v == "" {
			return
		}
		for j, l := range strings.Split(ansi.Wrap(clean(v), w-9, ""), "\n") {
			key := "         "
			if j == 0 {
				key = fmt.Sprintf("%-9s", k+":")
			}
			out = append(out, fill(vs.Render(key+l), w, muHdr))
		}
	}
	field("From", d.From, muFrom)
	field("To", d.To, muFrom)
	if d.Date > 0 {
		field("Date", time.Unix(d.Date, 0).Format("2006-01-02 15:04 Mon"), muSubj)
	}
	field("Account", it.Account, muOther)
	field("Subject", d.Subject, muSubj)
	why := string(it.cat)
	if it.why != "" {
		why += " · " + it.why
	}
	field("Triage", why, muOther)
	out = append(out, "")
	if len(names) > 0 {
		out = append(out, attPanel(msginfo.Attachments(data), w)...)
	}
	if m.rich {
		if h, _ := msginfo.HTML(data); h != "" {
			r := m.renders[m.renderKey(it, w)]
			switch {
			case r == nil || r.busy:
				return append(out, muRead.Render("rendering…")) // not cached: redrawn when done
			case r.err == nil:
				for i := 0; i < r.rows; i++ {
					out = append(out, kittyimg.Row(r.id, i, r.cols))
				}
				if !m.remoteOn(it.Path) {
					out = append(out, muRead.Render("remote images are off · I loads them for this mail"))
				}
				m.preview[it.Path] = out
				return out
			case errors.Is(r.err, errBlankRender):
				out = append(out, muRead.Render(ansi.Truncate("the HTML version came out empty, shown as text · O opens it in the browser", w, "…")))
			default:
				out = append(out, muErr.Render(ansi.Truncate("render: "+clean(r.err.Error()), w, "…")))
			}
		}
	}
	body := strings.ReplaceAll(d.Body, "\r", "")
	if h, main := msginfo.HTML(data); (main || m.htmlView) && h != "" && m.w3m != "" {
		if t, err := w3mDump(m.w3m, h, w); err == nil && strings.TrimSpace(t) != "" {
			body = t
		}
	}
	blank, sig := 0, false
	for _, l := range strings.Split(body, "\n") {
		l = strings.TrimRight(clean(strings.ReplaceAll(l, "\t", "    ")), " ")
		if l == "--" {
			sig = true
		}
		if l == "" { // at most one blank line in a row
			if blank++; blank > 1 {
				continue
			}
			out = append(out, "")
			continue
		}
		blank = 0
		st := muBase
		switch {
		case sig:
			st = muSig
		case strings.HasPrefix(l, ">"):
			st = muQuote
		}
		for _, wl := range strings.Split(ansi.Wrap(l, w, ""), "\n") {
			out = append(out, st.Render(wl))
		}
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

// --- attachments ---

func (m *mailModel) attKey(k string) (tea.Model, tea.Cmd) {
	m.flash, m.flashErr = "", false
	switch k {
	case "ctrl+c":
		return m, tea.Quit
	case "q", "a", "v", "esc", "h", "left":
		m.attMode, m.atts = false, nil
	case "j", "down":
		m.attCur = min(m.attCur+1, len(m.atts)-1)
	case "k", "up":
		m.attCur = max(m.attCur-1, 0)
	case "enter", "l", "right":
		a := m.atts[m.attCur]
		p, err := m.writeTemp(attName(a, m.attCur), a.Data)
		if err == nil {
			err = m.openFn(p)
		}
		if err != nil {
			m.setFlash("open: "+err.Error(), true)
		} else {
			m.setFlash("opened "+filepath.Base(p), false)
		}
	case "s":
		a := m.atts[m.attCur]
		p, err := saveUnique(m.saveDir, attName(a, m.attCur), a.Data)
		if err != nil {
			m.setFlash("save: "+err.Error(), true)
		} else {
			m.setFlash("saved "+p, false)
		}
	}
	return m, nil
}

func (m *mailModel) attLines(w int) []string {
	out := []string{attHead(len(m.atts), "j/k · enter: open · s: save · a: back", w), ""}
	for i, a := range m.atts {
		line := attRow(a, i, w)
		if i == m.attCur {
			line = muSel.Render(ansi.Strip(line) + strings.Repeat(" ", max(0, w-ansi.StringWidth(line))))
		}
		out = append(out, line)
	}
	return out
}

// browserHTML is the mail's HTML version as a page for the browser:
// UTF-8 said, attached images (cid:) inlined; "" if it has none.
func browserHTML(data []byte) string {
	h, _ := msginfo.HTML(data)
	if h == "" {
		return ""
	}
	h = inlineCIDs(h, msginfo.Attachments(data))
	if !strings.Contains(strings.ToLower(h[:min(len(h), 1024)]), "charset") {
		h = `<meta charset="utf-8">` + h // decoded to UTF-8 already
	}
	return h
}

// mailAtts: the a list, as neomutt's: the HTML version first (enter opens
// it in the browser), then the files.
func mailAtts(data []byte) []msginfo.Attachment {
	atts := msginfo.Attachments(data)
	if h := browserHTML(data); h != "" {
		atts = append([]msginfo.Attachment{{Name: "message.html", Type: "text/html", Inline: true, Data: []byte(h)}}, atts...)
	}
	return atts
}

// attPanel: the mail's attachments as neomutt's attachment menu lists
// them, drawn under the headers of an open mail.
func attPanel(atts []msginfo.Attachment, w int) []string {
	if len(atts) == 0 {
		return nil
	}
	out := []string{attHead(len(atts), "a: open / save", w)}
	for i, a := range atts {
		out = append(out, attRow(a, i, w))
	}
	return append(out, muSep.Render(strings.Repeat("┄", w)), "")
}

func attHead(n int, keys string, w int) string {
	head := fmt.Sprintf(" %d attachments", n)
	if n == 1 {
		head = " 1 attachment"
	}
	return fill(muAttach.Render(head)+muRead.Render("  "+keys), w, muBase)
}

// attRow: "A  1  name  [type, size]" (I: shown inside the mail, A: attached),
// as neomutt's attachment menu.
func attRow(a msginfo.Attachment, i, w int) string {
	disp := "A"
	if a.Inline {
		disp = "I"
	}
	info := "[" + a.Type + ", " + humanSize(len(a.Data)) + "]"
	nw := max(8, w-ansi.StringWidth(info)-10)
	name := ansi.Truncate(clean(attName(a, i)), nw, "…")
	return muRead.Render(fmt.Sprintf(" %s %2d  ", disp, i+1)) + muSubj.Render(pad(name, nw)) + " " + muRead.Render(ansi.Truncate(info, max(0, w-nw-8), "…"))
}

// attName is a safe file name for attachment i.
func attName(a msginfo.Attachment, i int) string {
	n := clean(strings.ReplaceAll(a.Name, "\\", "/"))
	n = strings.TrimLeft(filepath.Base(n), ".")
	if n == "" || n == "/" {
		n = fmt.Sprintf("attachment-%d", i+1)
		if a.Type == "message/rfc822" {
			n += ".eml"
		} else if exts, _ := mime.ExtensionsByType(a.Type); len(exts) > 0 {
			n += exts[0]
		}
	}
	return n
}

// writeTemp writes data to a fresh private temp directory.
func (m *mailModel) writeTemp(name string, data []byte) (string, error) {
	base := filepath.Join(os.TempDir(), "mailsync-open")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(base, "")
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, name)
	return p, os.WriteFile(p, data, 0o600)
}

// saveUnique writes data as dir/name, or name-2, name-3... if taken.
func saveUnique(dir, name string, data []byte) (string, error) {
	if dir == "" {
		return "", errors.New("no save directory")
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; i < 1000; i++ {
		p := filepath.Join(dir, name)
		if i > 1 {
			p = filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, i, ext))
		}
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(data)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return p, err
	}
	return "", errors.New("too many files named " + name)
}

func humanSize(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d B", n)
}

// w3mDump renders HTML as text w cells wide.
func w3mDump(w3m, html string, w int) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, w3m, "-dump", "-T", "text/html", "-I", "UTF-8", "-O", "UTF-8", "-cols", fmt.Sprint(w))
	cmd.Stdin = strings.NewReader(html)
	out, err := cmd.Output()
	return string(out), err
}

// --- inline HTML rendering ---

type rendered struct {
	id         uint32
	cols, rows int
	busy       bool
	err        error
}

// findRenderer finds mailsync-html next to this binary or in PATH.
func findRenderer() string {
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "mailsync-html")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	p, _ := exec.LookPath("mailsync-html")
	return p
}

func (m *mailModel) renderKey(it *mailItem, w int) string {
	return fmt.Sprintf("%s|%d|%v", it.ID+"\x00"+it.Account, w, m.remoteOn(it.Path))
}

// dropRenders forgets every rendered image (and frees it in the terminal).
func (m *mailModel) dropRenders() {
	for k, r := range m.renders {
		if r.id != 0 {
			m.pendingTx += kittyimg.Delete(r.id)
		}
		delete(m.renders, k)
	}
	m.preview = map[string][]string{}
}

// renderCmd starts rendering the selected message's HTML if needed.
func (m *mailModel) renderCmd() tea.Cmd {
	s := m.selected()
	if !m.rich || m.attMode || !(m.reading || m.peek()) || m.comp != nil || s == nil {
		return nil
	}
	w := m.previewWidth()
	key := m.renderKey(s, w)
	if m.renders[key] != nil {
		return nil
	}
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return nil
	}
	h, _ := msginfo.HTML(data)
	if h == "" {
		return nil
	}
	if len(m.renders) > 40 {
		m.dropRenders()
	}
	m.renders[key] = &rendered{cols: w, busy: true}
	h = inlineCIDs(h, msginfo.Attachments(data))
	renderer, remote := m.renderer, m.remoteOn(s.Path)
	cellW, cellH := m.cellW, m.cellH
	return func() tea.Msg {
		file, rows, err := renderHTML(renderer, h, w, cellW, cellH, remote)
		return mailRender{key: key, file: file, rows: rows, err: err}
	}
}

// inlineCIDs turns cid: links to attached images into data: URLs.
func inlineCIDs(h string, atts []msginfo.Attachment) string {
	for _, a := range atts {
		if a.CID == "" || !strings.HasPrefix(a.Type, "image/") {
			continue
		}
		h = strings.ReplaceAll(h, "cid:"+a.CID, "data:"+a.Type+";base64,"+base64.StdEncoding.EncodeToString(a.Data))
	}
	return h
}

// renderScale: device pixels per CSS pixel for a mail width px wide. Mail
// text is drawn about as big as the terminal's (a row ≈ 14 CSS pixels:
// ~1.7 for a 10pt font on a Retina screen), but the layout keeps at least
// 600 CSS pixels, the width most HTML mail is made for.
func renderScale(width, cellH int) float64 {
	s := float64(cellH) / 14
	if fit := float64(width) / 600; s > fit {
		s = fit
	}
	return min(max(s, 1), 4)
}

// renderHTML renders h to a PNG cols cells wide, returning the file (named
// for kitty's t=t transfer, which deletes it) and its height in cells.
func renderHTML(renderer, h string, cols, cellW, cellH int, remote bool) (string, int, error) {
	args := []string{"--width", fmt.Sprint(cols * cellW), "--scale", fmt.Sprintf("%.2f", renderScale(cols*cellW, cellH)),
		"--max-height", fmt.Sprint(kittyimg.MaxRows * cellH)}
	if remote {
		args = append(args, "--remote")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, renderer, args...)
	cmd.Stdin = strings.NewReader(h)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	f, err := os.CreateTemp("", "mailsync-tty-graphics-protocol-*.png")
	if err != nil {
		return "", 0, err
	}
	cmd.Stdout = f
	err = cmd.Run()
	f.Close()
	if err != nil {
		os.Remove(f.Name())
		if s := strings.TrimSpace(stderr.String()); s != "" {
			err = errors.New(s)
		}
		return "", 0, err
	}
	pf, err := os.Open(f.Name())
	if err != nil {
		return "", 0, err
	}
	img, err := png.Decode(pf)
	pf.Close()
	if err == nil && blank(img) {
		err = errBlankRender
	}
	if err != nil {
		os.Remove(f.Name())
		return "", 0, err
	}
	rows := min(kittyimg.MaxRows, (img.Bounds().Dy()+cellH-1)/cellH)
	return f.Name(), rows, nil
}

// errBlankRender: mailsync-html succeeded but drew nothing, as it does for
// some layouts it can't handle. The mail is then shown as text.
var errBlankRender = errors.New("the picture is empty")

// blank reports whether img holds neither text nor pictures: at most
// backgrounds and lines. Smoothed letters alone have more than 3 colours.
func blank(img image.Image) bool {
	seen := make(map[color.Color]bool, 4)
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if seen[img.At(x, y)] = true; len(seen) > 3 {
				return false
			}
		}
	}
	return true
}

// remoteOn: whether the mail at path loads remote content (the I key
// overrides mail.remote_images per mail).
func (m *mailModel) remoteOn(path string) bool {
	if on, ok := m.remote[path]; ok {
		return on
	}
	return m.cfg.Mail.RemoteImages
}

// --- search ---

// search queries the full-text index (with semantic search when it is set
// up, as mailsync search does).
func (m *mailModel) search(q string, newest bool) tea.Cmd {
	if !newest && m.searchAI {
		return nil // AI mode's list: the question is no search
	}
	sortNew := m.searchNewest
	return func() tea.Msg {
		x, err := m.openIndex()
		if err == nil && !newest {
			// Loading the semantic model can take a moment: only for
			// typed searches, and off the UI goroutine.
			m.embOnce.Do(func() {
				if e, err := loadEmbedder(m.cfg); err == nil && e != nil {
					x.Embedder = e
				}
				useContexts(m.cfg, x)
			})
		}
		if err != nil {
			return mailFound{query: q, err: err}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		total := -1
		var rs []index.Result
		if newest { // a folder: first page, newest first
			rs, err = x.Page(ctx, q, 0, pageSize)
			if err == nil {
				its := toItems(rs)
				return mailFound{query: q, results: its, total: len(its), read: len(rs)}
			}
		} else {
			rs, err = x.SearchSorted(ctx, q, 300, sortNew)
		}
		if err != nil {
			return mailFound{query: q, err: err}
		}
		return mailFound{query: q, results: toItems(rs), total: total}
	}
}

// countCmd counts the open folder's mail; its first page is up already.
func (m *mailModel) countCmd() tea.Cmd {
	q := m.query
	return func() tea.Msg {
		x, err := m.openIndex()
		if err != nil {
			return mailCount{query: q, err: err}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		n, _, err := x.CountQuery(ctx, q)
		return mailCount{query: q, total: n, err: err}
	}
}

// pageSize is how many messages of a folder are loaded at a time.
const pageSize = 500

// moreCmd loads the next page of the open folder when the cursor gets
// near the end of what is loaded.
func (m *mailModel) moreCmd() tea.Cmd {
	if m.query == "" || m.queryTitle == "" || m.loading || m.counting || m.total <= m.paged ||
		m.cur < len(m.items)-100 {
		return nil
	}
	m.loading = true
	q, off := m.query, m.paged
	return func() tea.Msg {
		x, err := m.openIndex()
		if err != nil {
			return mailFound{query: q, offset: off, err: err}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		rs, err := x.Page(ctx, q, off, pageSize)
		if err != nil {
			return mailFound{query: q, offset: off, err: err}
		}
		return mailFound{query: q, offset: off, results: toItems(rs), read: len(rs)}
	}
}

// toItems turns index results into list items, skipping files that moved
// since they were indexed.
func toItems(rs []index.Result) []mailItem {
	out := make([]mailItem, 0, len(rs))
	for _, r := range rs {
		if _, err := os.Stat(r.Path); err != nil {
			continue
		}
		out = append(out, mailItem{Message: inbox.Message{ID: strings.Trim(r.MessageID, "<>"), Subject: r.Subject,
			From: r.From, Date: r.Date, Account: r.Account, Unread: !strings.ContainsRune(r.Flags, 'S'), Path: r.Path},
			folder: shortFolder(r.Folder)})
	}
	return out
}

// shortFolder names a folder for the 5-cell label: inbox, sent, all, ...
func shortFolder(f string) string {
	f = strings.TrimPrefix(strings.TrimPrefix(f, "[Gmail]/"), "[Gmail].")
	switch strings.ToLower(f) {
	case "inbox":
		return "inbox"
	case "all mail":
		return "all"
	case "sent mail", "sent", "sent items":
		return "sent"
	}
	return f
}

// --- sidebar ---

type sideEntry struct {
	label         string
	indent        int
	query         string // index query listing it ("" = the live Inbox)
	header        bool   // an account
	total, unread int
}

// openIndex opens the search index once (off the UI goroutine).
func (m *mailModel) openIndex() (*index.Index, error) {
	m.idxOnce.Do(func() { m.idx, m.idxErr = index.OpenRead(m.cfg.Index.Path) })
	return m.idx, m.idxErr
}

// sideViews are the cross-account entries, like neomutt's named mailboxes.
var sideViews = []struct{ label, query, count string }{
	{"Unread", "is:unread", "is:unread"},
	{"Starred", "is:flagged", "is:flagged"},
	{"Sent", "folder:sent", "folder:sent"},
	{"All Mail", "after:1970-01-01", ""}, // counted without a date range (uses the covering index)
}

// loadSide counts the views and lists every folder from the index.
func (m *mailModel) loadSide() tea.Cmd {
	return func() tea.Msg {
		x, err := m.openIndex()
		if err != nil {
			return mailSide{err: err}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		es := []sideEntry{{label: "Inbox"}}
		for _, v := range sideViews {
			n, u, err := x.CountQuery(ctx, v.count)
			if err != nil {
				return mailSide{err: err}
			}
			es = append(es, sideEntry{label: v.label, query: v.query, total: n, unread: u})
		}
		fs, err := x.Folders(ctx)
		if err != nil {
			return mailSide{err: err}
		}
		acct := ""
		for _, f := range fs {
			if f.Account != acct {
				acct = f.Account
				es = append(es, sideEntry{label: acct, query: "account:" + quoteTerm(acct), header: true})
			}
			es = append(es, sideEntry{label: folderLabel(f.Folder), indent: 1, total: f.Total, unread: f.Unread,
				query: "account:" + quoteTerm(f.Account) + " folder:" + quoteTerm(f.Folder)})
		}
		return mailSide{entries: es}
	}
}

func quoteTerm(s string) string {
	if strings.ContainsAny(s, " \t\"") {
		return `"` + strings.ReplaceAll(s, `"`, "") + `"`
	}
	return s
}

// folderLabel shortens a local folder name: "[Gmail].Sent Mail" -> "Sent Mail".
func folderLabel(f string) string {
	for _, p := range []string{"[Gmail].", "[Gmail]/", "[Google Mail].", "[Google Mail]/"} {
		f = strings.TrimPrefix(f, p)
	}
	return f
}

func (m *mailModel) backToInbox() {
	m.query, m.queryTitle, m.results, m.sideOpen = "", "", nil, 0
	m.searchNewest, m.searchAI, m.opening = false, false, false
	m.searchTyped, m.searchScope, m.searchLabel = "", "", ""
	m.cur, m.top = 0, 0
	m.filter()
}

// openSide shows sidebar entry i in the list.
func (m *mailModel) openSide(i int) tea.Cmd {
	if i < 0 || i >= len(m.side) {
		return nil
	}
	e := m.side[i]
	m.sideOpen = i
	m.reading, m.triage, m.attMode, m.scroll = false, false, false, 0 // the folder's list, not its first mail opened (and marked read)
	if e.query == "" {
		m.backToInbox()
		return m.readLater()
	}
	m.query, m.queryTitle, m.results = e.query, e.label, nil
	m.searchNewest, m.searchAI = false, false
	m.searchTyped, m.searchScope, m.searchLabel = "", "", ""
	m.cur, m.top = 0, 0
	m.filter()
	m.opening = true
	return m.search(e.query, true)
}

// oneFolder: the list is a single folder, named in the title.
func (m *mailModel) oneFolder() bool {
	return m.queryTitle != "" && strings.Contains(m.query, "folder:")
}

// sideActive: the keys go to the sidebar, and it is on screen.
func (m *mailModel) sideActive() bool { return m.sideFocus && m.sideWidth() > 0 }

// enterSide moves the keys into the sidebar, on the folder open, showing
// it first when it is hidden.
func (m *mailModel) enterSide() tea.Cmd {
	if m.width < 80 {
		m.setFlash("the sidebar needs 80 columns (c: change folder)", false)
		return nil
	}
	m.sideFocus = true
	m.sideCur = min(max(0, m.sideOpen), max(0, len(m.side)-1))
	m.sideScroll()
	if m.sideOn {
		return nil
	}
	m.sideOn = true
	m.preview = map[string][]string{}
	return m.loadSide()
}

func (m *mailModel) hideSide() {
	m.sideOn, m.sideFocus = false, false
	m.preview = map[string][]string{}
}

// sideScroll keeps the sidebar's cursor in sight.
func (m *mailModel) sideScroll() {
	lh := m.listHeight()
	if m.sideCur < m.sideTop {
		m.sideTop = m.sideCur
	} else if m.sideCur >= m.sideTop+lh {
		m.sideTop = m.sideCur - lh + 1
	}
}

func (m *mailModel) sideKey(k string) (tea.Model, tea.Cmd) {
	m.flash, m.flashErr = "", false
	switch k {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "j", "down", "ctrl+n":
		m.sideCur = max(0, min(m.sideCur+1, len(m.side)-1))
	case "k", "up", "ctrl+p":
		m.sideCur = max(m.sideCur-1, 0)
	case "g", "home":
		m.sideCur = 0
	case "G", "end":
		m.sideCur = max(0, len(m.side)-1)
	case "enter", "l", "right", " ":
		m.sideFocus = false
		return m, m.openSide(m.sideCur)
	case "tab", "esc", "h", "left":
		m.sideFocus = false
	case "B":
		m.hideSide()
	case "?":
		m.helpOn = true
	}
	m.sideScroll()
	return m, nil
}

// sideRow draws row r of the sidebar, w cells wide.
func (m *mailModel) sideRow(r, w int) string {
	i := m.sideTop + r
	if i >= len(m.side) {
		if len(m.side) == 0 && r == 0 {
			return muSide.Render(pad(" loading…", w))
		}
		return muSide.Render(strings.Repeat(" ", w))
	}
	e := m.side[i]
	total, unread := e.total, e.unread
	if e.query == "" { // the live Inbox
		total, unread = len(m.all), 0
		for _, it := range m.all {
			if it.Unread {
				unread++
			}
		}
	}
	name := strings.Repeat("  ", e.indent) + e.label
	if unread > 0 {
		name += fmt.Sprintf(" [%d]", unread)
	}
	right := ""
	if !e.header {
		right = fmt.Sprint(total)
	}
	name = ansi.Truncate(" "+name, max(1, w-len(right)-1), "…")
	line := name + strings.Repeat(" ", max(0, w-ansi.StringWidth(name)-len(right))) + right
	st := muSide
	switch {
	case m.sideActive() && i == m.sideCur:
		st = muSideCur
	case i == m.sideOpen:
		st = muSideOpen
	case unread > 0:
		st = muSideNew
	case e.header:
		st = muSideHead
	}
	return st.Render(clean(line))
}

// --- folder picker (C) ---

// pickTx: pending kitty transmissions still go out while the picker hides
// the preview.
func (m *mailModel) pickTx() string { return m.pendingTx }

// pickMatches lists the sidebar entries matching the filter, unread first
// (each group in sidebar order), as indexes into m.side.
func (m *mailModel) pickMatches() []int {
	q := strings.ToLower(strings.TrimSpace(string(m.pickInput)))
	var unread, rest []int
	for i, e := range m.side {
		if q != "" && !strings.Contains(strings.ToLower(m.pickName(i)), q) {
			continue
		}
		if e.unread > 0 || (e.query == "" && m.inboxUnread() > 0) {
			unread = append(unread, i)
		} else {
			rest = append(rest, i)
		}
	}
	return append(unread, rest...)
}

func (m *mailModel) inboxUnread() int {
	n := 0
	for _, it := range m.all {
		if it.Unread {
			n++
		}
	}
	return n
}

// pickName is an entry's full name: account folders as "account/folder".
func (m *mailModel) pickName(i int) string {
	e := m.side[i]
	if e.indent == 0 {
		return e.label
	}
	for j := i - 1; j >= 0; j-- {
		if m.side[j].header {
			return m.side[j].label + "/" + e.label
		}
	}
	return e.label
}

func (m *mailModel) pickKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	n := len(m.pickMatches())
	if m.pickTyping {
		switch msg.Type {
		case tea.KeyEsc:
			m.pickTyping = false // keep the filter, move through the list
		case tea.KeyEnter:
			return m.pickOpen()
		case tea.KeyBackspace:
			if len(m.pickInput) > 0 {
				m.pickInput = m.pickInput[:len(m.pickInput)-1]
			}
			m.pickSel = 0
		case tea.KeyCtrlU:
			m.pickInput, m.pickSel = nil, 0
		case tea.KeyUp, tea.KeyCtrlP:
			m.pickSel = max(m.pickSel-1, 0)
		case tea.KeyDown, tea.KeyCtrlN:
			m.pickSel = max(min(m.pickSel+1, n-1), 0)
		case tea.KeySpace:
			m.pickInput, m.pickSel = append(m.pickInput, ' '), 0
		case tea.KeyRunes:
			m.pickInput, m.pickSel = append(m.pickInput, msg.Runes...), 0
		case tea.KeyCtrlC:
			return m, tea.Quit
		}
		return m, nil
	}
	switch k {
	case "j", "down", "ctrl+n":
		m.pickSel = max(min(m.pickSel+1, n-1), 0)
	case "k", "up", "ctrl+p":
		m.pickSel = max(m.pickSel-1, 0)
	case "g", "home":
		m.pickSel = 0
	case "G", "end":
		m.pickSel = max(n-1, 0)
	case "i", "a", "/":
		m.pickTyping = true
	case "enter", "l", "right":
		return m.pickOpen()
	case "q", "esc", "C":
		m.pick = false
	case "ctrl+c":
		return m, tea.Quit
	}
	return m, nil
}

func (m *mailModel) pickOpen() (tea.Model, tea.Cmd) {
	ms := m.pickMatches()
	m.pick, m.pickTyping = false, false
	if m.pickSel < 0 || m.pickSel >= len(ms) {
		return m, nil
	}
	i := ms[m.pickSel]
	m.sideCur = i
	return m, m.openSide(i)
}

func (m *mailModel) pickView() string {
	boxW := min(60, max(30, m.width-8))
	inner := boxW - 4 // inside the padding
	var b strings.Builder
	b.WriteString(muSideHead.Render("change folder") + "\n\n")
	prompt := string(m.pickInput)
	switch {
	case m.pickTyping:
		prompt = "/ " + prompt + "█"
	case prompt == "":
		prompt = "/ i or / to filter…"
	default:
		prompt = "/ " + prompt
	}
	b.WriteString(muSide.Render(ansi.Truncate(prompt, inner, "…")) + "\n\n")
	ms := m.pickMatches()
	rows := max(min(len(ms), m.height-12), 3)
	switch {
	case len(m.side) == 0:
		b.WriteString(muSide.Render("loading…") + "\n")
	case len(ms) == 0:
		b.WriteString(muSide.Render("no matching folders") + "\n")
	}
	start := 0
	if m.pickSel >= rows {
		start = m.pickSel - rows + 1
	}
	for j := start; j < min(start+rows, len(ms)); j++ {
		i := ms[j]
		e := m.side[i]
		unread, total := e.unread, e.total
		if e.query == "" {
			unread, total = m.inboxUnread(), len(m.all)
		}
		name := m.pickName(i)
		if unread > 0 {
			name += fmt.Sprintf(" [%d]", unread)
		}
		right := ""
		if !e.header {
			right = fmt.Sprint(total)
		}
		name = ansi.Truncate(clean(name), max(1, inner-len(right)-1), "…")
		line := name + strings.Repeat(" ", max(1, inner-ansi.StringWidth(name)-len(right))) + right
		st := muSide
		switch {
		case j == m.pickSel:
			st = muSideCur
		case unread > 0:
			st = muUnread
		}
		b.WriteString(st.Render(line) + "\n")
	}
	hint := "j/k move · enter open · i or / filter · q close"
	if m.pickTyping {
		hint = "type to filter · enter open · esc back to the list"
	}
	b.WriteString("\n" + muRead.Render(hint))
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(c("8")).
		BorderBackground(c("233")).Background(c("233")).Padding(1, 2).Width(boxW).Render(b.String())
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, box,
		lipgloss.WithWhitespaceBackground(c("233")))
}

// --- mark a whole folder read (A outside the Inbox) ---

type bulkRead struct {
	title string
	paths []string
	accts map[string]bool
	where map[string]int // "account/folder" -> how many
}

// findUnread lists every unread message a query matches (each copy the
// index knows, in any folder), newest first.
func findUnread(ctx context.Context, x *index.Index, q string) (*bulkRead, error) {
	rs, err := x.SearchSorted(ctx, q+" is:unread", 0, true) // 0: all, no snippets
	if err != nil {
		return nil, err
	}
	b := &bulkRead{accts: map[string]bool{}, where: map[string]int{}}
	for _, r := range rs {
		if strings.ContainsRune(r.Flags, 'S') {
			continue
		}
		b.paths = append(b.paths, r.Path)
		b.accts[r.Account] = true
		b.where[r.Account+"/"+r.Folder]++
	}
	return b, nil
}

// setSeen adds the seen flag to each file (a rename, like any mail
// client); files that moved since they were indexed are skipped.
func setSeen(paths []string) (n, skipped int) {
	for _, p := range paths {
		flags := maildir.FlagsOf(filepath.Base(p))
		if strings.ContainsRune(flags, 'S') {
			continue
		}
		if _, err := maildir.RenameFlags(p, maildir.NormFlags(flags+"S")); err != nil {
			skipped++
			continue
		}
		n++
	}
	return n, skipped
}

// findUnread lists every unread message the open folder or search
// matches (not just the ones loaded), for a y/n question.
func (m *mailModel) findUnread() tea.Cmd {
	q, title := m.query, m.queryTitle
	if title == "" {
		title = "“" + q + "”"
	}
	return func() tea.Msg {
		x, err := m.openIndex()
		if err != nil {
			return mailBulkFound{err: err}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		b, err := findUnread(ctx, x, q)
		if err != nil {
			return mailBulkFound{err: err}
		}
		b.title = title
		return mailBulkFound{b: b}
	}
}

// markAllRead sets the seen flag on every file (renaming it, like any
// mail client); the daemon pushes the flags to the server.
func markAllRead(b *bulkRead) tea.Cmd {
	return func() tea.Msg {
		n, skipped := setSeen(b.paths)
		var err error
		if skipped > 0 {
			err = fmt.Errorf("%d had moved (the next index update finds them)", skipped)
		}
		return mailBulkDone{n: n, accts: b.accts, err: err}
	}
}
