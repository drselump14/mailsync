package privacy

import (
	"regexp"
	"testing"
)

func TestRedact(t *testing.T) {
	extra := []*regexp.Regexp{regexp.MustCompile(`(?i)slamet`)}
	for in, want := range map[string]string{
		"Hi Slamet, mail bob.x+1@mail.example.co.jp now":         "Hi [hidden], mail b***@mail.example.co.jp now",
		"see https://x.jp/reset?token=abc&u=a@b.jp, or www.x.jp": "see [link] or [link]",
		"call 090-1234-5678 or +81 (0)90 1234 5678":              "call [number] or [number]",
		"電話０９０－１２３４－５６７８まで":                                      "電話[number]まで",
		"card 4111 1111 1111 1111.":                              "card [number].",
		"2026-12-21 14:00-15:00, room 305, $1,200":               "2026-12-21 14:00-15:00, room 305, $1,200",
		"on 2026/12/21 090-1234-5678":                            "on 2026/12/21 [number]",
		"ring 0312345678www.x.jp/a, herehttps://x.jp":            "ring [number][link] here[link]",
		"root@host in /Users/jane/x, 飲み会@新宿":                     "r***@host in ~/x, 飲み会@新宿",
		"password: hunter2 ok":                                   "password: [hidden] ok",
		"パスワードは abc123":                                          "パスワードは [hidden]",
		"〒150-0001 渋谷区":                                          "[postcode] 渋谷区",
	} {
		if got := Redact(in, extra); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
	for in, want := range map[string]string{"ken@corp.jp": "k***@corp.jp", "a@b.jp": "***@b.jp", "mailto:ken@corp.jp": "k***@corp.jp", "bob=x.com@b.jp": "b***@b.jp"} {
		if got := Redact(in, nil); got != want || Redact(got, nil) != want {
			t.Errorf("%s: %s", in, got)
		}
	}
	if Name(`"a@b.jp"`, "a@b.jp") != "" || Name("Bob", "a@b.jp") != "Bob" {
		t.Error("name")
	}
}
