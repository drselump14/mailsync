// Package msginfo extracts display info from raw messages: sender, subject,
// Message-ID and a short body preview, decoding RFC 2047 words and bodies in
// any charset (ISO-2022-JP, Shift_JIS, ...).
package msginfo

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/htmlindex"
)

func charsetReader(charset string, r io.Reader) (io.Reader, error) {
	enc, err := htmlindex.Get(charset)
	if err != nil {
		return nil, fmt.Errorf("charset %q: %w", charset, err)
	}
	return enc.NewDecoder().Reader(r), nil
}

var dec = &mime.WordDecoder{CharsetReader: charsetReader}

func decode(s string) string {
	if out, err := dec.DecodeHeader(s); err == nil {
		s = out
	}
	return strings.Join(strings.Fields(s), " ")
}

type Info struct {
	From, Subject, MessageID, Preview string
	Addr                              string // sender address
	To                                string // To + Cc, decoded
}

const previewLen = 80

// Parse returns the sender's display name (or address) and the subject.
func Parse(data []byte) (from, subject string) {
	i := ParseAll(data)
	return i.From, i.Subject
}

// ParseAll extracts sender, subject, Message-ID and a body preview.
func ParseAll(data []byte) Info {
	m, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return Info{}
	}
	var in Info
	in.Subject = decode(m.Header.Get("Subject"))
	in.MessageID = strings.TrimSpace(m.Header.Get("Message-Id"))
	raw := m.Header.Get("From")
	p := mail.AddressParser{WordDecoder: dec}
	in.To = decode(strings.Trim(m.Header.Get("To")+", "+m.Header.Get("Cc"), ", "))
	if a, err := p.Parse(raw); err == nil {
		in.Addr = a.Address
		in.From = a.Name
		if in.From == "" {
			in.From = a.Address
		}
	} else {
		in.From = decode(raw)
	}
	body, _ := io.ReadAll(io.LimitReader(m.Body, 1<<20))
	in.Preview = preview(textproto.MIMEHeader(m.Header), body, 0)
	return in
}

func attachmentName(h textproto.MIMEHeader) string {
	if _, p, err := mime.ParseMediaType(h.Get("Content-Disposition")); err == nil && p["filename"] != "" {
		return decode(p["filename"])
	}
	if _, p, err := mime.ParseMediaType(h.Get("Content-Type")); err == nil && p["name"] != "" {
		return decode(p["name"])
	}
	return ""
}

// Doc is a message prepared for full-text indexing.
type Doc struct {
	MessageID string
	Subject   string
	From      string // "Name <addr>"
	To        string // To + Cc, comma separated
	Date      int64  // unix seconds (0 if unknown)
	Body      string // decoded text, whitespace-collapsed, capped
}

// Extract decodes headers and the text body (plain preferred, HTML
// stripped, any charset), keeping at most maxBody bytes of body text.
func Extract(data []byte, maxBody int) Doc {
	m, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return Doc{}
	}
	d := Doc{
		MessageID: strings.TrimSpace(m.Header.Get("Message-Id")),
		Subject:   decode(m.Header.Get("Subject")),
		From:      decode(m.Header.Get("From")),
		To:        decode(strings.Join([]string{m.Header.Get("To"), m.Header.Get("Cc")}, ", ")),
	}
	if t, err := m.Header.Date(); err == nil {
		d.Date = t.Unix()
	}
	body, _ := io.ReadAll(io.LimitReader(m.Body, 4<<20))
	var names []string
	d.Body = text(textproto.MIMEHeader(m.Header), body, 0, maxBody, &names, false)
	if len(names) > 0 { // attachment names are searchable too (as in notmuch)
		d.Body = truncateBytes(d.Body+" "+strings.Join(names, " "), maxBody+1024)
	}
	return d
}

