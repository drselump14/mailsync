// Package hooks runs the post-sync pipeline after syncs that changed mail:
//
//  1. on_new_mail rules: plugins and actions for matching new mail
//  2. notmuch: `notmuch new`, then `notmuch tag --batch` ([notmuch])
//  3. postsync commands ([postsync] commands)
//  4. new-mail notification via terminal-notifier ([postsync] notify)
//
// notmuch allows one writer at a time, so runs are serialized and, in the
// daemon, debounced across accounts.
package hooks

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/rules"
	"github.com/drselump14/mailsync/internal/syncer"
)

// Change is what one account's sync contributed.
type Change struct {
	Account string
	New     int             // all new messages
	Unseen  int             // unread new messages in notify folders
	Msgs    []syncer.NewMsg // details for (some of) them
}

type Runner struct {
	nm         config.Notmuch
	ps         config.Postsync
	seenPath   string        // notified Message-IDs ("" = no dedupe)
	ownApps    []string      // mailsync's own notifier (notifier/build.sh): where to look
	codeApps   []string      // the same for CodesNotifier
	stickyWait time.Duration // how long CodesNotifier may take
	log        *slog.Logger
	mu         sync.Mutex // one notmuch writer at a time
	trig       chan Change
	cfg        *config.Config // for rule actions (SetRules)
	rules      []*rules.Rule
}

// New builds the pipeline. stateDir holds the notified-message memory
// ("" disables dedupe).
func New(nm config.Notmuch, ps config.Postsync, stateDir string, log *slog.Logger) *Runner {
	r := &Runner{nm: nm, ps: ps, log: log, trig: make(chan Change, 64), stickyWait: 10 * time.Second}
	if stateDir != "" {
		r.seenPath = filepath.Join(stateDir, "notified.json")
	}
	r.ownApps = []string{filepath.Join("/Applications", OwnNotifier)}
	r.codeApps = []string{filepath.Join("/Applications", CodesNotifier)}
	if home, err := os.UserHomeDir(); err == nil {
		r.ownApps = append(r.ownApps, filepath.Join(home, ".local/state/mailsync", OwnNotifier))
		r.codeApps = append(r.codeApps, filepath.Join(home, ".local/state/mailsync", CodesNotifier))
	}
	return r
}

// fresh filters messages worth notifying: arrived recently (notify_max_age)
// and not notified before (Message-ID memory). It records them as notified.
func (r *Runner) fresh(c Change, seen *seenStore) (msgs []syncer.NewMsg, n int) {
	var maxAge time.Duration
	if r.ps.NotifyMaxAge != nil {
		maxAge = r.ps.NotifyMaxAge.Duration
	}
	for _, m := range c.Msgs {
		if maxAge > 0 && !m.Date.IsZero() && now().Sub(m.Date) > maxAge {
			continue
		}
		if seen != nil {
			k := msgKey(c.Account, m)
			if seen.has(k) {
				continue
			}
			seen.add(k)
		}
		msgs = append(msgs, m)
	}
	// Messages beyond the per-sync detail cap can't be filtered; count them.
	return msgs, len(msgs) + max(0, c.Unseen-len(c.Msgs))
}

func (r *Runner) Enabled() bool {
	return r != nil && (r.nm.Enabled || len(r.ps.Commands) > 0 || r.ps.NotifyEnabled() || len(r.rules) > 0)
}

func (r *Runner) NotmuchEnabled() bool { return r != nil && r.nm.Enabled }

// ChangeFrom builds a Change from a sync result.
func (r *Runner) ChangeFrom(account string, res syncer.Result) Change {
	msgs, n := res.NewUnseen(r.ps.NotifyFolders)
	return Change{Account: account, New: res.NewCount(), Unseen: n, Msgs: msgs}
}

// Notify queues a change for the debounced loop started by Start.
func (r *Runner) Notify(c Change) {
	if !r.Enabled() {
		return
	}
	select {
	case r.trig <- c:
	default: // queue full: a run is pending anyway
	}
}

