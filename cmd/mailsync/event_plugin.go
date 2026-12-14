package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/drselump14/mailsync/internal/actlog"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/qkal"
)

// What happens with an event read from a mail (E) is a plugin's job:
// calendar.run is a command given the event as JSON on stdin. The built-in
// one, `mailsync plugin event`, opens qkal's add screen in a kitty window of
// its own, with the event filled in.

const (
	eventPlugin = "mailsync plugin event" // the default
	eventHere   = "here"                  // no plugin: a box in mailsync tui
	// A plugin may wait for its user.
	eventPluginTimeout = 30 * time.Minute
)

// eventMsg is the JSON a plugin gets.
type eventMsg struct {
	Title    string    `json:"title"`
	Start    string    `json:"start"`         // RFC 3339, or a date when all_day
	End      string    `json:"end,omitempty"` // the same; of an all-day event, its last day
	AllDay   bool      `json:"all_day"`
	Place    string    `json:"place,omitempty"`
	Notes    string    `json:"notes,omitempty"`
	Every    string    `json:"every,omitempty"` // day, week, month, year
	Until    string    `json:"until,omitempty"` // date
	Line     string    `json:"line"`            // the event in qkal's quick-add syntax
	Warnings []string  `json:"warnings,omitempty"`
	Mail     eventMail `json:"mail"`
}

type eventMail struct {
	Account   string `json:"account"`
	MessageID string `json:"message_id"`
	From      string `json:"from"`
	Subject   string `json:"subject"`
	Path      string `json:"path"`
}

func newEventMsg(e qkal.Event, mail eventMail) eventMsg {
	day := func(t time.Time) string { return t.Format("2006-01-02") }
	when := func(t time.Time) string {
		switch {
		case t.IsZero():
			return ""
		case e.AllDay:
			return day(t)
		}
		return t.Local().Format(time.RFC3339)
	}
	msg := eventMsg{Title: e.Title, Start: when(e.Start), End: when(e.End), AllDay: e.AllDay, Place: e.Place, Notes: e.Notes,
		Every: e.Every, Line: e.Line(mail.Account), Warnings: e.Warn, Mail: mail}
	if !e.Until.IsZero() {
		msg.Until = day(e.Until)
	}
	return msg
}

// eventRun is the plugin command to use, or eventHere.
func eventRun(cfg *config.Config) string {
	if r := strings.TrimSpace(cfg.Calendar.Run); r != "" {
		return r
	}
	if kittyBin() == "" {
		return eventHere
	}
	return eventPlugin
}

// runEventPlugin runs cmd (sh -c) with msg as JSON on stdin. It returns the
// last line the plugin printed, for the status line.
func runEventPlugin(ctx context.Context, cfgPath, cmd string, msg eventMsg) (string, error) {
	if rest, ok := strings.CutPrefix(cmd, "mailsync "); ok {
		exe, err := os.Executable()
		if err != nil {
			return "", err
		}
		cmd = "'" + strings.ReplaceAll(exe, "'", `'\''`) + "' " + rest
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, eventPluginTimeout)
	defer cancel()
	var so, se bytes.Buffer
	c := exec.CommandContext(ctx, "sh", "-c", cmd)
	c.Stdin, c.Stdout, c.Stderr = bytes.NewReader(data), &so, &se
	c.Env = append(os.Environ(), "MAILSYNC_ACCOUNT="+msg.Mail.Account, "MAILSYNC_CONFIG="+cfgPath, "MAILSYNC_EVENT_LINE="+msg.Line)
	if err := c.Run(); err != nil {
		if l := lastLine(se.String()); l != "" {
			return "", fmt.Errorf("plugin: %s", strings.TrimPrefix(l, "error: "))
		}
		return "", fmt.Errorf("plugin: %w", err)
	}
	return lastLine(so.String()), nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	return clean(s[strings.LastIndex(s, "\n")+1:])
}

