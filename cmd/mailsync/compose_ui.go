package main

import (
	"bytes"
	"context"
	"fmt"
	"github.com/drselump14/mailsync/internal/actlog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/drselump14/mailsync/internal/compose"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/maildir"
)

// composeState is a mail being written: the draft file is edited in the
// editor, then shown for review (y send, e edit again, d discard).
type composeState struct {
	path    string        // the draft file
	base    compose.Draft // reply headers the file does not hold
	draft   compose.Draft // as last edited
	orig    string        // the message replied to (flagged replied once sent)
	ev      *actlog.Event // reply/forward of a mail: logged once sent
	acct    string        // its account
	tmpDir  string        // forwarded attachments
	edited  bool          // edited at least once
	given   bool          // written by a mailto: link: worth sending unchanged
	err     string
	sending bool
	// Before the editor, as neomutt (askcc): To, Cc, Bcc and Subject are
	// asked one by one in the bottom line; tab completes addresses.
	ask       int // field asked (askTo..askSubject); askDone: past the prompts
	in        []rune
	matches   []index.Address
	matchI    int
	matchFrom string // the input before the completed address
	line      int    // where the editor puts the cursor
}

const (
	askTo = iota
	askCc
	askBcc
	askSubject
	askDone
)

var askNames = []string{"To", "Cc", "Bcc", "Subject"}

func (c *composeState) field(i int) *string {
	return []*string{&c.draft.To, &c.draft.Cc, &c.draft.Bcc, &c.draft.Subject}[i]
}

type (
	mailEdited struct{ err error }
	mailSent   struct {
		to  []string
		err error
	}
	mailAddrs struct {
		token   string
		matches []index.Address
	}
)

// identities are the accounts that can send, with their addresses.
func (m *mailModel) ownAddrs() []string {
	var out []string
	for i := range m.cfg.Accounts {
		if a := m.cfg.Accounts[i].FromAddr(); a != "" {
			out = append(out, strings.ToLower(a))
		}
	}
	return out
}

func (m *mailModel) account(name string) *config.Account {
	for i := range m.cfg.Accounts {
		if m.cfg.Accounts[i].Name == name {
			return &m.cfg.Accounts[i]
		}
	}
	return nil
}

func (m *mailModel) fromHeader(a *config.Account) string {
	addr := a.FromAddr()
	if addr == "" {
		return ""
	}
	if n := m.cfg.Mail.Name; n != "" {
		if strings.ContainsAny(n, `,;:<>@"()[]\.`) {
			n = `"` + strings.ReplaceAll(n, `"`, `\"`) + `"`
		}
		return n + " <" + addr + ">"
	}
	return addr
}

// startCompose starts a new mail (kind n), a reply (r), a reply to all
// (R) or a forward (f) of the selected message: the prompts, then the editor.
func (m *mailModel) startCompose(kind string) tea.Cmd {
	s := m.selected()
	var acct *config.Account
	if s != nil {
		acct = s.acct
		if acct == nil {
			acct = m.account(s.Account)
		}
	}
	if acct == nil || acct.FromAddr() == "" {
		for i := range m.cfg.Accounts {
			if m.cfg.Accounts[i].FromAddr() != "" {
				acct = &m.cfg.Accounts[i]
				break
			}
		}
	}
	if acct == nil {
		m.setFlash("no account to send from: set from: in an account's config", true)
		return nil
	}
	dir := stateFile(m.cfg, "drafts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		m.setFlash(err.Error(), true)
		return nil
	}
	stamp := time.Now().Format("20060102-150405")
	c := &composeState{path: filepath.Join(dir, stamp+".eml")}
	d := compose.Draft{From: m.fromHeader(acct)}
	line := 0 // the body
	if kind != "n" {
		if s == nil {
			m.setFlash("no message selected", true)
			return nil
		}
		data, err := os.ReadFile(s.Path)
		if err == nil {
			var o *compose.Original
			if o, err = compose.Read(data); err == nil {
				// answer from the address it was sent to
				if a := m.accountFor(o.Addresses()); a != nil {
					acct = a
					d.From = m.fromHeader(a)
				}
				switch kind {
				case "r", "R":
					d = o.Reply(d.From, kind == "R", m.ownAddrs())
					c.orig, c.acct = s.Path, s.Account
					line = d.BodyLine()
				case "f":
					c.tmpDir = filepath.Join(dir, stamp+"-attachments")
					d, err = o.Forward(d.From, c.tmpDir)
				}
			}
		}
		if err != nil {
			m.setFlash(err.Error(), true)
			return nil
		}
	}
	c.base, c.draft, c.line = d, d, line
	c.ask, c.in = askTo, []rune(d.To)
	m.comp = c
	return nil
}

