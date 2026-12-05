package newsletter

import (
	"encoding/json"
	"fmt"
	"net/textproto"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/drselump14/mailsync/internal/msginfo"
)

// Category splits incoming mail: Important mail you read one by one, Bulk
// mail (newsletters, notifications, automated mail) you can mark read in a
// batch.
type Category string

const (
	Important Category = "important"
	Bulk      Category = "bulk"
)

// Senders overrides the category by From address. A key is an address
// ("news@example.com") or a domain ("@example.com", which also covers its
// subdomains).
type Senders map[string]Category

// Lookup finds addr's override: the address, then its domain and the
// domain's parents (@mail.example.com, @example.com).
func (s Senders) Lookup(addr string) (Category, string, bool) {
	addr = strings.ToLower(addr)
	if c, ok := s[addr]; ok {
		return c, addr, true
	}
	_, dom, ok := strings.Cut(addr, "@")
	for ok && dom != "" {
		if c, found := s["@"+dom]; found {
			return c, "@" + dom, true
		}
		_, dom, ok = strings.Cut(dom, ".")
		if !strings.Contains(dom, ".") {
			break // don't match a bare TLD
		}
	}
	return "", "", false
}

// LoadSenders reads the overrides (missing file = none).
func LoadSenders(path string) (Senders, error) {
	s := Senders{}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	return s, json.Unmarshal(data, &s)
}

// Save writes the overrides.
func (s Senders) Save(path string) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Classify sorts one message. Your sender overrides win; otherwise mail is
// Bulk when it offers a way to unsubscribe (Detect), or its headers say it
// is automated or list mail (Precedence: bulk/list, Auto-Submitted,
// List-Id); everything else is Important. why says which rule decided.
func Classify(data []byte, s Senders) (c Category, why string) {
	h, parts := msginfo.Parts(data, 512<<10)
	if h == nil {
		return Important, "unreadable"
	}
	addr := strings.ToLower(msginfo.ParseAll(data).Addr)
	if addr != "" {
		if c, key, ok := s.Lookup(addr); ok {
			return c, "sender " + key
		}
	}
	if why := bulkHeader(h); why != "" {
		return Bulk, why
	}
	if i := detect(h, parts, data); i.Newsletter {
		return Bulk, "unsubscribe " + i.Source
	}
	for _, p := range parts {
		if m := settingsRe.FindString(p.Text); m != "" {
			return Bulk, "mentions " + strings.ToLower(m)
		}
	}
	if robotRe.MatchString(addr) {
		local, _, _ := strings.Cut(addr, "@")
		return Bulk, "sender " + local + "@"
	}
	return Important, "default"
}

// robotRe: sender names of automated mail (no-reply@, notifications@,
// shipment-tracking@ …). Bills often come from such addresses too: mark
// those senders important (mailsync triage important ADDR).
var robotRe = regexp.MustCompile(`(?i)` + RobotPattern)

// settingsRe: automated notifications point at their settings page
// rather than an unsubscribe link (Sentry, GitLab, SaaS alerts).
var settingsRe = regexp.MustCompile(`(?i)notification settings|notification preferences|manage (?:your )?notifications|通知設定|通知の設定|メール通知(?:の)?設定`)

func bulkHeader(h textproto.MIMEHeader) string {
	if v := strings.ToLower(h.Get("Precedence")); v == "bulk" || v == "list" || v == "junk" {
		return "precedence " + v
	}
	if v := strings.ToLower(strings.TrimSpace(h.Get("Auto-Submitted"))); v != "" && v != "no" {
		return "auto-submitted"
	}
	if h.Get("List-Id") != "" {
		return "list-id"
	}
	return ""
}

// RobotPattern is robotRe for other tools (neomutt patterns): POSIX ERE,
// matching the local part of an address.
const RobotPattern = `^(.*no-?reply.*|.*do-?not-?reply.*|notifications?|notify|alerts?|info|news(letter)?|mailer(-daemon)?|auto-confirm|shipment-tracking|order-update|updates?)@`