// Start runs the debounce loop until ctx is done.
func (r *Runner) Start(ctx context.Context) {
	for {
		var pending []Change
		select {
		case <-ctx.Done():
			return
		case c := <-r.trig:
			pending = append(pending, c)
		}
		timer := time.NewTimer(r.nm.Debounce.Duration)
	collect:
		for {
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case c := <-r.trig:
				pending = append(pending, c)
			case <-timer.C:
				break collect
			}
		}
		if err := r.Run(ctx, pending); err != nil {
			r.log.Error("postsync failed", "err", err)
		}
	}
}

// Run executes the pipeline once for the given changes.
func (r *Runner) Run(ctx context.Context, changes []Change) error {
	if !r.Enabled() {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	// Merge per account, keeping first-seen order stable by name.
	byAcct := map[string]*Change{}
	total := 0
	for _, c := range changes {
		m := byAcct[c.Account]
		if m == nil {
			m = &Change{Account: c.Account}
			byAcct[c.Account] = m
		}
		m.New += c.New
		m.Unseen += c.Unseen
		m.Msgs = append(m.Msgs, c.Msgs...)
		total += c.New
	}
	names := make([]string, 0, len(byAcct))
	for a := range byAcct {
		names = append(names, a)
	}
	sort.Strings(names)
	env := append(os.Environ(),
		"MAILSYNC_ACCOUNTS="+strings.Join(names, ","),
		"MAILSYNC_NEW="+strconv.Itoa(total))
	if r.nm.Config != "" {
		env = append(env, "NOTMUCH_CONFIG="+r.nm.Config)
	}

	var errs []string
	start := time.Now()
	var seen *seenStore
	if r.seenPath != "" && (r.ps.NotifyEnabled() || len(r.rules) > 0) {
		seen = loadSeen(r.seenPath)
	}
	sounds := map[string]string{}
	if len(r.rules) > 0 {
		for _, a := range names {
			ss, es := r.applyRules(ctx, byAcct[a], seen)
			errs = append(errs, es...)
			for k, v := range ss {
				sounds[k] = v
			}
		}
	}
	if r.nm.Enabled {
		if out, err := r.exec(ctx, env, r.nm.Cmd, "new", "--quiet"); err != nil {
			errs = append(errs, fmt.Sprintf("notmuch new: %v: %s", err, out))
		} else if r.nm.TagBatch != "" {
			if out, err := r.exec(ctx, env, r.nm.Cmd, "tag", "--batch", "--input="+r.nm.TagBatch); err != nil {
				errs = append(errs, fmt.Sprintf("notmuch tag --batch: %v: %s", err, out))
			}
		}
	}
	for _, cmd := range append(append([]string{}, r.nm.After...), r.ps.Commands...) {
		if out, err := r.exec(ctx, env, "sh", "-c", cmd); err != nil {
			errs = append(errs, fmt.Sprintf("%q: %v: %s", cmd, err, out))
		}
	}
	if r.ps.NotifyEnabled() {
		for _, a := range names {
			c := byAcct[a]
			if c.Unseen == 0 {
				continue
			}
			msgs, n := r.fresh(*c, seen)
			if n == 0 {
				continue
			}
			note := newMailNote(Change{Account: a, Unseen: n, Msgs: msgs})
			for _, m := range msgs { // a rule's sound for (one of) these
				if snd := sounds[msgKey(a, m)]; snd != "" {
					note.Sound = snd
					break
				}
			}
			if err := r.Note(ctx, note); err != nil {
				errs = append(errs, "notify: "+err.Error())
			}
		}
	}
	if seen != nil {
		if err := seen.save(); err != nil {
			errs = append(errs, "save notified list: "+err.Error())
		}
	}
	r.log.Info("postsync done", "accounts", strings.Join(names, ","), "new", total,
		"took", time.Since(start).Round(time.Millisecond))
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// NotmuchNow runs only the notmuch stage (new + tag batch), e.g. right after
// `mailsync archive` moved files, so the mail client view updates at once.
func (r *Runner) NotmuchNow(ctx context.Context) error {
	if !r.NotmuchEnabled() {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	env := os.Environ()
	if r.nm.Config != "" {
		env = append(env, "NOTMUCH_CONFIG="+r.nm.Config)
	}
	if out, err := r.exec(ctx, env, r.nm.Cmd, "new", "--quiet"); err != nil {
		return fmt.Errorf("notmuch new: %v: %s", err, out)
	}
	if r.nm.TagBatch != "" {
		if out, err := r.exec(ctx, env, r.nm.Cmd, "tag", "--batch", "--input="+r.nm.TagBatch); err != nil {
			return fmt.Errorf("notmuch tag --batch: %v: %s", err, out)
		}
	}
	return nil
}

// Note is a desktop notification.
type Note struct {
	Title, Subtitle, Message, Group string
	Click                           bool   // attach notify_click
	Sound                           string // overrides [postsync] sound
	Sticky                          bool   // stay on screen until dismissed (needs CodesNotifier)
}

const maxLines = 3

func newMailNote(c Change) Note {
	n := Note{Title: c.Account, Group: "mailsync-" + c.Account, Click: true}
	if c.Unseen == 1 && len(c.Msgs) == 1 {
		// Like mutt-notify: sender / subject / start of the body.
		m := c.Msgs[0]
		n.Title = orDash(m.From) + " · " + c.Account
		n.Subtitle = orDash(m.Subject)
		n.Message = m.Preview
		if n.Message == "" {
			n.Message = orDash(m.Subject)
		}
		return n
	}
	n.Title = fmt.Sprintf("%s: %d new", c.Account, c.Unseen)
	var lines []string
	for i, m := range c.Msgs {
		if i == maxLines {
			break
		}
		lines = append(lines, orDash(m.From)+" — "+orDash(m.Subject))
	}
	if more := c.Unseen - len(lines); more > 0 {
		lines = append(lines, fmt.Sprintf("+%d more", more))
	}
	n.Message = strings.Join(lines, "\n")
	return n
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(none)"
	}
	return s
}

// OwnNotifier is mailsync's own terminal-notifier, with the mailsync name
// and icon, built by notifier/build.sh into ~/.local/state/mailsync with a
// symlink in /Applications (looked for there first).
const OwnNotifier = "mailsync-notifier.app/Contents/MacOS/terminal-notifier"

// CodesNotifier is a second copy for one-time codes. macOS sets per app
// whether notifications stay on screen, so these need an app of their own.
const CodesNotifier = "mailsync-codes.app/Contents/MacOS/terminal-notifier"

// notifier is the command to notify with: for the default
// (terminal-notifier), mailsync's own build when there is one.
func (r *Runner) notifier() string {
	if r.ps.Notifier == "terminal-notifier" {
		if p := firstFile(r.ownApps); p != "" {
			return p
		}
	}
	return r.ps.Notifier
}

func firstFile(paths []string) string {
	for _, p := range paths {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			return p
		}
	}
	return ""
}

// Note shows a notification with the configured notifier.
func (r *Runner) Note(ctx context.Context, n Note) error {
	if r == nil || r.ps.Notifier == "none" {
		return nil
	}
	if n.Sticky && r.ps.Notifier == "terminal-notifier" {
		if p := firstFile(r.codeApps); p != "" {
			// Until it is allowed in macOS the app waits for an answer.
			sctx, cancel := context.WithTimeout(ctx, r.stickyWait)
			err := r.notifyWith(sctx, p, n)
			cancel()
			if err == nil {
				return nil
			}
			// E.g. not allowed in System Settings: a banner beats nothing.
			r.log.Warn("sticky notification failed; showing a normal one", "err", err)
		}
	}
	bin := r.notifier()
	if bin != "osascript" {
		if _, err := exec.LookPath(bin); err != nil {
			if bin != "terminal-notifier" {
				return fmt.Errorf("notifier %q not found", bin)
			}
			bin = "osascript" // default notifier not installed
		}
	}
	if bin == "osascript" {
		msg := n.Message
		script := fmt.Sprintf("display notification %q with title %q", msg, n.Title)
		if n.Subtitle != "" {
			script += fmt.Sprintf(" subtitle %q", n.Subtitle)
		}
		if s := soundOf(r.ps.Sound, n); s != "" && s != "none" {
			script += fmt.Sprintf(" sound name %q", map[bool]string{true: "Glass", false: s}[s == "default"])
		}
		out, err := r.exec(ctx, os.Environ(), "osascript", "-e", script)
		if err != nil {
			return fmt.Errorf("osascript: %v: %s", err, out)
		}
		return nil
	}
	return r.notifyWith(ctx, bin, n)
}

// notifyWith shows n with a terminal-notifier-compatible command.
func (r *Runner) notifyWith(ctx context.Context, bin string, n Note) error {
	args := []string{"-title", n.Title, "-message", tnEscape(n.Message)}
	if n.Subtitle != "" {
		args = append(args, "-subtitle", tnEscape(n.Subtitle))
	}
	if n.Group != "" {
		args = append(args, "-group", n.Group)
	}
	if s := soundOf(r.ps.Sound, n); s != "" && s != "none" {
		args = append(args, "-sound", s)
	}
	if n.Click && r.ps.NotifyClick != "" {
		args = append(args, "-execute", r.ps.NotifyClick)
	}
	out, err := r.exec(ctx, os.Environ(), bin, args...)
	if err != nil {
		return fmt.Errorf("%s: %v: %s", filepath.Base(bin), err, out)
	}
	return nil
}

func soundOf(def string, n Note) string {
	if n.Sound != "" {
		return n.Sound
	}
	return def
}

// terminal-notifier treats values starting with '-' or '[' specially.
func tnEscape(s string) string {
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "[") {
		return "\\" + s
	}
	return s
}

