package compose

import (
	"errors"
	"net/url"
	"strings"
)

// Mailto reads a mailto: link (RFC 6068), or a bare address, into a draft:
// to, cc, bcc, subject and body. Anything else a link asks for (attach,
// from, other headers) is left out: the link is someone else's.
func Mailto(link string) (Draft, error) {
	var d Draft
	link = strings.TrimSpace(link)
	rest := link
	if len(link) >= 7 && strings.EqualFold(link[:7], "mailto:") {
		rest = strings.TrimPrefix(link[7:], "//") // mailto://a@x, as some pages write it
	} else if strings.Contains(link, ":") || !strings.Contains(link, "@") {
		return d, errors.New("not a mailto: link or an address: " + link)
	} else {
		d.To = oneLine(link)
		return d, nil
	}
	rest, _, _ = strings.Cut(rest, "#")
	to, query, _ := strings.Cut(rest, "?")
	add := func(h *string, v string) {
		if v = oneLine(v); v != "" {
			if *h != "" {
				*h += ", "
			}
			*h += v
		}
	}
	add(&d.To, unescape(to))
	for _, p := range strings.Split(strings.ReplaceAll(query, "&amp;", "&"), "&") {
		k, v, _ := strings.Cut(p, "=")
		v = unescape(v)
		switch strings.ToLower(unescape(k)) {
		case "to":
			add(&d.To, v)
		case "cc":
			add(&d.Cc, v)
		case "bcc":
			add(&d.Bcc, v)
		case "subject":
			d.Subject = oneLine(v)
		case "body":
			if d.Body != "" {
				d.Body += "\n"
			}
			d.Body += strings.ReplaceAll(strings.ReplaceAll(v, "\r\n", "\n"), "\r", "\n")
		}
	}
	if d.Body != "" && !strings.HasSuffix(d.Body, "\n") {
		d.Body += "\n"
	}
	return d, nil
}

// unescape decodes %XX; a + stays a + (in a mailto: it is not a space), and
// what is not valid stays as it is.
func unescape(s string) string {
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}

// oneLine keeps a header on its line: a link must not add headers.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
