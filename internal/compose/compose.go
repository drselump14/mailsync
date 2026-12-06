// Package compose writes, reads back and builds outgoing mail: a draft is a
// plain text file (headers, a blank line, the body) edited in $EDITOR, as in
// mutt; Build turns it into a MIME message for a sendmail-like command.
package compose

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/msginfo"
)

// Draft is a message being written. InReplyTo and References are not in
// the file: they come from the message replied to.
type Draft struct {
	From, To, Cc, Bcc, Subject string
	Attach                     []string // file paths
	InReplyTo, References      string
	Body                       string
}

// Text is the file the editor opens.
func (d Draft) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\nTo: %s\nCc: %s\nBcc: %s\nSubject: %s\n", d.From, d.To, d.Cc, d.Bcc, d.Subject)
	if len(d.Attach) == 0 {
		b.WriteString("Attach: \n")
	}
	for _, a := range d.Attach {
		fmt.Fprintf(&b, "Attach: %s\n", a)
	}
	b.WriteString("\n" + d.Body)
	return b.String()
}

// BodyLine is the 1-based line the body starts on in Text.
func (d Draft) BodyLine() int { return 5 + max(1, len(d.Attach)) + 2 }

// Parse reads an edited draft back; base supplies what the file does not
// hold (the reply headers).
func Parse(text string, base Draft) (Draft, error) {
	d := Draft{InReplyTo: base.InReplyTo, References: base.References}
	head, body, ok := strings.Cut(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n")
	if !ok { // no body: everything is headers
		head, body = strings.TrimRight(text, "\n"), ""
	}
	var last *string
	for _, line := range strings.Split(head, "\n") {
		if line == "" {
			continue
		}
		if (line[0] == ' ' || line[0] == '\t') && last != nil { // folded
			*last += " " + strings.TrimSpace(line)
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			return d, fmt.Errorf("header line without a colon: %q", line)
		}
		v = strings.TrimSpace(v)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "from":
			d.From, last = v, &d.From
		case "to":
			d.To, last = v, &d.To
		case "cc":
			d.Cc, last = v, &d.Cc
		case "bcc":
			d.Bcc, last = v, &d.Bcc
		case "subject":
			d.Subject, last = v, &d.Subject
		case "attach":
			if v != "" {
				d.Attach = append(d.Attach, expand(v))
			}
			last = nil
		default:
			return d, fmt.Errorf("unknown header %q (From To Cc Bcc Subject Attach)", k)
		}
	}
	d.Body = body
	return d, nil
}

func expand(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[1:])
		}
	}
	return p
}

// Empty reports whether nothing was written (the editor was quit without
// filling anything in).
func (d Draft) Empty() bool {
	return strings.TrimSpace(d.To+d.Cc+d.Bcc) == "" && strings.TrimSpace(d.Body) == ""
}

// Recipients are every To, Cc and Bcc address.
func (d Draft) Recipients() ([]string, error) {
	var out []string
	for _, h := range []struct{ name, v string }{{"To", d.To}, {"Cc", d.Cc}, {"Bcc", d.Bcc}} {
		as, err := addrs(h.v)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", h.name, err)
		}
		for _, a := range as {
			out = append(out, a.Address)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no recipient")
	}
	return out, nil
}

func addrs(v string) ([]*mail.Address, error) {
	if strings.TrimSpace(strings.Trim(v, ", ")) == "" {
		return nil, nil
	}
	return mail.ParseAddressList(strings.Trim(strings.TrimSpace(v), ","))
}

// FromAddr is the address in From.
func (d Draft) FromAddr() (string, error) {
	a, err := mail.ParseAddress(d.From)
	if err != nil {
		return "", fmt.Errorf("From: %v", err)
	}
	return a.Address, nil
}

// Build makes the message to send (Bcc is left out of it).
func (d Draft) Build(now time.Time) ([]byte, error) {
	from, err := mail.ParseAddress(d.From)
	if err != nil {
		return nil, fmt.Errorf("From: %v", err)
	}
	if _, err := d.Recipients(); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	h := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%s: %s\r\n", k, v)
		}
	}
	h("From", from.String())
	for _, f := range []struct{ name, v string }{{"To", d.To}, {"Cc", d.Cc}} {
		as, _ := addrs(f.v)
		var s []string
		for _, a := range as {
			s = append(s, a.String())
		}
		h(f.name, strings.Join(s, ",\r\n "))
	}
	h("Subject", mime.QEncoding.Encode("utf-8", d.Subject))
	h("Date", now.Format(time.RFC1123Z))
	h("Message-ID", newID(from.Address, now))
	h("In-Reply-To", d.InReplyTo)
	h("References", d.References)
	h("MIME-Version", "1.0")

	body := strings.ReplaceAll(strings.ReplaceAll(d.Body, "\r\n", "\n"), "\n", "\r\n")
	if len(d.Attach) == 0 {
		h("Content-Type", "text/plain; charset=utf-8")
		h("Content-Transfer-Encoding", "quoted-printable")
		b.WriteString("\r\n")
		writeQP(&b, body)
		return b.Bytes(), nil
	}
	mw := multipart.NewWriter(&b)
	h("Content-Type", mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": mw.Boundary()}))
	b.WriteString("\r\n")
	pw, _ := mw.CreatePart(textproto.MIMEHeader{
		"Content-Type":              {"text/plain; charset=utf-8"},
		"Content-Transfer-Encoding": {"quoted-printable"},
	})
	writeQP(pw, body)
	for _, p := range d.Attach {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("Attach: %v", err)
		}
		name := filepath.Base(p)
		ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
		if ct == "" {
			ct = "application/octet-stream"
		}
		pw, _ := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {ct},
			"Content-Disposition":       {mime.FormatMediaType("attachment", map[string]string{"filename": name})},
			"Content-Transfer-Encoding": {"base64"},
		})
		enc := base64.StdEncoding.EncodeToString(data)
		for len(enc) > 76 {
			fmt.Fprintf(pw, "%s\r\n", enc[:76])
			enc = enc[76:]
		}
		fmt.Fprintf(pw, "%s\r\n", enc)
	}
	mw.Close()
	return b.Bytes(), nil
}