// Muttrc writes neomutt score commands that put important mail first
// (score 10) and bulk last (0), for `set sort=score`:
// known messages by Message-ID (exact, from Classify), then rules for
// mail that arrives before the file is read again (sender overrides and
// robot senders: neomutt scores can't match headers or bodies).
func Muttrc(s Senders, known map[string]Category) string {
	var b strings.Builder
	b.WriteString("# written by mailsync (views.triage); neomutt: set sort=score, %@triage@ in index_format\nunscore *\nunhook index-format-hook\n")
	ids := make([]string, 0, len(known))
	for id := range known {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if lit, ok := literal(strings.Trim(id, "<> ")); ok {
			fmt.Fprintf(&b, "score \"~i '%s'\" =%d\n", lit, score(known[id]))
			fmt.Fprintf(&b, "index-format-hook triage \"~i '%s'\" \"%s\"\n", lit, label(known[id]))
		}
	}
	keys := make([]string, 0, len(s))
	for k := range s {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if pat := senderPattern(k); pat != "" {
			fmt.Fprintf(&b, "score \"~f '%s'\" =%d\n", pat, score(s[k]))
			fmt.Fprintf(&b, "index-format-hook triage \"~f '%s'\" \"%s\"\n", pat, label(s[k]))
		}
	}
	// Never negative: neomutt deletes mail scored at or below
	// $score_threshold_delete (default -1).
	// score can't use ~h (header) patterns: new mail from robot senders only.
	fmt.Fprintf(&b, "score \"~f '%s'\" =0\nscore ~A =10\n", RobotPattern)
	fmt.Fprintf(&b, "index-format-hook triage \"~f '%s'\" \"%s\"\nindex-format-hook triage ~A \"%s\"\n", RobotPattern, label(Bulk), label(Important))
	// ,r: mark unread bulk mail read. Neomutt can't match a score, so
	// the pattern repeats the rules: known bulk mail and bulk senders,
	// or the header rules unless known important or an important sender.
	var imp, bulk []string
	for _, id := range ids {
		if lit, ok := literal(strings.Trim(id, "<> ")); ok {
			if known[id] == Bulk {
				bulk = append(bulk, "~i '"+lit+"'")
			} else {
				imp = append(imp, "~i '"+lit+"'")
			}
		}
	}
	for _, k := range keys {
		if p := senderPattern(k); p != "" {
			if s[k] == Bulk {
				bulk = append(bulk, "~f '"+p+"'")
			} else {
				imp = append(imp, "~f '"+p+"'")
			}
		}
	}
	// Grey out bulk mail (unless flagged, tagged or deleted). Colour
	// patterns can't use ~h either: known mail, senders, robot senders.
	if p := colorPattern(bulk, imp); p != "" {
		fmt.Fprintf(&b, "color index color250 default \"%s ~U\"\ncolor index color243 default \"%s !~U\"\n", p, p)
	}
	rules := "(" + strings.Join(bulkRules, "|") + ")"
	if len(imp) > 0 {
		rules = "(" + rules + " !(" + strings.Join(imp, "|") + "))"
	}
	pat := "~U (" + strings.Join(append(bulk, rules), "|") + ")"
	fmt.Fprintf(&b, "macro index ,r \"<tag-pattern>%s<enter><tag-prefix><clear-flag>N<untag-pattern>~A<enter><sync-mailbox>\" \"mark unread bulk mail read (mailsync)\"\n", pat)
	return b.String()
}

var bulkRules = []string{"~h '^list-unsubscribe:'", "~h '^list-id:'", "~h '^precedence: *(bulk|list|junk)'",
	"~h '^auto-submitted: *auto'", "~f '" + RobotPattern + "'"}

// senderPattern: a neomutt ~f regex for an override key ("" if it can't).
func senderPattern(k string) string {
	if dom, ok := strings.CutPrefix(k, "@"); ok {
		if lit, ok := literal(dom); ok {
			return "@(.*[.])?" + lit + "$"
		}
		return ""
	}
	if lit, ok := literal(k); ok {
		return "^" + lit + "$"
	}
	return ""
}

// label is the index column (%@triage@): same width for both.
func label(c Category) string {
	if c == Bulk {
		return "bulk"
	}
	return "imp "
}

func score(c Category) int {
	if c == Bulk {
		return 0
	}
	return 10
}

// literal makes s a regex that matches itself without backslashes
// (special characters go in brackets); false if s has characters a
// bracket can't hold or that would break the muttrc quoting.
func literal(s string) (string, bool) {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r == '\'' || r == '"' || r == '\\' || r == '^' || r == ']' || r == '[' || r < ' ' || r == ' ':
			return "", false
		case strings.ContainsRune(".+*?$(){}|", r):
			b.WriteString("[" + string(r) + "]")
		default:
			b.WriteRune(r)
		}
	}
	return b.String(), s != ""
}

func colorPattern(bulk, imp []string) string {
	robot := "(~f '" + RobotPattern + "'"
	if len(imp) > 0 {
		robot += " !(" + strings.Join(imp, "|") + ")"
	}
	robot += ")"
	return "(" + strings.Join(append(append([]string{}, bulk...), robot), "|") + ") !~F !~T !~D"
}
