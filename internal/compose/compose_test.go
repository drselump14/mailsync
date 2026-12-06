package compose

import (
	"bytes"
	"mime"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const orig = "From: Alice Example <alice@example.com>\r\n" +
	"To: Me <me@example.org>, Bob <bob@example.net>\r\n" +
	"Cc: carol@example.net\r\n" +
	"Subject: =?utf-8?q?Lunch_=E2=98=95?=\r\n" +
	"Date: Mon, 02 Nov 2026 10:00:00 +0900\r\n" +
	"Message-ID: <a1@example.com>\r\n" +
	"References: <a0@example.com>\r\n" +
	"\r\n" +
	"Shall we?\r\n> earlier\r\n"

func TestReply(t *testing.T) {
	o, err := Read([]byte(orig))
	if err != nil {
		t.Fatal(err)
	}
	d := o.Reply("Me <me@example.org>", false, []string{"me@example.org"})
	if d.To != `"Alice Example" <alice@example.com>` || d.Cc != "" {
		t.Errorf("to %q cc %q", d.To, d.Cc)
	}
	if d.Subject != "Re: Lunch ☕" || d.InReplyTo != "<a1@example.com>" || d.References != "<a0@example.com> <a1@example.com>" {
		t.Errorf("%q %q %q", d.Subject, d.InReplyTo, d.References)
	}
	if !strings.Contains(d.Body, "Alice Example <alice@example.com> wrote:\n> Shall we?\n>> earlier\n") {
		t.Errorf("body %q", d.Body)
	}
	all := o.Reply("Me <me@example.org>", true, []string{"ME@example.org"})
	if all.Cc != `"Bob" <bob@example.net>, <carol@example.net>` {
		t.Errorf("reply all cc %q", all.Cc)
	}
	if again := prefix("Re: ", "RE: x"); again != "RE: x" {
		t.Error(again)
	}
}

func TestParseRoundTrip(t *testing.T) {
	base := Draft{From: "Me <me@example.org>", To: "a@example.com", Subject: "Hi", InReplyTo: "<x@y>", Body: "hello\n\nbye\n"}
	text := base.Text()
	if lines := strings.Split(text, "\n"); lines[base.BodyLine()-1] != "hello" {
		t.Errorf("body line %d: %q", base.BodyLine(), lines[base.BodyLine()-1])
	}
	d, err := Parse(text+"", base)
	if err != nil {
		t.Fatal(err)
	}
	if d.To != base.To || d.Subject != "Hi" || d.Body != base.Body || d.InReplyTo != "<x@y>" || len(d.Attach) != 0 {
		t.Errorf("%+v", d)
	}
	if _, err := Parse("Tu: x\n\nbody", base); err == nil {
		t.Error("unknown header accepted")
	}
	if !(Draft{From: "x"}).Empty() {
		t.Error("not empty")
	}
}

func TestBuild(t *testing.T) {
	dir := t.TempDir()
	att := filepath.Join(dir, "notes é.txt")
	os.WriteFile(att, []byte("attached"), 0o600)
	d := Draft{From: "Slamet K <me@example.org>", To: "a@example.com, B <b@example.com>", Bcc: "hidden@example.com",
		Subject: "Grüße", Attach: []string{att}, InReplyTo: "<x@y>", Body: "naïve line\n"}
	rc, err := d.Recipients()
	if err != nil || strings.Join(rc, " ") != "a@example.com b@example.com hidden@example.com" {
		t.Fatal(rc, err)
	}
	msg, err := d.Build(time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(msg, []byte("hidden@")) {
		t.Error("Bcc in the message")
	}
	m, err := mail.ReadMessage(bytes.NewReader(msg))
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject")); s != "Grüße" {
		t.Errorf("subject %q", s)
	}
	if m.Header.Get("In-Reply-To") != "<x@y>" || !strings.HasSuffix(m.Header.Get("Message-Id"), "@example.org>") {
		t.Error(m.Header)
	}
	if !bytes.Contains(msg, []byte("na=C3=AFve")) || !bytes.Contains(msg, []byte("YXR0YWNoZWQ=")) || !bytes.Contains(msg, []byte("filename*=utf-8''notes%20%C3%A9.txt")) {
		t.Errorf("%s", msg)
	}
	if _, err := (Draft{From: "me@example.org", To: "not an address"}).Build(time.Now()); err == nil {
		t.Error("bad To accepted")
	}
	if _, err := (Draft{From: "me@example.org"}).Build(time.Now()); err == nil {
		t.Error("no recipient accepted")
	}
}

func TestForward(t *testing.T) {
	raw := "From: a@example.com\r\nSubject: Report\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=XX\r\n\r\n--XX\r\nContent-Type: text/plain\r\n\r\nsee attached\r\n" +
		"--XX\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=r.pdf\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\nJVBERg==\r\n--XX--\r\n"
	o, err := Read([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	d, err := o.Forward("me@example.org", dir)
	if err != nil {
		t.Fatal(err)
	}
	if d.Subject != "Fwd: Report" || !strings.Contains(d.Body, "see attached") || len(d.Attach) != 1 {
		t.Fatalf("%+v", d)
	}
	if b, _ := os.ReadFile(d.Attach[0]); string(b) != "%PDF" {
		t.Errorf("attachment %q", b)
	}
}
