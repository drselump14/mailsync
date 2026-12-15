package compose

import (
	"reflect"
	"testing"
)

func TestMailto(t *testing.T) {
	for link, want := range map[string]Draft{
		"mailto:a%2Bb@x.jp?Subject=Hi%20there&cc=c@x.jp&body=one%0D%0Atwo":          {To: "a+b@x.jp", Cc: "c@x.jp", Subject: "Hi there", Body: "one\ntwo\n"},
		"MAILTO:a+b@x.jp,c@x.jp?to=d@x.jp&amp;bcc=e@x.jp":                           {To: "a+b@x.jp,c@x.jp, d@x.jp", Bcc: "e@x.jp"},
		"mailto:?subject=%E4%BC%9A%E8%AD%B0+1":                                      {Subject: "会議+1"},
		"mailto:a@x.jp?subject=x%0ABcc:%20evil@x.jp&attach=/etc/passwd&from=z@x.jp": {To: "a@x.jp", Subject: "x Bcc: evil@x.jp"},
		"mailto:a@x.jp?subject=100%":                                                {To: "a@x.jp", Subject: "100%"},
		"a@x.jp":                                                                    {To: "a@x.jp"},
	} {
		if d, err := Mailto(link); err != nil || !reflect.DeepEqual(d, want) {
			t.Errorf("%s: %+v, %v", link, d, err)
		}
	}
	for _, bad := range []string{"https://x.jp", "bob", ""} {
		if _, err := Mailto(bad); err == nil {
			t.Errorf("%q taken", bad)
		}
	}
}
