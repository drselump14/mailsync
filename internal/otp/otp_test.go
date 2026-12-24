package otp

import "testing"

func TestFind(t *testing.T) {
	cases := []struct {
		name, subject, body, want string
	}{
		{"en plain", "Your verification code", "Hi,\n\nYour verification code is 482913. It expires in 10 minutes.", "482913"},
		{"code in subject", "482913 is your Example verification code", "", "482913"},
		{"google prefix", "Google verification code", "G-482913 is your Google verification code.", "482913"},
		{"ja full-width", "【Example】認証コードのお知らせ", "認証コード：４８２９１３\n有効期限は10分です。", "482913"},
		{"ja one-time", "ワンタイムパスワード", "ワンタイムパスワードは 7391 です。", "7391"},
		{"spaced", "Sign-in code", "Your sign-in code: 482 913", "482913"},
		{"code before keyword", "Login", "482913 is your one-time passcode.", "482913"},
		{"alnum strong", "Verify", "Your verification code: K7Q2ZP", "K7Q2ZP"},
		{"otp word", "OTP for login", "Use OTP 58210 to continue. Do not share it.", "58210"},
		{"prefers code over year", "Security code", "© 2026 Example Inc.\nYour security code is 640211", "640211"},

		{"html in plain text, digits in link host", "Verify Your Account", `<p>Your verification code is:</p> 482913 <p>This code will expire in 10 minutes.</p> <br><p>If you didn't expect this, <a href="http://url6300.verify.example.com/ls/click?upn=u001.cC">change your password</a>.</p>`, "482913"},
		{"bare link host", "Verify Your Account", "Your verification code is: 482913\nurl6300.verify.example.com", "482913"},
		{"only a link", "Verify Your Account", "Verify here: http://url6300.verify.example.com/ls/click", ""},
		{"code right after a tag", "Verify", "<b>Verification code</b><td>482913</td>", "482913"},
		{"link before ja keyword", "確認", "https://example.com/a認証コード：482913", "482913"},

		{"no keyword", "Your order has shipped", "Order #48291355 will arrive Tuesday.", ""},
		{"amount", "Payment received", "Thank you, we received ¥12,345 for invoice 2026-001.", ""},
		{"promo with weak keyword", "Sale", "Use code SAVE20 for 20% off", ""},
		{"year near code", "Verification code", "Your verification code will be sent in 2026.", ""},
		{"jp postal code", "確認", "〒123-4567 東京都", ""},
		{"date", "Security code changed", "Your security code was updated on 2026/12/01 10:15.", ""},
		{"far away number", "Verification code", "Your verification code is below.\n" + pad(300) + "Call 0120443355", ""},
		{"zoom invite", "Meeting invitation", "Join Zoom Meeting https://zoom.us/j/123\nMeeting ID: 812 3456 7890\nPasscode: 4821", ""},
		{"zoom ja", "会議のご案内", "ミーティングID: 812 3456 7890\nパスコード: 4821", ""},
		{"booking", "Your booking", "Your flight booking confirmation code is 482913.", ""},
		{"weak without hint", "Newsletter", "Promo code: 482913 for members", ""},
		{"weak with hint", "Sign in to Example", "Your code is 482913", "482913"},
		{"order number", "確認コード", "確認コードを送信しました。注文番号: 2381774", ""},
	}
	for _, c := range cases {
		if got := Find(c.subject, c.body); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func pad(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = 'x'
		if i%10 == 9 {
			b[i] = ' '
		}
	}
	return string(b)
}
