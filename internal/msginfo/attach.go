package msginfo

import (
	"bytes"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
)

// Attachment is one file in a message, transfer encoding decoded.
type Attachment struct {
	Name   string // file name ("" if the part has none)
	Type   string // media type, e.g. application/pdf
	Inline bool   // shown inside the message (e.g. a signature logo)
	CID    string // Content-ID without <>, for cid: links in the HTML
	Data   []byte
}

// maxMessage caps how much of a message is read for attachments.
const maxMessage = 64 << 20

// Attachments returns the message's files: every part that has a file
// name or is marked as an attachment, and attached messages. The text
// body itself is not included.
func Attachments(data []byte) []Attachment {
	m, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(m.Body, maxMessage))
	var out []Attachment
	attachments(textproto.MIMEHeader(m.Header), body, 0, &out)
	return out
}

func attachments(h textproto.MIMEHeader, body []byte, depth int, out *[]Attachment) {
	if depth > 8 {
		return
	}
	ctype, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		ctype = "application/octet-stream"
	}
	disp, _, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
	name := attachmentName(h)
	if strings.HasPrefix(ctype, "multipart/") {
		mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			part, err := mr.NextRawPart()
			if err != nil {
				return
			}
			b, _ := io.ReadAll(io.LimitReader(part, maxMessage))
			attachments(part.Header, b, depth+1, out)
		}
	}
	if depth == 0 && name == "" && disp != "attachment" {
		return // a single-part message: its body is the text
	}
	isText := ctype == "text/plain" || ctype == "text/html"
	if name == "" && disp != "attachment" && (isText || ctype != "message/rfc822") {
		return // body text, or an unnamed inline part
	}
	*out = append(*out, Attachment{Name: name, Type: ctype, Inline: disp == "inline" || (disp == "" && h.Get("Content-Id") != ""),
		CID:  strings.Trim(h.Get("Content-Id"), "<> \t"),
		Data: decodeRaw(h.Get("Content-Transfer-Encoding"), body)})
}

// decodeRaw undoes the transfer encoding, leaving the bytes as they are.
func decodeRaw(cte string, body []byte) []byte {
	switch strings.ToLower(strings.TrimSpace(cte)) {
	case "base64":
		clean := bytes.Map(func(c rune) rune {
			if c == '\r' || c == '\n' || c == ' ' || c == '\t' {
				return -1
			}
			return c
		}, body)
		b, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, bytes.NewReader(clean)))
		if err != nil && len(b) == 0 {
			return body
		}
		return b
	case "quoted-printable":
		b, _ := io.ReadAll(quotedprintable.NewReader(bytes.NewReader(body)))
		return b
	}
	return body
}

// HTML returns the message's first HTML part (decoded), and whether the
// plain text alternative is missing or only a stub (so the HTML is the
// real content).
func HTML(data []byte) (html string, main bool) {
	_, ps := Parts(data, 8<<20)
	var plain string
	for _, p := range ps {
		switch {
		case p.Type == "text/html" && html == "":
			html = p.Text
		case p.Type == "text/plain" && plain == "":
			plain = strings.TrimSpace(p.Text)
		}
	}
	if html == "" {
		return "", false
	}
	stripped := strings.Join(strings.Fields(tagRe.ReplaceAllString(html, " ")), " ")
	return html, plain == "" || len(plain)*2 < len(stripped)
}