// eventPluginCmd: mailsync plugin event, the event JSON on stdin.
func eventPluginCmd(ctx context.Context, cfgPath string, args []string) error {
	fs := flag.NewFlagSet("plugin event", flag.ContinueOnError)
	window := fs.String("window", "os-window", "kitty window to ask in: os-window, tab, window (a split) or overlay")
	title := fs.String("title", "qkal add", "the window's title (for window manager rules)")
	yes := fs.Bool("yes", false, "add the event without a window or a question")
	calendar := fs.String("calendar", "", "qkal calendar to add to (default: the one named like the mail account, else qkal's default)")
	file := fs.String("file", "", "internal: run qkal here, with the event in this file (deleted)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	switch *window {
	case "os-window", "tab", "window", "overlay":
	default:
		return fmt.Errorf("plugin event: unknown --window %q (os-window, tab, window, overlay)", *window)
	}
	if p := os.Getenv("MAILSYNC_CONFIG"); p != "" && *file == "" {
		cfgPath = p
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	if *file != "" {
		data, err := os.ReadFile(*file)
		os.Remove(*file)
		if err != nil {
			return err
		}
		var msg eventMsg
		if err := json.Unmarshal(data, &msg); err != nil {
			return err
		}
		return eventScreen(ctx, cfg, msg, *calendar, *window == "os-window")
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return err
	}
	var msg eventMsg
	if err := json.Unmarshal(data, &msg); err != nil || msg.Line == "" {
		return fmt.Errorf("plugin event: event JSON on stdin: %w", errors.Join(err, errors.New("no line")))
	}
	if *yes {
		if *calendar != "" {
			msg.Line = withCalendar(msg.Line, msg.Mail.Account, *calendar)
		}
		m := newMailModel(cfg)
		a := askOf(msg)
		if err := a.preview(ctx, m.calFn); err != nil {
			return err
		}
		out, warn, err := m.calFn(ctx, a.line, false)
		if err != nil {
			return err
		}
		m.gotCalAdded(mailCalAdded{a, calOut(out, warn), nil})
		fmt.Println(m.flash)
		return nil
	}
	return eventWindow(ctx, cfg, cfgPath, msg, *calendar, *window, *title)
}

// withCalendar puts the event in calendar cal ("": qkal's default) instead
// of the " /account" mailsync wrote, found outside quotes and notes.
func withCalendar(line, account, cal string) string {
	if cal != "" {
		cal = " /" + cal
	}
	tag, quoted := " /"+account, false
	for i := range line {
		rest := line[i:]
		switch {
		case line[i] == '"':
			quoted = !quoted
		case quoted:
		case strings.HasPrefix(rest, " :: "):
			return line[:i] + cal + rest
		case strings.HasPrefix(rest, tag) && (len(rest) == len(tag) || rest[len(tag)] == ' '):
			return line[:i] + cal + rest[len(tag):]
		}
	}
	return line + cal
}

// kittyBin is kitty, on the PATH or where its app is.
func kittyBin() string {
	if p, err := exec.LookPath("kitty"); err == nil {
		return p
	}
	if p := "/Applications/kitty.app/Contents/MacOS/kitty"; isExec(p) {
		return p
	}
	return ""
}

func isExec(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode()&0o111 != 0
}

// eventScreen runs qkal's add screen in this terminal, the event filled in.
func eventScreen(ctx context.Context, cfg *config.Config, msg eventMsg, calendar string, fit bool) error {
	err := func() error {
		bin, err := qkal.Bin()
		if err != nil {
			return err
		}
		c := exec.CommandContext(ctx, bin, screenArgs(msg, calendar, fit)...)
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
		return c.Run()
	}()
	var exit *exec.ExitError
	switch {
	case err == nil:
		newMailModel(cfg).logAction(askOf(msg).ev)
	case errors.As(err, &exit) && exit.ExitCode() == qkal.Cancelled:
	default: // the window closes when we exit: keep the error readable
		fmt.Fprintf(os.Stderr, "mailsync: qkal add: %v\n(press enter)", err)
		fmt.Scanln()
	}
	return nil
}

// screenArgs: the calendar goes beside the text, not in it, so ctrl+t can
// change it; qkal uses its default when it has none of that name.
func screenArgs(msg eventMsg, calendar string, fit bool) []string {
	args := []string{"add"}
	if fit {
		args = append(args, "--fit")
	}
	if calendar == "" {
		calendar = msg.Mail.Account
	}
	args = append(args, "--text", withCalendar(msg.Line, msg.Mail.Account, ""), "--cal", calendar)
	if len(msg.Warnings) > 0 {
		args = append(args, "--status", "check: "+strings.Join(msg.Warnings, " · "))
	}
	return args
}

// eventWindow opens eventScreen in a kitty window.
func eventWindow(ctx context.Context, cfg *config.Config, cfgPath string, msg eventMsg, calendar, window, title string) error {
	return kittyWith(ctx, cfg, cfgPath, msg, window, title, "plugin", "event", "--window", window, "--calendar", calendar, "--file")
}

// kittyWith runs mailsync with args and a file holding payload as JSON in a
// kitty window: one of the kitty in front (remote control), else a kitty of
// its own.
func kittyWith(ctx context.Context, cfg *config.Config, cfgPath string, payload any, window, title string, args ...string) error {
	kitty := kittyBin()
	if kitty == "" {
		return errors.New("kitty is not installed")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if cfgPath, err = filepath.Abs(cfgPath); err != nil {
		return err
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(cfg.General.StateDir, "window-*.json") // mode 0600
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(f.Name())
		return err
	}
	inner := append(append([]string{self, "-c", cfgPath}, args...), f.Name())
	if to, win := focusedKitty(ctx, kitty); win != "" {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := exec.CommandContext(c, kitty, append(kittyLaunch(to, win, window, title), inner...)...).Run(); err == nil {
			return nil
		}
	}
	c := exec.Command(kitty, append([]string{"-o", "macos_quit_when_last_window_closed=yes", "--title", title}, inner...)...)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // outlives us
	if err := c.Start(); err != nil {
		os.Remove(f.Name())
		return err
	}
	return c.Process.Release()
}

// kittyLaunch is the remote-control command opening a window beside win.
func kittyLaunch(to, win, window, title string) []string {
	args := []string{"@", "--to", to, "launch", "--type", window, "--title", title}
	if window == "os-window" {
		args = append(args, "--os-window-title", title)
	} else {
		args = append(args, "--match", "window_id:"+win)
		if window != "tab" {
			args = append(args, "--next-to", "id:"+win)
		}
	}
	for _, k := range overlayEnv { // the window gets kitty's environment, not ours
		if v, ok := os.LookupEnv(k); ok {
			args = append(args, "--env", k+"="+v)
		}
	}
	return args
}

func askOf(msg eventMsg) *calAsk {
	return &calAsk{id: msg.Mail.MessageID, account: msg.Mail.Account, subject: msg.Mail.Subject, line: msg.Line, found: msg.Warnings,
		ev: actlog.Event{Action: actlog.Calendar, Source: "event", Account: msg.Mail.Account, MessageID: msg.Mail.MessageID,
			From: msg.Mail.From, Subject: msg.Mail.Subject}}
}
