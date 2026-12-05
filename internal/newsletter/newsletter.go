// Package newsletter finds mail you can unsubscribe from, and
// unsubscribes.
//
// A message is a newsletter when it offers a way out: a List-Unsubscribe
// header (RFC 2369; most bulk senders), or an unsubscribe link or phrase
// in the body, in English, Japanese or Indonesian ("unsubscribe",
// "配信停止", "メール配信の設定", "berhenti berlangganan", ...).
// Unsubscribing uses one-click (RFC 8058: an HTTPS POST, no page to
// visit) when the sender supports it, else opens the link.
package newsletter

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/msginfo"
)

// Info is how a message can be unsubscribed from.
type Info struct {
	Newsletter bool   `json:"newsletter"`          // it offers a way to unsubscribe
	OneClick   bool   `json:"one_click,omitempty"` // URL accepts an RFC 8058 POST
	URL        string `json:"url,omitempty"`       // https/http unsubscribe link
	Mailto     string `json:"mailto,omitempty"`    // mailto: unsubscribe address
	Source     string `json:"source,omitempty"`    // "header" or "body"
	Phrase     string `json:"phrase,omitempty"`    // body phrase that matched
}

// Method names how Unsubscribe would act: "one-click", "link",
// "mailto", or "" (no way found, though the mail mentions one).
func (i Info) Method() string {
	switch {
	case i.OneClick:
		return "one-click"
	case i.URL != "":
		return "link"
	case i.Mailto != "":
		return "mailto"
	}
	return ""
}

// phraseRe finds unsubscribe wording. Japanese mail rarely says one word:
// 配信停止 / 配信解除 / 購読解除 and the settings pages (メール配信の設定,
// 配信設定) are all ways out.
var phraseRe = regexp.MustCompile(`(?i)` +
	`unsubscribe|opt[- ]?out|stop receiving|email preferences|` +
	`manage (?:your )?(?:email|subscription|notification|mail)s? (?:preferences|settings)|` +
	`配信(?:の)?停止|配信(?:の)?解除|購読(?:の)?(?:解除|停止)|登録(?:の)?解除|` +
	`メルマガ(?:の)?(?:解除|停止)|メールマガジン(?:の)?(?:配信)?(?:停止|解除)|` +
	`配信を(?:ご)?希望(?:され|し)ない|受信(?:を)?停止|(?:メール)?配信(?:の)?設定|オプトアウト|` +
	`berhenti berlangganan`)

var (
	anchorRe = regexp.MustCompile(`(?is)<a\s[^>]*?href\s*=\s*["']([^"']+)["'][^>]*>(.*?)</a>`)
	tagRe    = regexp.MustCompile(`(?s)<[^>]+>`)
	urlRe    = regexp.MustCompile(`https?://[^\s<>"'」）)]+`)
	angleRe  = regexp.MustCompile(`<([^>]+)>`)
)

// Detect reads a whole message.
func Detect(data []byte) Info {
	h, parts := msginfo.Parts(data, 512<<10)
	if h == nil {
		return Info{}
	}
	return detect(h, parts, data)
}

func detect(h textproto.MIMEHeader, parts []msginfo.Part, data []byte) Info {
	if i := FromHeader(h.Get("List-Unsubscribe"), h.Get("List-Unsubscribe-Post")); i.Newsletter {
		return i
	}
	// Calendar invitations end with "to stop receiving these emails…"
	// (notification settings), but they aren't newsletters.
	if bytes.Contains(bytes.ToLower(data), []byte("text/calendar")) {
		return Info{}
	}
	return FromBody(parts)
}

