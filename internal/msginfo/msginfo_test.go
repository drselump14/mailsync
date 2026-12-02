package msginfo

import "testing"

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
