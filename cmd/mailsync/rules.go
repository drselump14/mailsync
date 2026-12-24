package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/hooks"
	"github.com/drselump14/mailsync/internal/msginfo"
	"github.com/drselump14/mailsync/internal/otp"
	"github.com/drselump14/mailsync/internal/rules"
)

// rulesCmd: `mailsync rules test [FILE...]` shows which on_new_mail rules a
// message matches and what they would do, without doing it.
func rulesCmd(cfgPath string, args []string) error {
	if len(args) == 0 || args[0] != "test" {
		return errors.New("usage: mailsync rules test [FILE...]  (no FILE: message on stdin)")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	rs, err := rules.Compile(cfg.OnNewMail)
	if err != nil {
		return err
	}
	if len(rs) == 0 {
		fmt.Println("no on_new_mail rules in", cfgPath)
		return nil
	}
	files := args[1:]
	if len(files) == 0 {
		files = []string{"-"}
	}
	for _, f := range files {
		m, err := msgFromFile(cfg, f)
		if err != nil {
			return err
		}
		p := rules.Evaluate(rs, m, time.Now(), true)
		nl := m.Newsletter()
		unsub := "no"
		if nl.Newsletter {
			unsub = nl.Source
			if how := nl.Method(); how != "" {
				unsub += ", " + how
			} else {
				unsub += ", no link found"
			}
		}
		fmt.Printf("%s\n  account=%s folder=%s from=%q subject=%q otp=%s newsletter=%s\n", f, m.Account, m.Folder,
			m.FromLine(), m.Subject, maskOTP(m.OTP), unsub)
		if !p.Matched() {
			fmt.Println("  no rule matches (default: notify)")
			continue
		}
		fmt.Printf("  rules: %s\n  notify: %v", strings.Join(p.Rules, ", "), p.Notify)
		if p.Sound != "" {
			fmt.Printf(" (sound %s)", p.Sound)
		}
		fmt.Println()
		if len(p.Actions) > 0 {
			fmt.Printf("  actions: %s\n", strings.Join(p.Actions, ", "))
		}
		for _, r := range p.Runs {
			fmt.Printf("  run (%s): %s\n", r.Rule, r.Cmd)
		}
	}
	fmt.Println("(max_age ignored)")
	return nil
}

// msgFromFile builds a rules.Msg from a maildir file (account and folder
// from its location) or from stdin ("-").
func msgFromFile(cfg *config.Config, f string) (*rules.Msg, error) {
	var data []byte
	var err error
	m := &rules.Msg{}
	if f == "-" {
		data, err = io.ReadAll(io.LimitReader(os.Stdin, 64<<20))
		m.Raw = data
	} else {
		data, err = os.ReadFile(f)
		m.Path, _ = filepath.Abs(f)
	}
	if err != nil {
		return nil, err
	}
	in := msginfo.ParseAll(data)
	m.MessageID, m.From, m.Addr, m.To, m.Subject, m.Preview = in.MessageID, in.From, in.Addr, in.To, in.Subject, in.Preview
	m.OTP = otp.Find(in.Subject, m.Body())
	m.Folder = "INBOX"
	if m.Path != "" {
		for _, a := range cfg.Accounts {
			root, _ := filepath.Abs(a.Maildir)
			rel, err := filepath.Rel(root, filepath.Dir(filepath.Dir(m.Path)))
			if err != nil || strings.HasPrefix(rel, "..") {
				continue
			}
			m.Account, m.Folder = a.Name, rel // local folder name
			break
		}
	}
	return m, nil
}

// maskOTP shows that a code was found without printing it.
func maskOTP(c string) string {
	if c == "" {
		return "-"
	}
	return fmt.Sprintf("found (%d chars)", len(c))
}

// pluginCmd runs a built-in plugin: the message JSON comes on stdin.
func pluginCmd(ctx context.Context, cfgPath string, log *slog.Logger, args []string) error {
	if len(args) > 0 && args[0] == "event" {
		return eventPluginCmd(ctx, cfgPath, args[1:])
	}
	if len(args) == 0 || args[0] != "otp" {
		return errors.New("usage: mailsync plugin otp [--no-clipboard] [--no-notify]  (message JSON on stdin)\n       mailsync plugin event [--window TYPE] [--title T] [--calendar C] [--yes]  (event JSON on stdin)")
	}
	fs := flag.NewFlagSet("plugin otp", flag.ContinueOnError)
	noClip := fs.Bool("no-clipboard", false, "don't copy the code")
	noNote := fs.Bool("no-notify", false, "don't show a notification")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	var m rules.Msg
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&m); err != nil {
		return fmt.Errorf("plugin otp: message JSON on stdin: %w", err)
	}
	if m.OTP == "" {
		return nil
	}
	if !*noClip {
		c := exec.CommandContext(ctx, "pbcopy")
		c.Stdin = strings.NewReader(m.OTP)
		if err := c.Run(); err != nil {
			return fmt.Errorf("pbcopy: %w", err)
		}
	}
	if *noNote {
		return nil
	}
	if p := os.Getenv("MAILSYNC_CONFIG"); p != "" {
		cfgPath = p
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	nr := hooks.New(cfg.Notmuch, cfg.Postsync, "", log)
	return nr.Note(ctx, otpNote(m, !*noClip))
}

// otpNote has the code and who sent it in the title, the line macOS shows
// in bold and first.
func otpNote(m rules.Msg, copied bool) hooks.Note {
	from := m.From
	if from == "" {
		from = m.Addr
	}
	msg := m.Account
	if copied {
		msg += " · copied to clipboard"
	}
	return hooks.Note{Title: m.OTP + " · " + from, Subtitle: m.Subject, Message: msg,
		Group: "mailsync-otp", Click: true, Sticky: true}
}