// promptKey edits the asked field: enter goes on to the next one (the
// editor after Subject), tab completes an address, esc gives up.
func (m *mailModel) promptKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	c := m.comp
	k := msg.String()
	if k != "tab" {
		c.matches = nil
	}
	switch k {
	case "ctrl+c":
		return m, tea.Quit
	case "esc", "ctrl+g":
		m.discard()
		m.setFlash("cancelled", false)
	case "enter":
		v := strings.TrimSpace(string(c.in))
		if c.ask < askSubject {
			v = strings.TrimRight(v, ", ")
		}
		*c.field(c.ask) = v
		if c.ask == askTo && v == "" {
			m.discard()
			m.setFlash("No recipients specified.", false)
			return m, nil
		}
		if c.ask++; c.ask < askDone {
			c.in = []rune(*c.field(c.ask))
			return m, nil
		}
		return m, m.openEditor()
	case "tab":
		if c.ask == askSubject {
			break
		}
		if len(c.matches) > 0 { // again: the next match
			c.matchI = (c.matchI + 1) % len(c.matches)
			c.in = []rune(c.matchFrom + addrText(c.matches[c.matchI]))
			break
		}
		head, token := lastAddr(string(c.in))
		if len(token) < 2 {
			break
		}
		c.matchFrom = head
		return m, m.lookup(token)
	case "backspace", "ctrl+h":
		if len(c.in) > 0 {
			c.in = c.in[:len(c.in)-1]
		}
	case "ctrl+u":
		c.in = nil
	case "ctrl+w":
		s := strings.TrimRight(string(c.in), " ")
		if i := strings.LastIndexAny(s, " ,"); i >= 0 {
			c.in = []rune(s[:i+1])
		} else {
			c.in = nil
		}
	default:
		if msg.Type == tea.KeySpace {
			c.in = append(c.in, ' ')
		} else if msg.Type == tea.KeyRunes {
			c.in = append(c.in, msg.Runes...)
		}
	}
	return m, nil
}

// lastAddr splits "a@x, Bo" into "a@x, " and "Bo".
func lastAddr(s string) (head, token string) {
	i := strings.LastIndex(s, ",")
	head = s[:i+1]
	if i >= 0 {
		head += " "
	}
	return head, strings.TrimSpace(s[i+1:])
}

func addrText(a index.Address) string {
	if a.Name == "" || strings.EqualFold(a.Name, a.Email) {
		return a.Email
	}
	n := a.Name
	if strings.ContainsAny(n, `,;:<>@"()[]\.`) {
		n = `"` + strings.ReplaceAll(n, `"`, `\"`) + `"`
	}
	return n + " <" + a.Email + ">"
}

// lookup finds addresses for token in the index (in the background: it
// takes a moment on a big index).
func (m *mailModel) lookup(token string) tea.Cmd {
	m.comp.err = "looking up " + token + "…"
	open := m.openIndex
	return func() tea.Msg {
		x, err := open()
		if err != nil {
			return mailAddrs{token: token}
		}
		as, _ := x.Addresses(context.Background(), token, 10)
		return mailAddrs{token: token, matches: as}
	}
}

func (m *mailModel) gotAddrs(msg mailAddrs) {
	c := m.comp
	if c == nil || c.ask >= askDone {
		return
	}
	c.err = ""
	if _, token := lastAddr(string(c.in)); token != msg.token {
		return // typed on meanwhile
	}
	if len(msg.matches) == 0 {
		c.err = "no address matches " + msg.token
		return
	}
	c.matches, c.matchI = msg.matches, 0
	c.in = []rune(c.matchFrom + addrText(msg.matches[0]))
}

