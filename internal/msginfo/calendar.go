package msginfo

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"net/textproto"
	"strings"
)

// Calendars returns the message's calendar parts (invitations and .ics
// attachments), decoded.
func Calendars(data []byte) []string {
	m, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	body, _ := io.ReadAll(m.Body)
	var out []string
	calendars(textproto.MIMEHeader(m.Header), body, 0, &out)
	return out
}

func calendars(h textproto.MIMEHeader, body []byte, depth int, out *[]string) {
	if depth > 5 {
		return
	}
	ctype, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		return
	}
	switch {
	case strings.HasPrefix(ctype, "multipart/"):
		mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			part, err := mr.NextRawPart()
			if err != nil {
				return
			}
			b, _ := io.ReadAll(part)
			calendars(part.Header, b, depth+1, out)
		}
	case ctype == "text/calendar" || ctype == "application/ics" ||
		strings.HasSuffix(strings.ToLower(attachmentName(h)), ".ics"):
		*out = append(*out, decodeBody(h.Get("Content-Transfer-Encoding"), params["charset"], body))
	}
}