func (r *Runner) exec(ctx context.Context, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

// Check returns setup warnings: notmuch unreachable, tag_batch missing,
// account maildirs outside the notmuch mail root, notifier missing.
func (r *Runner) Check(ctx context.Context, maildirs map[string]string) []string {
	var warns []string
	if r.ps.NotifyEnabled() && r.ps.Notifier != "osascript" {
		if _, err := exec.LookPath(r.notifier()); err != nil {
			if r.ps.Notifier == "terminal-notifier" {
				warns = append(warns, "terminal-notifier not found; falling back to osascript (brew install terminal-notifier)")
			} else {
				warns = append(warns, fmt.Sprintf("notifier %q not found", r.ps.Notifier))
			}
		}
	}
	if !r.nm.Enabled {
		return warns
	}
	env := os.Environ()
	if r.nm.Config != "" {
		env = append(env, "NOTMUCH_CONFIG="+r.nm.Config)
	}
	root, err := r.exec(ctx, env, r.nm.Cmd, "config", "get", "database.mail_root")
	if err != nil || root == "" {
		root, err = r.exec(ctx, env, r.nm.Cmd, "config", "get", "database.path")
	}
	if err != nil || root == "" {
		return append(warns, fmt.Sprintf("cannot read notmuch mail root (%s config get database.mail_root): %v %s", r.nm.Cmd, err, root))
	}
	if r.nm.TagBatch != "" {
		if _, err := os.Stat(r.nm.TagBatch); err != nil {
			warns = append(warns, "tag_batch file: "+err.Error())
		}
	}
	rootAbs, _ := filepath.EvalSymlinks(root)
	if rootAbs == "" {
		rootAbs = root
	}
	names := make([]string, 0, len(maildirs))
	for n := range maildirs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		md := maildirs[n]
		if abs, err := filepath.EvalSymlinks(md); err == nil {
			md = abs
		}
		if rel, err := filepath.Rel(rootAbs, md); err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			warns = append(warns, fmt.Sprintf("account %s: maildir %s is outside notmuch mail root %s; it will not be indexed", n, maildirs[n], root))
		}
	}
	return warns
}