// openEditor writes the draft and opens it, the cursor in the text.
func (m *mailModel) openEditor() tea.Cmd {
	c := m.comp
	c.base = c.draft
	if c.line == 0 {
		c.line = c.draft.BodyLine()
	}
	if err := os.WriteFile(c.path, []byte(c.draft.Text()), 0o600); err != nil {
		m.discard()
		m.setFlash(err.Error(), true)
		return nil
	}
	return m.editFn(c.path, c.line)
}

// accountFor is the account whose address is among addrs.
func (m *mailModel) accountFor(addrs []string) *config.Account {
	for _, a := range addrs {
		for i := range m.cfg.Accounts {
			if f := m.cfg.Accounts[i].FromAddr(); f != "" && strings.EqualFold(f, a) {
				return &m.cfg.Accounts[i]
			}
		}
	}
	return nil
}

func (m *mailModel) editor() string {
	for _, e := range []string{m.cfg.Mail.Editor, os.Getenv("VISUAL"), os.Getenv("EDITOR")} {
		if e != "" {
			return e
		}
	}
	if _, err := exec.LookPath("nvim"); err == nil {
		return "nvim"
	}
	return "vi"
}

// edit runs the editor on the draft, the cursor on line.
func (m *mailModel) edit(path string, line int) tea.Cmd {
	ed := m.editor()
	args := []string{path}
	if strings.Contains(filepath.Base(strings.Fields(ed)[0]), "vi") { // vi, vim, nvim
		args = []string{fmt.Sprintf("+%d", line), path}
	}
	cmd := exec.Command("sh", append([]string{"-c", ed + ` "$@"`, "sh"}, args...)...)
	return tea.ExecProcess(cmd, func(err error) tea.Msg { return mailEdited{err} })
}

func (m *mailModel) edited(msg mailEdited) (tea.Model, tea.Cmd) {
	c := m.comp
	if c == nil {
		return m, nil
	}
	first := !c.edited
	c.edited, c.err = true, ""
	if msg.err != nil {
		c.err = "editor: " + msg.err.Error()
		return m, nil
	}
	text, err := os.ReadFile(c.path)
	if err != nil {
		c.err = err.Error()
		return m, nil
	}
	d, err := compose.Parse(string(text), c.base)
	if err != nil {
		c.err = err.Error()
		return m, nil
	}
	if first && (d.Empty() || !c.given && string(text) == c.base.Text()) { // quit without writing
		m.discard()
		m.setFlash("Aborted unmodified message.", false)
		return m, nil
	}
	c.draft = d
	c.err = m.check(d)
	return m, nil
}

// check reports what would stop the draft from being sent.
func (m *mailModel) check(d compose.Draft) string {
	if _, err := m.sender(d); err != nil {
		return err.Error()
	}
	if _, err := d.Recipients(); err != nil {
		return err.Error()
	}
	for _, p := range d.Attach {
		if _, err := os.Stat(p); err != nil {
			return "Attach: " + err.Error()
		}
	}
	return ""
}

// sender is the account that sends as the draft's From.
func (m *mailModel) sender(d compose.Draft) (*config.Account, error) {
	from, err := d.FromAddr()
	if err != nil {
		return nil, err
	}
	if a := m.accountFor([]string{from}); a != nil {
		return a, nil
	}
	return nil, fmt.Errorf("no account sends as %s (set from: in its config)", from)
}

func (m *mailModel) discard() {
	if c := m.comp; c != nil {
		os.Remove(c.path)
		if c.tmpDir != "" {
			os.RemoveAll(c.tmpDir)
		}
	}
	m.comp = nil
}

func (m *mailModel) composeKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	c := m.comp
	if c.ask < askDone {
		return m.promptKey(msg)
	}
	if c.sending || !c.edited {
		return m, nil
	}
	switch msg.String() {
	case "y":
		if c.err = m.check(c.draft); c.err != "" {
			return m, nil
		}
		a, _ := m.sender(c.draft)
		msg, err := c.draft.Build(time.Now())
		if err != nil {
			c.err = err.Error()
			return m, nil
		}
		rcpt, _ := c.draft.Recipients()
		c.sending = true
		send, cmd := m.sendFn, a.Sender()
		return m, func() tea.Msg { return mailSent{to: rcpt, err: send(cmd, rcpt, msg)} }
	case "e":
		return m, m.editFn(c.path, 2)
	case "d":
		m.discard()
		m.setFlash("draft discarded", false)
	case "ctrl+c":
		return m, tea.Quit
	}
	return m, nil
}

