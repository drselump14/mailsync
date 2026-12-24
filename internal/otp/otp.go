// Package otp finds one-time codes (verification / login codes) in mail.
//
// A candidate code counts only near an OTP keyword ("verification code",
// "認証コード", "one-time password", ...). Years, amounts, order numbers,
// postal codes and dates are skipped, and so are links and HTML tags (some
// senders put HTML in the plain text part).
package otp

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Strong keywords name a one-time code explicitly; weak ones ("your code")
// only allow numeric codes, must be close, and count only when the subject
// looks like an OTP mail.
var (
	strongRe = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`verification\s+code`, `verify\s+code`, `security\s+code`, `confirmation\s+code`,
		`authentication\s+code`, `authorization\s+code`, `access\s+code`, `login\s+code`,
		`log[- ]in\s+code`, `sign[- ]?in\s+code`, `one[- ]time\s+(?:pass(?:word|code)|code|pin|key)`,
		`(?:^|[^/.=?&_\w-])otp\b`, `passcode`, `\b2fa\b`, `two[- ](?:factor|step)`, `\bmfa\b`,
		`認証コード`, `確認コード`, `検証コード`, `承認コード`, `ログインコード`, `セキュリティコード`,
		`ワンタイムパスワード`, `ワンタイムコード`, `ワンタイム`, `パスコード`, `認証番号`,
		`código\s+de\s+(?:verificación|seguridad|acceso)`, `code\s+de\s+(?:vérification|sécurité|confirmation)`,
		`bestätigungscode`, `verifizierungscode`, `sicherheitscode`, `kode\s+(?:verifikasi|otp)`,
		`验证码`, `驗證碼`, `校验码`, `인증\s*번호`, `인증\s*코드`,
	}, "|"))
	// subjects of OTP mails (enables weak keywords in the body)
	hintRe = regexp.MustCompile(`(?i)code|コード|\botp\b|passcode|パスワード|認証|verif|sign.?in|log.?in|ログイン|security|セキュリティ|2fa|one.?time|ワンタイム|本人確認`)
	// Meeting invites carry a "passcode"; bookings a "confirmation code".
	meetingRe = regexp.MustCompile(`(?i)meeting\s*id|ミーティング\s*id|zoom\.us/|teams\.microsoft\.com|webex`)
	bookingRe = regexp.MustCompile(`(?i)booking|reservation|itinerary|flight|予約|宿泊|搭乗|チェックイン`)
	passRe    = regexp.MustCompile(`(?i)passcode|パスコード`)
	confirmRe = regexp.MustCompile(`(?i)confirmation|確認コード`)

	weakRe = regexp.MustCompile(`(?i)your\s+code|code\s+is|\bcode\s*[:：]|\bverif(?:y|ication)\b|本人確認`)

	numRe   = regexp.MustCompile(`\d{3}[ -]\d{3}(?:\d)?|\d{4}[ -]\d{4}|\d{4,8}`)
	alnumRe = regexp.MustCompile(`\b[A-Z0-9]{6,8}\b`)
	// "http://url6300.verify.example.com/…": tracking links hold digits and keywords
	markupRe = regexp.MustCompile(`(?i)https?://[!#-;=?-~]+|</?[a-z][^<>]*>`)
	gpfxRe   = regexp.MustCompile(`\b[A-Z]{1,3}-(\d{4,8})\b`) // "G-482913"
)

const (
	maxAfter      = 160 // chars after a keyword
	maxBefore     = 60  // chars before a keyword ("482913 is your code")
	maxWeakAfter  = 40
	maxWeakBefore = 20
)

type span struct{ a, b int }

// Find returns the most likely one-time code in a message, or "".
func Find(subject, body string) string {
	// Subject first: "482913 is your verification code".
	subject = norm.NFKC.String(subject)
	if c := find(subject, true); c != "" {
		return c
	}
	if len(body) > 16<<10 {
		body = body[:16<<10]
	}
	return find(norm.NFKC.String(body), hintRe.MatchString(subject))
}

