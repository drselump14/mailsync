package newsletter

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func msg(headers, body string) []byte {
	return []byte(strings.ReplaceAll(headers+"\n\n"+body, "\n", "\r\n"))
}

func TestDetect(t *testing.T) {
	for _, tc := range []struct {
		name   string
		data   []byte
		method string
		source string
		url    string
	}{
		{"header one-click", msg("From: a@x.com\nList-Unsubscribe: <mailto:u@x.com>, <https://x.com/u?id=1>\nList-Unsubscribe-Post: List-Unsubscribe=One-Click\nContent-Type: text/plain", "hi"),
			"one-click", "header", "https://x.com/u?id=1"},
		{"header link only (no POST header)", msg("From: a@x.com\nList-Unsubscribe: <https://x.com/u>", "hi"),
			"link", "header", "https://x.com/u"},
		{"header mailto only", msg("From: a@x.com\nList-Unsubscribe: <mailto:leave@x.com?subject=unsubscribe>", "hi"),
			"mailto", "header", ""},
		{"Japanese HTML anchor", msg("From: shop@x.jp\nContent-Type: text/html; charset=utf-8",
			`<p>セール中</p><a href="https://x.jp/mail/stop?k=1&amp;u=2">メール配信の停止はこちら</a>`),
			"link", "body", "https://x.jp/mail/stop?k=1&u=2"},
		{"English anchor by href", msg("From: n@x.com\nContent-Type: text/html", `<a href="https://x.com/unsubscribe/abc">click here</a>`),
			"link", "body", "https://x.com/unsubscribe/abc"},
		{"Japanese plain text, URL after the phrase", msg("From: shop@x.jp\nContent-Type: text/plain; charset=utf-8",
			"お得な情報\n■配信停止をご希望の方\nhttps://x.jp/optout?id=9\n"),
			"link", "body", "https://x.jp/optout?id=9"},
		{"Indonesian", msg("From: toko@x.id\nContent-Type: text/plain", "Promo!\nKlik di sini untuk berhenti berlangganan: https://x.id/stop"),
			"link", "body", "https://x.id/stop"},
		{"phrase without a link", msg("From: x@x.jp\nContent-Type: text/plain; charset=utf-8", "配信設定はマイページから変更できます。"),
			"", "body", ""},
		{"calendar invitation is not a newsletter", msg("From: cal@google.com\nContent-Type: multipart/alternative; boundary=b",
			"--b\nContent-Type: text/plain\n\nTo stop receiving these emails, go to Calendar settings https://calendar.google.com/x\n--b\nContent-Type: text/calendar\n\nBEGIN:VCALENDAR\n--b--"),
			"", "", ""},
		{"order confirmation", msg("From: shop@x.jp\nContent-Type: text/plain; charset=utf-8", "ご注文ありがとうございます。発送は明日です。"),
			"", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := Detect(tc.data)
			if i.Method() != tc.method || i.Source != tc.source || i.URL != tc.url {
				t.Errorf("got %+v (method %q), want method %q source %q url %q", i, i.Method(), tc.method, tc.source, tc.url)
			}
			if i.Newsletter != (tc.source != "") {
				t.Errorf("Newsletter = %v", i.Newsletter)
			}
		})
	}
}

func TestUnsubscribe(t *testing.T) {
	var gotBody, gotCT string
	ok := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody, gotCT = string(b), r.Header.Get("Content-Type")
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
		}
	}))
	defer ok.Close()
	refuse := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }))
	defer refuse.Close()

	var opened []string
	open := func(u string) error { opened = append(opened, u); return nil }
	ctx := context.Background()

	how, err := Unsubscribe(ctx, Info{OneClick: true, URL: ok.URL + "/u"}, open, ok.Client())
	if err != nil || how != "one-click" || gotBody != "List-Unsubscribe=One-Click" || gotCT != "application/x-www-form-urlencoded" || len(opened) != 0 {
		t.Errorf("one-click: %q %v body=%q ct=%q opened=%v", how, err, gotBody, gotCT, opened)
	}
	// Refused one-click falls back to the page.
	how, err = Unsubscribe(ctx, Info{OneClick: true, URL: refuse.URL + "/u"}, open, refuse.Client())
	if err != nil || !strings.HasPrefix(how, "opened link") || len(opened) != 1 {
		t.Errorf("refused: %q %v opened=%v", how, err, opened)
	}
	how, _ = Unsubscribe(ctx, Info{Mailto: "mailto:leave@x.com"}, open, nil)
	if how != "opened mailto" || opened[len(opened)-1] != "mailto:leave@x.com" {
		t.Errorf("mailto: %q %v", how, opened)
	}
	if _, err := Unsubscribe(ctx, Info{Newsletter: true}, open, nil); err == nil {
		t.Error("no link: want an error")
	}
}

func TestGroup(t *testing.T) {
	d := func(day int) time.Time { return time.Date(2026, 11, day, 0, 0, 0, 0, time.UTC) }
	link := func(u string) Info { return Info{Newsletter: true, URL: u, Source: "body"} }
	ms := []Mail{
		{From: "Trip.com <deals@trip.com>", Account: "caps", Subject: "old", Date: d(1), Info: link("https://trip.com/u/old")},
		{From: "Trip.com <Deals@Trip.com>", Account: "cakmet", Subject: "new", Date: d(20), Info: link("https://trip.com/u/new")},
		{From: "deals@trip.com", Account: "caps", Subject: "no link", Date: d(25), Info: Info{Newsletter: true, Source: "body"}},
		{From: "PayPayカード <info@paypay-card.co.jp>", Account: "botoks", Subject: "x", Date: d(10), Info: Info{Newsletter: true, OneClick: true, URL: "https://p/u", Source: "header"}},
		{From: "friend@x.jp", Account: "botoks", Date: d(28)}, // not a newsletter
	}
	done := Unsubscribed{"deals@trip.com": {At: d(15), Method: "one-click"}}
	ss := Group(ms, done)
	if len(ss) != 2 {
		t.Fatalf("%d senders: %+v", len(ss), ss)
	}
	tr := ss[0]
	if tr.Addr != "deals@trip.com" || tr.Count != 3 || tr.Name != "Trip.com" || tr.Subject != "no link" || !tr.Last.Equal(d(25)) {
		t.Errorf("trip: %+v", tr)
	}
	// Newest mail with a link wins over the newer one without.
	if tr.Info.URL != "https://trip.com/u/new" {
		t.Errorf("trip link: %q", tr.Info.URL)
	}
	if strings.Join(tr.Accounts, ",") != "cakmet,caps" || !tr.Unsubscribed.Equal(d(15)) || tr.Since != 2 {
		t.Errorf("trip accounts/unsub: %+v", tr)
	}
	if ss[1].Addr != "info@paypay-card.co.jp" || ss[1].Info.Method() != "one-click" {
		t.Errorf("paypay: %+v", ss[1])
	}
}

func TestUnsubscribedRoundTrip(t *testing.T) {
	p := t.TempDir() + "/state/unsubscribed.json"
	u, err := LoadUnsubscribed(p)
	if err != nil || len(u) != 0 {
		t.Fatalf("missing file: %v %v", u, err)
	}
	u["a@x.com"] = Done{At: time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), Method: "one-click"}
	if err := u.Save(p); err != nil {
		t.Fatal(err)
	}
	got, err := LoadUnsubscribed(p)
	if err != nil || got["a@x.com"].Method != "one-click" {
		t.Errorf("%v %v", got, err)
	}
}