// FromHeader reads List-Unsubscribe ("<https://…>, <mailto:…>") and
// List-Unsubscribe-Post ("List-Unsubscribe=One-Click").
func FromHeader(list, post string) Info {
	var i Info
	for _, m := range angleRe.FindAllStringSubmatch(list, -1) {
		u := strings.TrimSpace(m[1])
		switch low := strings.ToLower(u); {
		case strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "http://"):
			if i.URL == "" {
				i.URL = u
			}
		case strings.HasPrefix(low, "mailto:"):
			if i.Mailto == "" {
				i.Mailto = u
			}
		}
	}
	if i.URL == "" && i.Mailto == "" {
		return Info{}
	}
	i.Newsletter, i.Source = true, "header"
	// RFC 8058: one-click needs HTTPS and the POST header.
	i.OneClick = strings.HasPrefix(strings.ToLower(i.URL), "https://") &&
		strings.Contains(strings.ToLower(post), "list-unsubscribe=one-click")
	return i
}

// FromBody looks for unsubscribe wording and its link: an <a> whose text
// or href says unsubscribe, else a URL just after (or before) the phrase.
func FromBody(parts []msginfo.Part) Info {
	var i Info
	for _, p := range parts {
		if p.Type == "text/html" {
			for _, m := range anchorRe.FindAllStringSubmatch(p.Text, -1) {
				href := html.UnescapeString(strings.TrimSpace(m[1]))
				text := html.UnescapeString(tagRe.ReplaceAllString(m[2], " "))
				ph := phraseRe.FindString(text)
				if ph == "" {
					ph = phraseRe.FindString(href)
				}
				if ph == "" {
					continue
				}
				i.Newsletter, i.Source = true, "body"
				if i.Phrase == "" {
					i.Phrase = ph
				}
				if setLink(&i, href) {
					return i
				}
			}
		}
	}
	for _, p := range parts {
		t := p.Text
		if p.Type == "text/html" {
			t = html.UnescapeString(tagRe.ReplaceAllString(t, " "))
		}
		for _, loc := range phraseRe.FindAllStringIndex(t, -1) {
			i.Newsletter, i.Source = true, "body"
			if i.Phrase == "" {
				i.Phrase = t[loc[0]:loc[1]]
			}
			// "配信停止はこちら https://…": the link follows; "https://… (unsubscribe)" precedes.
			after := t[loc[1]:min(len(t), loc[1]+400)]
			if u := urlRe.FindString(after); u != "" && setLink(&i, u) {
				return i
			}
			before := t[max(0, loc[0]-300):loc[0]]
			if us := urlRe.FindAllString(before, -1); len(us) > 0 && setLink(&i, us[len(us)-1]) {
				return i
			}
		}
	}
	return i
}

func setLink(i *Info, u string) bool {
	switch low := strings.ToLower(u); {
	case strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "http://"):
		i.URL = u
		return true
	case strings.HasPrefix(low, "mailto:"):
		if i.Mailto == "" {
			i.Mailto = u
		}
	}
	return false
}

// Opener opens a URL (https or mailto) for the user, e.g. `open URL`.
type Opener func(url string) error

// Unsubscribe acts on i: a one-click POST when supported (no browser),
// else opens the link (or the mailto) for the user to finish. It returns
// what it did: "one-click", "opened link", "opened mailto".
func Unsubscribe(ctx context.Context, i Info, open Opener, client *http.Client) (string, error) {
	if i.OneClick {
		err := oneClick(ctx, i.URL, client)
		if err == nil {
			return "one-click", nil
		}
		// Some senders advertise one-click but refuse the POST: fall back.
		if open == nil {
			return "", err
		}
		if oerr := open(i.URL); oerr != nil {
			return "", fmt.Errorf("%v; opening the link: %w", err, oerr)
		}
		return "opened link (one-click failed: " + err.Error() + ")", nil
	}
	if open == nil {
		return "", fmt.Errorf("no one-click unsubscribe")
	}
	switch {
	case i.URL != "":
		return "opened link", open(i.URL)
	case i.Mailto != "":
		return "opened mailto", open(i.Mailto)
	}
	return "", fmt.Errorf("no unsubscribe link found")
}

// oneClick sends the RFC 8058 POST.
func oneClick(ctx context.Context, u string, client *http.Client) error {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(url.Values{"List-Unsubscribe": {"One-Click"}}.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "mailsync")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 400 {
		return fmt.Errorf("one-click: HTTP %d", resp.StatusCode)
	}
	return nil
}
