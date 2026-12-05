package newsletter

import "testing"

func cmsg(headers, body string) []byte {
	return []byte(headers + "Subject: s\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + body)
}

func TestClassify(t *testing.T) {
	s := Senders{"boss@corp.jp": Important, "@shop.example.com": Bulk, "alerts@bank.jp": Important}
	cases := []struct {
		name string
		data []byte
		want Category
	}{
		{"person", cmsg("From: Aya <aya@corp.jp>\r\n", "lunch?"), Important},
		{"list-unsubscribe", cmsg("From: n@x.com\r\nList-Unsubscribe: <https://x.com/u>\r\n", "hi"), Bulk},
		{"precedence", cmsg("From: a@x.com\r\nPrecedence: bulk\r\n", "hi"), Bulk},
		{"auto-submitted", cmsg("From: a@x.com\r\nAuto-Submitted: auto-generated\r\n", "hi"), Bulk},
		{"auto-submitted no", cmsg("From: a@x.com\r\nAuto-Submitted: no\r\n", "hi"), Important},
		{"body jp", cmsg("From: a@x.jp\r\n", "配信停止はこちら https://x.jp/stop"), Bulk},
		{"settings", cmsg("From: a@x.io\r\n", "Change your notification settings"), Bulk},
		{"noreply", cmsg("From: Amazon <shipment-tracking@amazon.co.jp>\r\n", "発送しました"), Bulk},
		{"override important beats header", cmsg("From: alerts@bank.jp\r\nList-Id: <x>\r\n", "hi"), Important},
		{"override important", cmsg("From: Boss <boss@corp.jp>\r\nPrecedence: bulk\r\n", "hi"), Important},
		{"override subdomain", cmsg("From: me@mail.shop.example.com\r\n", "hi"), Bulk},
	}
	for _, c := range cases {
		if got, why := Classify(c.data, s); got != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, got, why, c.want)
		}
	}
}

func TestSendersLookup(t *testing.T) {
	s := Senders{"@example.com": Bulk, "a@example.com": Important, "@jp": Bulk}
	for addr, want := range map[string]Category{"a@example.com": Important, "B@Mail.Example.com": Bulk, "x@other.jp": ""} {
		got, _, _ := s.Lookup(addr)
		if got != want {
			t.Errorf("%s: %q, want %q", addr, got, want)
		}
	}
}
