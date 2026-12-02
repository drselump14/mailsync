package msginfo

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for _, tc := range []struct{ raw, from, subj string }{
		{"From: Alice <a@x.com>\r\nSubject: Hello\r\n\r\nbody", "Alice", "Hello"},
		{"From: b@x.com\nSubject: plain\n\nbody", "b@x.com", "plain"},
		// ISO-2022-JP encoded-words (common in Japanese mail)
		{"From: =?ISO-2022-JP?B?GyRCOzNFRBsoQg==?= <y@x.jp>\r\nSubject: =?ISO-2022-JP?B?GyRCJDMkcyRLJEEkTxsoQg==?=\r\n\r\n", "山田", "こんにちは"},
		{"From: =?UTF-8?Q?Jos=C3=A9?= <j@x.com>\r\nSubject: =?utf-8?B?5pel5pys6Kqe?=\r\n\r\n", "José", "日本語"},
		{"Subject: folded\r\n line\r\n\r\n", "", "folded line"},
	} {
		f, s := Parse([]byte(tc.raw))
		if f != tc.from || s != tc.subj {
			t.Errorf("Parse(%q) = %q, %q; want %q, %q", tc.raw[:20], f, s, tc.from, tc.subj)
		}
	}
}

func TestParseAllPreview(t *testing.T) {
	for name, tc := range map[string]struct{ raw, id, preview string }{
		"plain":                               {"Message-ID: <a@x>\r\nSubject: s\r\n\r\nHello there,\r\nsee you   soon.\r\n", "<a@x>", "Hello there, see you soon."},
		"quoted reply dropped":                {"Subject: s\r\n\r\nSure!\r\n> old text\r\n> more\r\n", "", "Sure!"},
		"qp utf8":                             {"Subject: s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\nCaf=C3=A9 =E6=97=A5=E6=9C=AC\r\n", "", "Café 日本"},
		"base64 iso-2022-jp":                  {"Subject: s\r\nContent-Type: text/plain; charset=ISO-2022-JP\r\nContent-Transfer-Encoding: base64\r\n\r\nGyRCJDMkcyRLJEEkTxsoQg==\r\n", "", "こんにちは"},
		"multipart alternative prefers plain": {"Subject: s\r\nContent-Type: multipart/alternative; boundary=B\r\n\r\n--B\r\nContent-Type: text/html\r\n\r\n<p>html <b>version</b></p>\r\n--B\r\nContent-Type: text/plain\r\n\r\nplain version\r\n--B--\r\n", "", "plain version"},
		"html only":                           {"Subject: s\r\nContent-Type: multipart/mixed; boundary=B\r\n\r\n--B\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<style>x{}</style><p>Hi &amp; welcome</p>\r\n--B\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment\r\n\r\nPDF\r\n--B--\r\n", "", "Hi & welcome"},
		"long truncated":                      {"Subject: s\r\n\r\n" + strings.Repeat("word ", 40) + "\r\n", "", strings.TrimSpace(strings.Repeat("word ", 16)) + "…"},
	} {
		in := ParseAll([]byte(tc.raw))
		if in.MessageID != tc.id || in.Preview != tc.preview {
			t.Errorf("%s: id=%q preview=%q; want %q %q", name, in.MessageID, in.Preview, tc.id, tc.preview)
		}
	}
}

func TestExtractStubPlainAndAttachments(t *testing.T) {
	raw := "Subject: s\r\nContent-Type: multipart/mixed; boundary=M\r\n\r\n--M\r\n" +
		"Content-Type: multipart/alternative; boundary=A\r\n\r\n--A\r\nContent-Type: text/plain\r\n\r\nView in browser\r\n" +
		"--A\r\nContent-Type: text/html\r\n\r\n<p>Your invoice for November is ready. Thanks for being a customer of ours.</p>\r\n--A--\r\n" +
		"--M\r\nContent-Type: application/pdf; name=\"=?UTF-8?B?6KuL5rGC5pu4LnBkZg==?=\"\r\nContent-Disposition: attachment; filename=\"=?UTF-8?B?6KuL5rGC5pu4LnBkZg==?=\"\r\n\r\nPDF\r\n--M--\r\n"
	d := Extract([]byte(raw), 32<<10)
	for _, want := range []string{"View in browser", "invoice for November", "請求書.pdf"} {
		if !strings.Contains(d.Body, want) {
			t.Errorf("body missing %q: %q", want, d.Body)
		}
	}
	// A real plain part (not a stub) is used alone.
	full := strings.Replace(raw, "View in browser", "Your invoice for November is ready, a long enough plain text version of the html one.", 1)
	if d := Extract([]byte(full), 32<<10); strings.Count(d.Body, "invoice for November") != 1 {
		t.Errorf("plain+html duplicated: %q", d.Body)
	}
}
