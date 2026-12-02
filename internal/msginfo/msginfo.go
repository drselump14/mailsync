// Package msginfo extracts a display sender and subject from raw messages,
// decoding RFC 2047 words in any charset (ISO-2022-JP, Shift_JIS, ...).
package msginfo

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"net/mail"
	"strings"

	"golang.org/x/text/encoding/htmlindex"
)

var dec = &mime.WordDecoder{CharsetReader: func(charset string, r io.Reader) (io.Reader, error) {
	enc, err := htmlindex.Get(charset)
	if err != nil {
		return nil, fmt.Errorf("charset %q: %w", charset, err)
	}
	return enc.NewDecoder().Reader(r), nil
}}

func decode(s string) string {
	if out, err := dec.DecodeHeader(s); err == nil {
		s = out
	}
	return strings.Join(strings.Fields(s), " ")
}

// Parse returns the sender's display name (or address) and the subject.
func Parse(data []byte) (from, subject string) {
	hdr := data
	if i := bytes.Index(data, []byte("\r\n\r\n")); i >= 0 {
		hdr = data[:i+4]
	} else if i := bytes.Index(data, []byte("\n\n")); i >= 0 {
		hdr = data[:i+2]
	}
	m, err := mail.ReadMessage(bytes.NewReader(hdr))
	if err != nil {
		return "", ""
	}
	subject = decode(m.Header.Get("Subject"))
	raw := m.Header.Get("From")
	p := mail.AddressParser{WordDecoder: dec}
	if a, err := p.Parse(raw); err == nil {
		if a.Name != "" {
			return a.Name, subject
		}
		return a.Address, subject
	}
	return decode(raw), subject
}