func (m *mailModel) sent(msg mailSent) (tea.Model, tea.Cmd) {
	c := m.comp
	if c == nil {
		return m, nil
	}
	c.sending = false
	if msg.err != nil {
		c.err = "not sent: " + msg.err.Error()
		return m, nil
	}
	orig, acct := c.orig, c.acct
	if c.ev != nil {
		m.logAction(*c.ev)
	}
	m.discard()
	to := msg.to[0]
	if len(msg.to) > 1 {
		to += fmt.Sprintf(" (+%d)", len(msg.to)-1)
	}
	m.setFlash("sent to "+to, false)
	if orig == "" {
		return m, nil
	}
	flags := maildir.FlagsOf(filepath.Base(orig))
	if strings.ContainsRune(flags, 'R') {
		return m, nil
	}
	if _, err := maildir.RenameFlags(orig, maildir.NormFlags(flags+"R")); err != nil {
		return m, nil // moved meanwhile: not worth an error after a send
	}
	m.reload()
	if m.query != "" {
		return m, tea.Batch(m.push(map[string]bool{acct: true}, ""), m.search(m.query, m.queryTitle != ""))
	}
	return m, m.push(map[string]bool{acct: true}, "")
}

// sendmail runs a sendmail-like command: recipients as arguments, the
// message on stdin.
func sendmail(command string, rcpt []string, msg []byte) error {
	cmd := exec.Command("sh", append([]string{"-c", command + ` -- "$@"`, "sh"}, rcpt...)...)
	cmd.Stdin = bytes.NewReader(msg)
	var errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &errb, &errb
	if err := cmd.Run(); err != nil {
		if s := strings.TrimSpace(errb.String()); s != "" {
			lines := strings.Split(s, "\n")
			return fmt.Errorf("%s: %s", strings.Fields(command)[0], lines[len(lines)-1])
		}
		return err
	}
	return nil
}

// compLines draws the draft in the message pane.
func (m *mailModel) compLines(w int) []string {
	c := m.comp
	d := c.draft
	var out []string
	field := func(k, v string, st lipgloss.Style) {
		if v == "" && k != "To" && k != "Subject" {
			return
		}
		for j, l := range strings.Split(ansi.Wrap(clean(v), max(10, w-9), ""), "\n") {
			key := "         "
			if j == 0 {
				key = fmt.Sprintf("%-9s", k+":")
			}
			out = append(out, fill(st.Render(key+l), w, muHdr))
		}
	}
	field("From", d.From, muFrom)
	field("To", d.To, muFrom)
	field("Cc", d.Cc, muFrom)
	field("Bcc", d.Bcc, muFrom)
	field("Subject", d.Subject, muSubj)
	if c.ask < askDone {
		if len(c.matches) > 0 {
			out = append(out, "", muSideHead.Render("tab: next address · enter: take it"))
			for i, a := range c.matches {
				st, mark := muBase, "  "
				if i == c.matchI {
					st, mark = muSel, "> "
				}
				out = append(out, st.Render(ansi.Truncate(mark+addrText(a), w, "…")))
			}
		}
		return out
	}
	for _, p := range d.Attach {
		size := "missing"
		if fi, err := os.Stat(p); err == nil {
			size = humanSize(int(fi.Size()))
		}
		field("Attach", filepath.Base(p)+" ("+size+")", muOther)
	}
	out = append(out, "")
	for _, l := range strings.Split(strings.TrimRight(d.Body, "\n"), "\n") {
		st := muBase
		if strings.HasPrefix(l, ">") {
			st = muQuote
		}
		for _, wl := range strings.Split(ansi.Wrap(clean(l), w, ""), "\n") {
			out = append(out, st.Render(wl))
		}
	}
	return out
}

// composeFoot is the footer while a draft is open.
func (m *mailModel) composeFoot() (string, bool) {
	c := m.comp
	if c.ask < askDone {
		p := askNames[c.ask] + ": " + string(c.in) + "█"
		if c.err != "" {
			p += "   " + c.err
		}
		return p, false
	}
	switch {
	case c.sending:
		return "sending…", false
	case c.err != "":
		return c.err + " · e:Edit  d:Discard", true
	case !c.edited:
		return "editing…", false
	}
	return "Send this mail? y:Send  e:Edit  d:Discard", false
}
