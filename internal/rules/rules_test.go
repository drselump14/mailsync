package rules

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/drselump14/mailsync/internal/config"
)

func compile(t *testing.T, rs ...config.Rule) []*Rule {
	t.Helper()
	c, err := Compile(rs)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEvaluate(t *testing.T) {
	yes, no := true, false
	now := time.Now()
	rs := compile(t,
		config.Rule{Name: "otp", Match: config.RuleMatch{OTP: &yes, MaxAge: &config.Duration{Duration: 10 * time.Minute}},
			Run: "mailsync plugin otp", Notify: &no},
		config.Rule{Name: "news", Match: config.RuleMatch{From: `@news\.example$`, Folder: "^INBOX$"},
			Notify: &no, Actions: []string{"read", "archive"}},
		config.Rule{Name: "boss", Match: config.RuleMatch{From: "boss@", Subject: "urgent"}, Sound: "Sosumi", Continue: true},
		config.Rule{Name: "flag work", Match: config.RuleMatch{Account: "^work$"}, Actions: []string{"flag"}},
	)
	cases := []struct {
		name string
		m    Msg
		want []string
	}{
		{"otp", Msg{Account: "home", Folder: "INBOX", OTP: "123456", Date: now}, []string{"otp"}},
		{"stale otp", Msg{Account: "home", Folder: "INBOX", OTP: "123456", Date: now.Add(-time.Hour)}, nil},
		{"news by address", Msg{Account: "home", Folder: "INBOX", From: "News", Addr: "hi@news.example"}, []string{"news"}},
		{"news other folder", Msg{Account: "home", Folder: "Archive", Addr: "hi@news.example"}, nil},
		{"boss continues", Msg{Account: "work", Folder: "INBOX", Addr: "boss@corp.example", Subject: "URGENT: call"}, []string{"boss", "flag work"}},
		{"boss home", Msg{Account: "home", Folder: "INBOX", Addr: "boss@corp.example", Subject: "urgent"}, []string{"boss"}},
		{"nothing", Msg{Account: "home", Folder: "INBOX", Addr: "a@b.example"}, nil},
	}
	for _, c := range cases {
		p := Evaluate(rs, &c.m, now, false)
		if len(p.Rules) != len(c.want) {
			t.Errorf("%s: rules %v, want %v", c.name, p.Rules, c.want)
			continue
		}
		for i := range c.want {
			if p.Rules[i] != c.want[i] {
				t.Errorf("%s: rules %v, want %v", c.name, p.Rules, c.want)
			}
		}
	}
	m := Msg{Account: "work", Addr: "boss@x", Subject: "urgent"}
	p := Evaluate(rs, &m, now, false)
	if !p.Notify || p.Sound != "Sosumi" || len(p.Actions) != 1 || p.Actions[0] != "flag" {
		t.Fatalf("plan = %+v", p)
	}
	m = Msg{Account: "home", Folder: "INBOX", OTP: "1", Date: now}
	if p := Evaluate(rs, &m, now, false); p.Notify || len(p.Runs) != 1 || p.Runs[0].Rule != "otp" {
		t.Fatalf("otp plan = %+v", p)
	}
}

func TestBodyMatchReadsFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "msg")
	os.WriteFile(f, []byte("Subject: hi\r\nContent-Type: text/plain\r\n\r\nPlease review the Quarterly Report.\r\n"), 0o600)
	rs := compile(t, config.Rule{Name: "report", Match: config.RuleMatch{Body: "quarterly report"}})
	if p := Evaluate(rs, &Msg{Path: f}, time.Now(), false); !p.Matched() {
		t.Fatal("body rule did not match")
	}
	if p := Evaluate(rs, &Msg{Raw: []byte("Subject: x\r\n\r\nnothing here\r\n")}, time.Now(), false); p.Matched() {
		t.Fatal("matched unrelated body")
	}
}

func TestNewsletterMatch(t *testing.T) {
	yes, no := true, false
	rs := compile(t,
		config.Rule{Name: "newsletters", Match: config.RuleMatch{Newsletter: &yes}, Notify: &no, Actions: []string{"read"}},
		config.Rule{Name: "personal", Match: config.RuleMatch{Newsletter: &no}},
	)
	news := &Msg{Raw: []byte("From: shop@x.jp\r\nList-Unsubscribe: <https://x.jp/u>\r\nList-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n\r\nセール\r\n")}
	if p := Evaluate(rs, news, time.Now(), false); len(p.Rules) != 1 || p.Rules[0] != "newsletters" || p.Notify {
		t.Errorf("newsletter: %+v", p)
	}
	if news.Unsubscribe == nil || !news.Unsubscribe.OneClick {
		t.Errorf("plugins should get the unsubscribe info: %+v", news.Unsubscribe)
	}
	friend := &Msg{Raw: []byte("From: friend@x.jp\r\n\r\n明日会おう\r\n")}
	if p := Evaluate(rs, friend, time.Now(), false); len(p.Rules) != 1 || p.Rules[0] != "personal" {
		t.Errorf("personal: %+v", p)
	}
}