func writeQP(w interface{ Write([]byte) (int, error) }, s string) {
	q := quotedprintable.NewWriter(w)
	q.Write([]byte(s))
	q.Close()
}

func newID(from string, now time.Time) string {
	r := make([]byte, 8)
	rand.Read(r)
	host := "mailsync.local"
	if _, d, ok := strings.Cut(from, "@"); ok {
		host = d
	}
	return fmt.Sprintf("<%d.%s@%s>", now.UnixNano(), hex.EncodeToString(r), host)
}

// --- replies and forwards ---

// Original is what a reply or forward needs from the message.
type Original struct {
	hdr  mail.Header
	data []byte
	doc  msginfo.Doc // decoded (any charset) subject, from and body
}

// Read parses a message for Reply and Forward.
func Read(data []byte) (*Original, error) {
	m, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	doc, _ := msginfo.Readable(data, 1<<20)
	return &Original{hdr: m.Header, data: data, doc: doc}, nil
}

var dec mime.WordDecoder

func (o *Original) get(k string) string {
	switch k {
	case "Subject":
		return o.doc.Subject
	case "From":
		return o.doc.From
	}
	v := o.hdr.Get(k)
	if s, err := dec.DecodeHeader(v); err == nil {
		return s
	}
	return v
}

func (o *Original) list(k string) []*mail.Address {
	as, err := o.hdr.AddressList(k)
	if err != nil {
		return nil
	}
	return as
}

// Addresses are every address in To, Cc and Delivered-To (to pick which of
// your addresses the mail was sent to).
func (o *Original) Addresses() []string {
	var out []string
	for _, k := range []string{"To", "Cc"} {
		for _, a := range o.list(k) {
			out = append(out, strings.ToLower(a.Address))
		}
	}
	for _, v := range o.hdr["Delivered-To"] {
		out = append(out, strings.ToLower(strings.TrimSpace(v)))
	}
	return out
}

// Reply drafts an answer from from (a "Name <addr>"); all: also to every
// other recipient, minus the addresses in own.
func (o *Original) Reply(from string, all bool, own []string) Draft {
	mine := map[string]bool{}
	for _, a := range own {
		mine[strings.ToLower(a)] = true
	}
	to := o.list("Reply-To")
	if len(to) == 0 {
		to = o.list("From")
	}
	seen := map[string]bool{}
	join := func(as []*mail.Address) string {
		var s []string
		for _, a := range as {
			k := strings.ToLower(a.Address)
			if seen[k] || (mine[k] && len(as) > 1) {
				continue
			}
			seen[k] = true
			s = append(s, a.String())
		}
		return strings.Join(s, ", ")
	}
	d := Draft{From: from, To: join(to)}
	if all {
		var cc []*mail.Address
		for _, a := range append(o.list("To"), o.list("Cc")...) {
			if !mine[strings.ToLower(a.Address)] {
				cc = append(cc, a)
			}
		}
		d.Cc = join(cc)
	}
	d.Subject = prefix("Re: ", o.get("Subject"))
	id := strings.TrimSpace(o.hdr.Get("Message-Id"))
	d.InReplyTo = id
	d.References = strings.TrimSpace(strings.Join(strings.Fields(o.hdr.Get("References")+" "+id), " "))
	doc := o.doc
	when := ""
	if t, err := o.hdr.Date(); err == nil {
		when = "On " + t.Format("Mon, 2 Jan 2006 at 15:04") + ", "
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n\n%s%s wrote:\n", when, o.get("From"))
	sc := bufio.NewScanner(strings.NewReader(strings.TrimRight(doc.Body, "\n")))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if l := sc.Text(); strings.HasPrefix(l, ">") || l == "" {
			b.WriteString(">" + l + "\n")
		} else {
			b.WriteString("> " + l + "\n")
		}
	}
	d.Body = b.String()
	return d
}

// Forward drafts the message forwarded inline; its attachments are written
// to dir and attached.
func (o *Original) Forward(from, dir string) (Draft, error) {
	d := Draft{From: from, Subject: prefix("Fwd: ", o.get("Subject"))}
	doc := o.doc
	var b strings.Builder
	b.WriteString("\n\n---------- Forwarded message ----------\n")
	for _, k := range []string{"From", "Date", "Subject", "To", "Cc"} {
		if v := o.get(k); v != "" {
			fmt.Fprintf(&b, "%s: %s\n", k, v)
		}
	}
	b.WriteString("\n" + strings.TrimRight(doc.Body, "\n") + "\n")
	d.Body = b.String()
	for i, a := range msginfo.Attachments(o.data) {
		if a.Inline && a.CID != "" {
			continue // pictures inside the HTML
		}
		name := filepath.Base(a.Name)
		if name == "" || name == "." || name == "/" {
			name = fmt.Sprintf("attachment-%d", i+1)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return d, err
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, a.Data, 0o600); err != nil {
			return d, err
		}
		d.Attach = append(d.Attach, p)
	}
	return d, nil
}

func prefix(p, subject string) string {
	s := strings.TrimSpace(subject)
	if len(s) >= len(p) && strings.EqualFold(s[:len(p)], p) {
		return s
	}
	if p == "Fwd: " && len(s) >= 4 && strings.EqualFold(s[:4], "fw: ") {
		return s
	}
	return p + s
}
