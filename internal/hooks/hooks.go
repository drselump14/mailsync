// Package hooks runs the post-sync pipeline after syncs that changed mail:
//
//  1. notmuch: `notmuch new`, then `notmuch tag --batch` ([notmuch])
//  2. postsync commands ([postsync] commands)
//  3. new-mail notification via terminal-notifier ([postsync] notify)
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
	nm   config.Notmuch
	ps   config.Postsync
	log  *slog.Logger
	mu   sync.Mutex // one notmuch writer at a time
	trig chan Change
}

func New(nm config.Notmuch, ps config.Postsync, log *slog.Logger) *Runner {
	return &Runner{nm: nm, ps: ps, log: log, trig: make(chan Change, 64)}
}

func (r *Runner) Enabled() bool {
	return r != nil && (r.nm.Enabled || len(r.ps.Commands) > 0 || r.ps.NotifyEnabled())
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
	if r.nm.Enabled {
		if out, err := r.exec(ctx, env, r.nm.Cmd, "new", "--quiet"); err != nil {
			errs = append(errs, fmt.Sprintf("notmuch new: %v: %s", err, out))
		} else if r.nm.TagBatch != "" {
			if out, err := r.exec(ctx, env, r.nm.Cmd, "tag", "--batch", "--input="+r.nm.TagBatch); err != nil {
				errs = append(errs, fmt.Sprintf("notmuch tag --batch: %v: %s", err, out))
			}
		}
	}
	for _, cmd := range r.ps.Commands {
		if out, err := r.exec(ctx, env, "sh", "-c", cmd); err != nil {
			errs = append(errs, fmt.Sprintf("%q: %v: %s", cmd, err, out))
		}
	}
	if r.ps.NotifyEnabled() {
		for _, a := range names {
			if c := byAcct[a]; c.Unseen > 0 {
				if err := r.Note(ctx, newMailNote(*c)); err != nil {
					errs = append(errs, "notify: "+err.Error())
				}
			}
		}
	}
	r.log.Info("postsync done", "accounts", strings.Join(names, ","), "new", total,
		"took", time.Since(start).Round(time.Millisecond))
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// Note is a desktop notification.
type Note struct {
	Title, Subtitle, Message, Group string
	Click                           bool // attach notify_click
}

const maxLines = 3

func newMailNote(c Change) Note {
	n := Note{Title: c.Account, Group: "mailsync-" + c.Account, Click: true}
	if c.Unseen == 1 && len(c.Msgs) == 1 {
		m := c.Msgs[0]
		n.Subtitle = orDash(m.From)
		n.Message = orDash(m.Subject)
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

// Note shows a notification with the configured notifier.
func (r *Runner) Note(ctx context.Context, n Note) error {
	if r == nil || r.ps.Notifier == "none" {
		return nil
	}
	bin := r.ps.Notifier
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
		if s := r.ps.Sound; s != "" && s != "none" {
			script += fmt.Sprintf(" sound name %q", map[bool]string{true: "Glass", false: s}[s == "default"])
		}
		out, err := r.exec(ctx, os.Environ(), "osascript", "-e", script)
		if err != nil {
			return fmt.Errorf("osascript: %v: %s", err, out)
		}
		return nil
	}
	args := []string{"-title", n.Title, "-message", tnEscape(n.Message)}
	if n.Subtitle != "" {
		args = append(args, "-subtitle", tnEscape(n.Subtitle))
	}
	if n.Group != "" {
		args = append(args, "-group", n.Group)
	}
	if s := r.ps.Sound; s != "" && s != "none" {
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
		if _, err := exec.LookPath(r.ps.Notifier); err != nil {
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
