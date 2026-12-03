package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/archive"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/ctl"
	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/rules"
	"github.com/drselump14/mailsync/internal/syncer"
)

// SetRules enables on_new_mail rules. cfg is needed for actions (archive,
// syncing the change to the server through the daemon).
func (r *Runner) SetRules(cfg *config.Config) error {
	rs, err := rules.Compile(cfg.OnNewMail)
	if err != nil {
		return err
	}
	r.cfg, r.rules = cfg, rs
	return nil
}

// ToMsg converts a synced message for rules and plugins.
func ToMsg(account string, m syncer.NewMsg) *rules.Msg {
	return &rules.Msg{Account: account, Folder: m.Folder, Path: m.Path, MessageID: m.MessageID,
		From: m.From, Addr: m.Addr, To: m.To, Subject: m.Subject, Date: m.Date, Preview: m.Preview, OTP: m.OTP}
}

// pluginTimeout bounds one plugin run.
var pluginTimeout = 30 * time.Second

// applyRules runs on_new_mail rules for c's messages, once per message.
// Messages whose rules turn the notification off are dropped from c (and
// remembered as notified); a sound override is returned per Message-ID.
// Plugin output is never logged: it may carry codes.
func (r *Runner) applyRules(ctx context.Context, c *Change, seen *seenStore) (sounds map[string]string, errs []string) {
	var maxAge time.Duration
	if r.ps.NotifyMaxAge != nil {
		maxAge = r.ps.NotifyMaxAge.Duration
	}
	sounds = map[string]string{}
	syncs := map[string]bool{}
	var keep []syncer.NewMsg
	for _, nm := range c.Msgs {
		keep = append(keep, nm)
		if maxAge > 0 && !nm.Date.IsZero() && now().Sub(nm.Date) > maxAge {
			continue // old mail moved back: not new
		}
		key := msgKey(c.Account, nm)
		if seen != nil && seen.has("rule:"+key) {
			continue
		}
		m := ToMsg(c.Account, nm)
		p := rules.Evaluate(r.rules, m, now(), false)
		if !p.Matched() {
			continue
		}
		if seen != nil {
			seen.add("rule:" + key)
		}
		r.log.Info("rule matched", "account", c.Account, "rules", strings.Join(p.Rules, ","))
		for _, run := range p.Runs {
			m.Rule = run.Rule
			if err := r.runPlugin(ctx, run.Cmd, m); err != nil {
				errs = append(errs, fmt.Sprintf("rule %s: run: %v", run.Rule, err))
			}
		}
		for _, a := range p.Actions {
			folders, err := r.action(a, m)
			if err != nil {
				errs = append(errs, fmt.Sprintf("rule %s: %s: %v", strings.Join(p.Rules, ","), a, err))
			}
			for _, f := range folders {
				syncs[c.Account+"/"+f] = true
			}
		}
		if !p.Notify {
			keep = keep[:len(keep)-1]
			if c.Unseen > 0 {
				c.Unseen--
			}
			if seen != nil {
				seen.add(key) // a re-download must not notify either
			}
		} else if p.Sound != "" {
			sounds[key] = p.Sound
		}
	}
	c.Msgs = keep
	r.pushChanges(syncs)
	return sounds, errs
}

// runPlugin runs cmd with the message as JSON on stdin.
func (r *Runner) runPlugin(ctx context.Context, cmd string, m *rules.Msg) error {
	if rest, ok := strings.CutPrefix(cmd, "mailsync "); ok {
		if exe, err := os.Executable(); err == nil {
			cmd = shellQuote(exe) + " " + rest
		}
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, pluginTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, "sh", "-c", cmd)
	c.Stdin = bytes.NewReader(data)
	c.Env = append(os.Environ(), "MAILSYNC_RULE="+m.Rule, "MAILSYNC_ACCOUNT="+m.Account)
	if r.cfg != nil {
		c.Env = append(c.Env, "MAILSYNC_CONFIG="+r.cfg.Path)
	}
	return c.Run() // output discarded on purpose
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// action applies a built-in action to the message file. It returns the
// server folders to sync so the change reaches the server.
func (r *Runner) action(a string, m *rules.Msg) ([]string, error) {
	path := locate(m.Path)
	if path == "" {
		return nil, fmt.Errorf("message file gone")
	}
	switch a {
	case "read", "flag":
		letter := map[string]string{"read": "S", "flag": "F"}[a]
		flags := maildir.NormFlags(maildir.FlagsOf(filepath.Base(path)) + letter)
		np, err := maildir.RenameFlags(path, flags)
		if err == nil {
			m.Path = np
		}
		return []string{m.Folder}, err
	case "archive":
		if r.cfg == nil {
			return nil, fmt.Errorf("no config")
		}
		acct, ok := r.cfg.Account(m.Account)
		if !ok {
			return nil, fmt.Errorf("unknown account")
		}
		res, err := archive.ArchiveFile(r.cfg, acct, path)
		return res.Folders, err
	}
	return nil, fmt.Errorf("unknown action")
}

// locate finds a maildir file whose flags (name suffix) or new/cur
// placement changed since it was delivered.
func locate(path string) string {
	if path == "" {
		return ""
	}
	if _, err := os.Stat(path); err == nil {
		return path
	}
	md := filepath.Dir(filepath.Dir(path))
	prefix, _, _ := strings.Cut(filepath.Base(path), ":2,")
	for _, sub := range []string{"cur", "new"} {
		if ms, _ := filepath.Glob(filepath.Join(md, sub, globEscape(prefix)+":2,*")); len(ms) > 0 {
			return ms[0]
		}
	}
	return ""
}

func globEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(s)
}

// pushChanges asks the daemon to sync changed folders now (flags, archive);
// without a daemon the next sync pushes them.
func (r *Runner) pushChanges(targets map[string]bool) {
	if r.cfg == nil || len(targets) == 0 {
		return
	}
	sock := r.cfg.General.Socket
	go func() {
		for t := range targets {
			_, _ = ctl.Call(sock, ctl.Request{Cmd: "sync", Target: t}, 3*time.Second)
		}
	}()
}
