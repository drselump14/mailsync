package newsletter

import (
	"encoding/json"
	"net/textproto"
	"os"
	"path/filepath"
	"regexp"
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
	if local, _, _ := strings.Cut(addr, "@"); robotRe.MatchString(local) {
		return Bulk, "sender " + local + "@"
	}
	return Important, "default"
}

// robotRe: sender names of automated mail (no-reply@, notifications@,
// shipment-tracking@ …). Bills often come from such addresses too: mark
// those senders important (mailsync triage important ADDR).
var robotRe = regexp.MustCompile(`(?i)^(?:.*no-?reply.*|.*do-?not-?reply.*|notifications?|notify|alerts?|info|news(?:letter)?|mailer(?:-daemon)?|auto-confirm|shipment-tracking|order-update|updates?)$`)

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
