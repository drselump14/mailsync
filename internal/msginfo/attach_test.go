package msginfo

import (
	"strings"
	"testing"
)

const mixed = "From: a@x\r\nSubject: s\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=B\r\n\r\n" +
	"--B\r\nContent-Type: multipart/alternative; boundary=C\r\n\r\n" +
	"--C\r\nContent-Type: text/plain\r\n\r\nsee html\r\n" +
	"--C\r\nContent-Type: text/html\r\n\r\n<p>The real content is in this html part, long enough.</p>\r\n--C--\r\n" +
	"--B\r\nContent-Type: image/png\r\nContent-Id: <logo>\r\nContent-Disposition: inline; filename=logo.png\r\nContent-Transfer-Encoding: base64\r\n\r\niVBORw==\r\n" +
	"--B\r\nContent-Type: application/pdf; name=\"=?UTF-8?B?6KaL56mN5pu4LnBkZg==?=\"\r\nContent-Disposition: attachment\r\nContent-Transfer-Encoding: base64\r\n\r\nJVBERi0x\r\n--B--\r\n"

func TestAttachments(t *testing.T) {
	as := Attachments([]byte(mixed))
	if len(as) != 2 {
		t.Fatalf("got %d: %+v", len(as), as)
	}
	if as[0].Name != "logo.png" || !as[0].Inline || string(as[0].Data[:4]) != "\x89PNG" {
		t.Fatalf("logo: %+v", as[0])
	}
	if as[1].Name != "見積書.pdf" || as[1].Type != "application/pdf" || as[1].Inline || string(as[1].Data) != "%PDF-1" {
		t.Fatalf("pdf: %+v", as[1])
	}
	h, main := HTML([]byte(mixed))
	if !strings.Contains(h, "<p>The real content") || !main {
		t.Fatalf("html %q main %v", h, main)
	}
	if as := Attachments([]byte("From: a@x\r\n\r\nhello\r\n")); len(as) != 0 {
		t.Fatalf("plain message: %+v", as)
	}
	if _, main := HTML([]byte("From: a@x\r\n\r\nhello\r\n")); main {
		t.Fatal("plain message has no html")
	}
}
