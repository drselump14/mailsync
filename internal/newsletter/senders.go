package newsletter

import (
	"encoding/json"
	"net/mail"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Mail is one newsletter message, as Group needs it.
type Mail struct {
	From    string // "Name <addr>" or an address
	Account string
	Subject string
	Path    string
	Date    time.Time
	Info    Info
}

// Sender is everything one address sent that you can unsubscribe from.
type Sender struct {
	Addr     string    `json:"addr"`
	Name     string    `json:"name"`
	Count    int       `json:"count"`
	Last     time.Time `json:"last"`
	Subject  string    `json:"subject"` // of the newest mail
	Path     string    `json:"path"`    // newest mail
	Accounts []string  `json:"accounts"`
	Info     Info      `json:"unsubscribe"` // from the newest mail that has a way out
	// Unsubscribed: when you unsubscribed through mailsync (zero = never).
	Unsubscribed time.Time `json:"unsubscribed,omitzero"`
	// Since: mail that arrived after Unsubscribed (the sender ignores it).
	Since int `json:"since_unsubscribed,omitempty"`

	infoDate time.Time // date of the mail Info came from
}

// Addr splits "Name <addr>" into a lower-case address and the name.
func Addr(from string) (addr, name string) {
	if a, err := mail.ParseAddress(from); err == nil {
		return strings.ToLower(a.Address), a.Name
	}
	if i, j := strings.LastIndex(from, "<"), strings.LastIndex(from, ">"); i >= 0 && j > i {
		return strings.ToLower(strings.TrimSpace(from[i+1 : j])), strings.Trim(strings.TrimSpace(from[:i]), `"`)
	}
	return strings.ToLower(strings.TrimSpace(from)), ""
}

// Group collects newsletter mail by sender address, most mail first
// (ties: most recent first). The unsubscribe info comes from the newest
// mail that has a link (links expire; the newest is likeliest to work).
func Group(ms []Mail, done Unsubscribed) []Sender {
	by := map[string]*Sender{}
	accts := map[string]map[string]bool{}
	for _, m := range ms {
		if !m.Info.Newsletter {
			continue
		}
		addr, name := Addr(m.From)
		if addr == "" {
			continue
		}
		s, ok := by[addr]
		if !ok {
			s = &Sender{Addr: addr}
			by[addr] = s
			accts[addr] = map[string]bool{}
		}
		s.Count++
		accts[addr][m.Account] = true
		if m.Date.After(s.Last) || s.Last.IsZero() {
			s.Last, s.Subject, s.Path = m.Date, m.Subject, m.Path
			if name != "" {
				s.Name = name
			}
		}
		if s.Name == "" {
			s.Name = name
		}
		// Keep the newest info that can act (a link); else the newest.
		canAct, hasAct := m.Info.Method() != "", s.Info.Method() != ""
		if !s.Info.Newsletter || (canAct && !hasAct) || (canAct == hasAct && m.Date.After(s.infoDate)) {
			s.Info, s.infoDate = m.Info, m.Date
		}
		if u, ok := done[addr]; ok && m.Date.After(u.At) {
			s.Since++
		}
	}
	out := make([]Sender, 0, len(by))
	for addr, s := range by {
		for a := range accts[addr] {
			s.Accounts = append(s.Accounts, a)
		}
		sort.Strings(s.Accounts)
		if u, ok := done[addr]; ok {
			s.Unsubscribed = u.At
		}
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Last.After(out[j].Last)
	})
	return out
}

// Unsubscribed remembers which senders you unsubscribed from (by address).
type Unsubscribed map[string]Done

// Done is one unsubscribe.
type Done struct {
	At     time.Time `json:"at"`
	Method string    `json:"method"`
}

// LoadUnsubscribed reads the record (missing file = empty).
func LoadUnsubscribed(path string) (Unsubscribed, error) {
	u := Unsubscribed{}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return u, nil
	}
	if err != nil {
		return nil, err
	}
	return u, json.Unmarshal(data, &u)
}

// Save writes the record.
func (u Unsubscribed) Save(path string) error {
	data, err := json.MarshalIndent(u, "", "  ")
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
