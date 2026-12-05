// Package rules matches new mail against on_new_mail rules and decides what
// to do with it: run plugins, suppress or change the notification, mark
// read, flag, archive.
package rules

import (
	"os"
	"regexp"
	"slices"
	"time"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/msginfo"
	"github.com/drselump14/mailsync/internal/newsletter"
)

// Msg is a new message as rules and plugins see it. Plugins get it as JSON
// on stdin.
type Msg struct {
	Account   string    `json:"account"`
	Folder    string    `json:"folder"` // server folder, e.g. INBOX
	Path      string    `json:"path"`   // maildir file (may have moved since: flags in the name change)
	MessageID string    `json:"message_id"`
	From      string    `json:"from"`      // display name (or address)
	Addr      string    `json:"from_addr"` // sender address
	To        string    `json:"to"`        // To + Cc
	Subject   string    `json:"subject"`
	Date      time.Time `json:"date"` // arrival (server INTERNALDATE)
	Preview   string    `json:"preview"`
	OTP       string    `json:"otp,omitempty"` // one-time code, if found
	Rule      string    `json:"rule,omitempty"`
	// Unsubscribe: how to leave the list, when a rule asked whether this is
	// a newsletter (or Newsletter was called).
	Unsubscribe *newsletter.Info `json:"unsubscribe,omitempty"`

	Raw  []byte  `json:"-"` // message data when there is no file (rules test from stdin)
	body *string // decoded body, read on first use
	data []byte  // file contents, read on first use
}

// Data returns the message file (or Raw), read once.
func (m *Msg) Data() []byte {
	if m.Raw != nil {
		return m.Raw
	}
	if m.data == nil && m.Path != "" {
		m.data, _ = os.ReadFile(m.Path)
	}
	return m.data
}

// Newsletter detects (once) whether the mail can be unsubscribed from, and
// how; the result is also in m.Unsubscribe for plugins.
func (m *Msg) Newsletter() newsletter.Info {
	if m.Unsubscribe == nil {
		i := newsletter.Detect(m.Data())
		m.Unsubscribe = &i
	}
	return *m.Unsubscribe
}

// FromLine is "Name <addr>" (or whichever part is known).
func (m *Msg) FromLine() string {
	switch {
	case m.Addr == "" || m.Addr == m.From:
		return m.From
	case m.From == "":
		return m.Addr
	}
	return m.From + " <" + m.Addr + ">"
}

// Body returns the decoded text body (read from Path or Raw on first use).
func (m *Msg) Body() string {
	if m.body == nil {
		data := m.Data()
		b := ""
		if data != nil {
			b = msginfo.Extract(data, 64<<10).Body
		}
		m.body = &b
	}
	return *m.body
}

// Rule is a compiled config.Rule.
type Rule struct {
	config.Rule
	account, folder, from, to, subject, body *regexp.Regexp
}

// Compile compiles rules (config.Load has validated the patterns).
func Compile(rs []config.Rule) ([]*Rule, error) {
	out := make([]*Rule, 0, len(rs))
	for _, r := range rs {
		c := &Rule{Rule: r}
		for _, f := range []struct {
			dst **regexp.Regexp
			pat string
		}{{&c.account, r.Match.Account}, {&c.folder, r.Match.Folder}, {&c.from, r.Match.From},
			{&c.to, r.Match.To}, {&c.subject, r.Match.Subject}, {&c.body, r.Match.Body}} {
			if f.pat == "" {
				continue
			}
			re, err := regexp.Compile("(?i)" + f.pat)
			if err != nil {
				return nil, err
			}
			*f.dst = re
		}
		out = append(out, c)
	}
	return out, nil
}

// Matches reports whether m matches the rule. ignoreAge skips max_age
// (for `rules test` on old mail).
func (r *Rule) Matches(m *Msg, now time.Time, ignoreAge bool) bool {
	mt := r.Match
	if mt.OTP != nil && *mt.OTP != (m.OTP != "") {
		return false
	}
	if !ignoreAge && mt.MaxAge != nil && mt.MaxAge.Duration > 0 && !m.Date.IsZero() && now.Sub(m.Date) > mt.MaxAge.Duration {
		return false
	}
	if r.from != nil && !r.from.MatchString(m.Addr) && !r.from.MatchString(m.FromLine()) {
		return false
	}
	for _, c := range []struct {
		re *regexp.Regexp
		s  string
	}{{r.account, m.Account}, {r.folder, m.Folder}, {r.to, m.To}, {r.subject, m.Subject}} {
		if c.re != nil && !c.re.MatchString(c.s) {
			return false
		}
	}
	// these last: they read the file
	if mt.Newsletter != nil && *mt.Newsletter != m.Newsletter().Newsletter {
		return false
	}
	return r.body == nil || r.body.MatchString(m.Body())
}

// Plan is what the matching rules ask for.
type Plan struct {
	Rules   []string // names of matching rules
	Notify  bool     // show the new-mail notification (default true)
	Sound   string   // notification sound override
	Actions []string // read, flag, archive (deduped, in order)
	Runs    []Run
}

type Run struct{ Rule, Cmd string }

func (p Plan) Matched() bool { return len(p.Rules) > 0 }

// Evaluate applies rules in order: the first match wins unless it has
// continue set.
func Evaluate(rs []*Rule, m *Msg, now time.Time, ignoreAge bool) Plan {
	p := Plan{Notify: true}
	for _, r := range rs {
		if !r.Matches(m, now, ignoreAge) {
			continue
		}
		p.Rules = append(p.Rules, r.Name)
		if r.Notify != nil {
			p.Notify = *r.Notify
		}
		if r.Sound != "" {
			p.Sound = r.Sound
		}
		for _, a := range r.Actions {
			if !slices.Contains(p.Actions, a) {
				p.Actions = append(p.Actions, a)
			}
		}
		if r.Run != "" {
			p.Runs = append(p.Runs, Run{Rule: r.Name, Cmd: r.Run})
		}
		if !r.Continue {
			break
		}
	}
	return p
}