func find(t string, allowWeak bool) string {
	meeting, booking := meetingRe.MatchString(t), bookingRe.MatchString(t)
	t = markupRe.ReplaceAllString(t, " ")
	var strong [][]int
	for _, k := range strongRe.FindAllStringIndex(t, -1) {
		kw := t[k[0]:k[1]]
		if (meeting && passRe.MatchString(kw)) || (booking && confirmRe.MatchString(kw)) {
			continue
		}
		strong = append(strong, k)
	}
	// Without an OTP-ish subject: no weak keywords, code right at the keyword.
	var weak [][]int
	after, before := maxAfter, maxBefore
	if allowWeak {
		weak = weakRe.FindAllStringIndex(t, -1)
	} else {
		after, before = maxWeakAfter, maxWeakBefore
	}
	if len(strong) == 0 && len(weak) == 0 {
		return ""
	}
	best, bestScore := "", 1<<30
	consider := func(code string, s span, numeric bool) {
		if !plausible(t, s, code, numeric) {
			return
		}
		score := 1 << 30
		for _, k := range strong {
			score = min(score, distance(k, s, after, before))
		}
		for _, k := range weak {
			if numeric {
				score = min(score, 2*distance(k, s, maxWeakAfter, maxWeakBefore))
			}
		}
		if !numeric {
			score += 20 // prefer digits when both are near
		}
		if score < bestScore {
			best, bestScore = code, score
		}
	}
	for _, m := range gpfxRe.FindAllStringSubmatchIndex(t, -1) {
		consider(t[m[2]:m[3]], span{m[0], m[1]}, true)
	}
	for _, m := range numRe.FindAllStringIndex(t, -1) {
		code := strings.NewReplacer(" ", "", "-", "").Replace(t[m[0]:m[1]])
		consider(code, span{m[0], m[1]}, true)
	}
	for _, m := range alnumRe.FindAllStringIndex(t, -1) {
		code := t[m[0]:m[1]]
		if isMixed(code) {
			consider(code, span{m[0], m[1]}, false)
		}
	}
	return best
}

// distance from keyword k to candidate s in characters (runes), or a huge
// number when out of range. Codes after the keyword are preferred.
func distance(k []int, s span, after, before int) int {
	const far = 1 << 30
	switch {
	case s.a >= k[1]:
		return within(runeLen(s.a-k[1]), after, 1)
	case s.b <= k[0]:
		return within(runeLen(k[0]-s.b), before, 2)
	}
	return far // overlapping (e.g. "2FA")
}

func within(d, limit, weight int) int {
	if d > limit {
		return 1 << 30
	}
	return d * weight
}

// runeLen approximates characters from a byte gap (CJK is 3 bytes).
func runeLen(n int) int { return n }

// isMixed: letters and at least two digits (not a word, not a plain number).
func isMixed(s string) bool {
	var l, d int
	for _, r := range s {
		switch {
		case unicode.IsDigit(r):
			d++
		case unicode.IsLetter(r):
			l++
		}
	}
	return l > 0 && d >= 2
}

// plausible rejects numbers that are clearly something else.
func plausible(t string, s span, code string, numeric bool) bool {
	prev := lastRune(t[:s.a])
	next := firstRune(t[s.b:])
	// part of a longer number, decimal, amount, time, date, path, URL, phone
	if strings.ContainsRune("0123456789/$¥€£#+@_=&?%", prev) || strings.ContainsRune("0123456789,%/@_=&", next) {
		return false
	}
	// "url6300", "v4821": part of a word
	if prev >= 'a' && prev <= 'z' || prev >= 'A' && prev <= 'Z' {
		return false
	}
	// "10:15", "3.14", "1,234" — but "code: 482913" is fine
	if strings.ContainsRune(".,:", prev) && unicode.IsDigit(lastRune(t[:s.a-len(string(prev))])) {
		return false
	}
	if next == '.' && len(t) > s.b+1 && unicode.IsDigit(rune(t[s.b+1])) {
		return false
	}
	if !numeric {
		return true
	}
	rest := strings.TrimSpace(t[s.b:min(len(t), s.b+12)])
	for _, unit := range []string{"円", "年", "月", "日", "時", "分", "秒", "件", "個", "名", "yen", "jpy", "usd", "ドル"} {
		if strings.HasPrefix(strings.ToLower(rest), unit) {
			return false
		}
	}
	if len(code) == 4 && (strings.HasPrefix(code, "19") || strings.HasPrefix(code, "20")) {
		return false // a year
	}
	before := strings.ToLower(t[max(0, s.a-12):s.a])
	for _, w := range []string{"order", "no.", "invoice", "注文", "番号:", "tel", "phone", "電話", "〒", "id:", "account", "口座"} {
		if strings.Contains(before, w) {
			return false
		}
	}
	return true
}

func lastRune(s string) rune {
	r := []rune(s)
	if len(r) == 0 {
		return ' '
	}
	return r[len(r)-1]
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return ' '
}
