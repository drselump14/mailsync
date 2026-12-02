package hooks

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/syncer"
)

// otpActions handles new mail carrying a one-time code: copy it to the
// clipboard, show it in a notification, run the OTP command. Messages it
// handled are dropped from c (they need no second, plain new-mail note).
// The code itself never reaches the log or error messages.
func (r *Runner) otpActions(ctx context.Context, c *Change, seen *seenStore) (errs []string) {
	o := r.ps.OTP
	maxAge := o.MaxAgeOr()
	var rest []syncer.NewMsg
	for _, m := range c.Msgs {
		if m.OTP == "" {
			rest = append(rest, m)
			continue
		}
		if maxAge > 0 && !m.Date.IsZero() && now().Sub(m.Date) > maxAge {
			rest = append(rest, m)
			continue
		}
		if o.NotifyOn() && c.Unseen > 0 {
			c.Unseen-- // the OTP note replaces the new-mail note
		}
		k := "otp:" + msgKey(c.Account, m)
		if seen != nil {
			if seen.has(k) {
				continue
			}
			seen.add(k)
		}
		r.log.Info("otp detected", "account", c.Account)
		if o.ClipboardOn() {
			if err := copyClipboard(ctx, m.OTP); err != nil {
				errs = append(errs, "otp clipboard: "+err.Error())
			}
		}
		if o.NotifyOn() && r.ps.Notifier != "none" {
			n := Note{
				Title:    "Code " + m.OTP + " · " + c.Account,
				Subtitle: orDash(m.From) + " — " + orDash(m.Subject),
				Message:  "One-time code",
				Group:    "mailsync-otp",
				Click:    true,
			}
			if o.ClipboardOn() {
				n.Message = "One-time code (copied to clipboard)"
			}
			if err := r.Note(ctx, n); err != nil {
				errs = append(errs, "otp notify failed")
			}
		}
		if o.Command != "" {
			env := append(os.Environ(),
				"MAILSYNC_OTP="+m.OTP,
				"MAILSYNC_OTP_FROM="+m.From,
				"MAILSYNC_OTP_SUBJECT="+m.Subject,
				"MAILSYNC_ACCOUNT="+c.Account)
			// Output may echo the code: keep it out of the error.
			if _, err := r.exec(ctx, env, "sh", "-c", o.Command); err != nil {
				errs = append(errs, "otp command: "+err.Error())
			}
		}
	}
	if o.NotifyOn() {
		c.Msgs = rest
	}
	return errs
}

var clipboardCmd = "pbcopy"

func copyClipboard(ctx context.Context, s string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, clipboardCmd)
	cmd.Stdin = strings.NewReader(s)
	return cmd.Run()
}
