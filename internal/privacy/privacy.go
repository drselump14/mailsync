// Package privacy takes personal details out of mail text before an AI
// gets it. It goes by form (addresses, numbers, links), so names, places
// and what the mail is about stay.
package privacy

import (
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"
)

var (
	link  = regexp.MustCompile(`(?i)(?:https?://|www\.)[^\s<>"'）」]+`)
	email = regexp.MustCompile(`(?i)(?:mailto:)?[\p{L}\p{N}._%+'=-]+@[\p{L}\p{N}-]+(?:\.[\p{L}\p{N}-]+)+|[a-z0-9._%+'=-]+@[a-z0-9-]+`) // or user@host
	home  = regexp.MustCompile(`/(?:Users|home)/[^/\s]+`)
	// secrets are written "password: x".
	secret   = regexp.MustCompile(`(?i)(pass(?:word|code|phrase)|パスワード|パスコード|暗証番号|\bpin|\bkata sandi|\bsandi)(\s*(?:is\b|は|[:=]|：)\s*)\S+`)
	postcode = regexp.MustCompile(`〒\s*\d{3}-?\d{4}`)
	// number is nine digits or more (phone, card, account); a date is taken
	// first so it is left alone.
	number = regexp.MustCompile(`\b\d{4}[-/.]\d{1,2}[-/.]\d{1,2}\b(?:[ T]+\d{1,2}:\d{2})?|\+?\(?\d(?:[ ().-]{0,2}\d){8,}`)
	date   = regexp.MustCompile(`^\d{4}[-/.]\d{1,2}[-/.]\d{1,2}(?:[ T]+\d{1,2}:\d{2})?$`)
)

// Mask is an address with the part before the @ hidden but for its first
// letter: k***@corp.jp. Always three stars, so its length is not told.
func Mask(addr string) string {
	if len(addr) > 7 && strings.EqualFold(addr[:7], "mailto:") {
		addr = addr[7:]
	}
	i := strings.LastIndex(addr, "@")
	if i < 0 {
		return "***"
	}
	local := []rune(addr[:i])
	if len(local) < 2 { // the letter would be all of it
		return "***" + addr[i:]
	}
	return string(local[:1]) + "***" + addr[i:]
}

// Redact masks addresses, and hides links, passwords, long numbers and what matches
// extra.
func Redact(s string, extra []*regexp.Regexp) string {
	s = norm.NFKC.String(s) // full-width digits and letters too
	for _, r := range extra {
		s = r.ReplaceAllString(s, "[hidden]")
	}
	s = link.ReplaceAllString(s, "[link]")
	s = email.ReplaceAllStringFunc(s, Mask)
	s = home.ReplaceAllString(s, "~")
	s = secret.ReplaceAllString(s, "${1}${2}[hidden]")
	s = postcode.ReplaceAllString(s, "[postcode]")
	return number.ReplaceAllStringFunc(s, func(m string) string {
		if date.MatchString(m) {
			return m
		}
		return "[number]"
	})
}

// Name is the display name of an address without the address; "" when it
// has none.
func Name(name, addr string) string {
	name = strings.TrimSpace(strings.Trim(strings.TrimSpace(name), `"'`))
	if strings.EqualFold(name, addr) || strings.Contains(name, "@") {
		return ""
	}
	return name
}