// Readable is like Extract but keeps the body's line structure (for
// display), and lists attachment names separately.
func Readable(data []byte, maxBody int) (Doc, []string) {
	m, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return Doc{}, nil
	}
	d := Doc{
		MessageID: strings.TrimSpace(m.Header.Get("Message-Id")),
		Subject:   decode(m.Header.Get("Subject")),
		From:      decode(m.Header.Get("From")),
		To:        decode(strings.Join(nonEmpty(m.Header.Get("To"), m.Header.Get("Cc")), ", ")),
	}
	if t, err := m.Header.Date(); err == nil {
		d.Date = t.Unix()
	}
	body, _ := io.ReadAll(io.LimitReader(m.Body, 4<<20))
	var names []string
	d.Body = text(textproto.MIMEHeader(m.Header), body, 0, maxBody, &names, true)
	return d, names
}

func nonEmpty(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

var (
	blockRe  = regexp.MustCompile(`(?i)<br\s*/?>|</p>|</div>|</tr>|</li>|</h[1-6]>`)
	spacesRe = regexp.MustCompile(`[ \t\x{a0}]+`)
	blanksRe = regexp.MustCompile(`\n{3,}`)
)

// tidyLines collapses runs of spaces and blank lines, keeping line breaks.
func tidyLines(t string) string {
	t = strings.ReplaceAll(t, "\r\n", "\n")
	lines := strings.Split(t, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(spacesRe.ReplaceAllString(l, " "))
	}
	return strings.TrimSpace(blanksRe.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}

func truncateBytes(t string, max int) string {
	if len(t) <= max {
		return t
	}
	t = t[:max]
	for !utf8.ValidString(t) && len(t) > 0 {
		t = t[:len(t)-1]
	}
	return t
}

// text is like preview but returns up to max bytes and keeps quoted lines.
// Attachment file names are appended to names.
func text(h textproto.MIMEHeader, body []byte, depth, max int, names *[]string, keepLines bool) string {
	if depth > 5 {
		return ""
	}
	ctype, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		ctype, params = "text/plain", map[string]string{"charset": "us-ascii"}
	}
	switch {
	case strings.HasPrefix(ctype, "multipart/"):
		mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		var plain, htmlText string
		for {
			part, err := mr.NextRawPart()
			if err != nil {
				break
			}
			if fn := attachmentName(part.Header); fn != "" {
				*names = append(*names, fn)
			}
			if strings.HasPrefix(strings.ToLower(part.Header.Get("Content-Disposition")), "attachment") {
				continue
			}
			b, _ := io.ReadAll(io.LimitReader(part, 4<<20))
			pt, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
			s := text(part.Header, b, depth+1, max, names, keepLines)
			if pt == "text/html" {
				if htmlText == "" {
					htmlText = s
				}
			} else if s != "" && plain == "" {
				plain = s
			}
		}
		// A plain part that is only a stub ("view in browser") next to a
		// rich HTML part: index both, or the real content is missed.
		if plain != "" && len(plain)*2 < len(htmlText) {
			if keepLines {
				return htmlText // display: the rich part is the real content
			}
			return truncateBytes(plain+" "+htmlText, max)
		}
		if plain != "" {
			return plain
		}
		return htmlText
	case ctype == "text/plain" || ctype == "text/html":
		t := decodeBody(h.Get("Content-Transfer-Encoding"), params["charset"], body)
		if ctype == "text/html" {
			if keepLines {
				t = blockRe.ReplaceAllString(t, "\n")
			}
			t = html.UnescapeString(tagRe.ReplaceAllString(t, " "))
		}
		if keepLines {
			return truncateBytes(tidyLines(t), max)
		}
		return truncateBytes(strings.Join(strings.Fields(t), " "), max)
	}
	return ""
}

var (
	tagRe   = regexp.MustCompile(`(?s)<(script|style)[^>]*>.*?</(script|style)>|<[^>]+>`)
	quoteRe = regexp.MustCompile(`(?m)^>.*$`)
)

// preview finds the first text/plain part (else text/html, tags stripped),
// decodes it and returns its first previewLen characters on one line.
func preview(h textproto.MIMEHeader, body []byte, depth int) string {
	if depth > 5 {
		return ""
	}
	ctype, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		ctype, params = "text/plain", map[string]string{"charset": "us-ascii"}
	}
	switch {
	case strings.HasPrefix(ctype, "multipart/"):
		mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		var htmlFallback string
		for {
			part, err := mr.NextRawPart()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(io.LimitReader(part, 1<<20))
			pt, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
			if pt == "" {
				pt = "text/plain"
			}
			if strings.HasPrefix(strings.ToLower(part.Header.Get("Content-Disposition")), "attachment") {
				continue
			}
			if pt == "text/html" {
				if htmlFallback == "" {
					htmlFallback = preview(part.Header, b, depth+1)
				}
				continue
			}
			if s := preview(part.Header, b, depth+1); s != "" {
				return s
			}
		}
		return htmlFallback
	case ctype == "text/plain" || ctype == "text/html":
		text := decodeBody(h.Get("Content-Transfer-Encoding"), params["charset"], body)
		if ctype == "text/html" {
			text = html.UnescapeString(tagRe.ReplaceAllString(text, " "))
		} else {
			text = quoteRe.ReplaceAllString(text, "") // drop quoted reply lines
		}
		return truncate(strings.Join(strings.Fields(text), " "), previewLen)
	}
	return ""
}

func decodeBody(cte, charset string, body []byte) string {
	var r io.Reader = bytes.NewReader(body)
	switch strings.ToLower(strings.TrimSpace(cte)) {
	case "quoted-printable":
		r = quotedprintable.NewReader(r)
	case "base64":
		r = base64.NewDecoder(base64.StdEncoding, bytes.NewReader(bytes.Map(func(c rune) rune {
			if c == '\r' || c == '\n' || c == ' ' || c == '\t' {
				return -1
			}
			return c
		}, body)))
	}
	if cs := strings.ToLower(charset); cs != "" && cs != "utf-8" && cs != "us-ascii" {
		if cr, err := charsetReader(cs, r); err == nil {
			r = cr
		}
	}
	b, _ := io.ReadAll(r)
	if !utf8.Valid(b) {
		b = bytes.ToValidUTF8(b, []byte("�"))
	}
	return string(b)
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n])) + "…"
}

// Part is one decoded text part of a message.
type Part struct {
	Type string // text/plain or text/html
	Text string // decoded (charset, transfer encoding), HTML not stripped
}

// Parts returns the message's text parts, decoded, skipping attachments.
// Each part keeps at most maxPart bytes.
func Parts(data []byte, maxPart int) (textproto.MIMEHeader, []Part) {
	m, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return nil, nil
	}
	body, _ := io.ReadAll(io.LimitReader(m.Body, 4<<20))
	h := textproto.MIMEHeader(m.Header)
	var out []Part
	parts(h, body, 0, maxPart, &out)
	return h, out
}

func parts(h textproto.MIMEHeader, body []byte, depth, max int, out *[]Part) {
	if depth > 5 {
		return
	}
	ctype, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		ctype, params = "text/plain", map[string]string{"charset": "us-ascii"}
	}
	switch {
	case strings.HasPrefix(ctype, "multipart/"):
		mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			part, err := mr.NextRawPart()
			if err != nil {
				return
			}
			if strings.HasPrefix(strings.ToLower(part.Header.Get("Content-Disposition")), "attachment") {
				continue
			}
			b, _ := io.ReadAll(io.LimitReader(part, 4<<20))
			parts(part.Header, b, depth+1, max, out)
		}
	case ctype == "text/plain" || ctype == "text/html":
		t := decodeBody(h.Get("Content-Transfer-Encoding"), params["charset"], body)
		*out = append(*out, Part{Type: ctype, Text: truncateBytes(t, max)})
	}
}
