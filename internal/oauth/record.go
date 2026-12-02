package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"
)

const (
	tsFmt = "2006-01-02 15:04"
	// Renew this many seconds before the server-side expiry.
	expiryMargin = 300
)

// Record is the stored credential. JSON layout identical to oama's (the
// email is written as {"unEmailAddress": "..."}; a plain string is accepted).
type Record struct {
	Email        *string `json:"-"`
	Service      *string `json:"service"`
	Scope        *string `json:"scope"`
	RefreshToken *string `json:"refresh_token"`
	AccessToken  string  `json:"access_token"`
	TokenType    string  `json:"token_type"`
	ExpDate      *string `json:"exp_date"`
	ExpiresIn    float64 `json:"-"`
}

type wireRecord struct {
	Email        json.RawMessage `json:"email"`
	Service      *string         `json:"service"`
	Scope        *string         `json:"scope"`
	RefreshToken *string         `json:"refresh_token"`
	AccessToken  string          `json:"access_token"`
	TokenType    string          `json:"token_type"`
	ExpDate      *string         `json:"exp_date"`
	ExpiresIn    json.RawMessage `json:"expires_in"`
}

func (r Record) MarshalJSON() ([]byte, error) {
	var email json.RawMessage = []byte("null")
	if r.Email != nil {
		b, _ := json.Marshal(map[string]string{"unEmailAddress": *r.Email})
		email = b
	}
	exp, _ := json.Marshal(r.ExpiresIn)
	return json.Marshal(wireRecord{Email: email, Service: r.Service, Scope: r.Scope, RefreshToken: r.RefreshToken,
		AccessToken: r.AccessToken, TokenType: r.TokenType, ExpDate: r.ExpDate, ExpiresIn: exp})
}

func (r *Record) UnmarshalJSON(b []byte) error {
	var w wireRecord
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	if w.AccessToken == "" && !strings.Contains(string(b), `"access_token"`) {
		return fmt.Errorf("record has no access_token")
	}
	*r = Record{Service: w.Service, Scope: w.Scope, RefreshToken: w.RefreshToken,
		AccessToken: w.AccessToken, TokenType: w.TokenType, ExpDate: w.ExpDate}
	if len(w.Email) > 0 && string(w.Email) != "null" {
		var s string
		if json.Unmarshal(w.Email, &s) == nil {
			r.Email = &s
		} else {
			var wrapped struct {
				Un string `json:"unEmailAddress"`
			}
			if err := json.Unmarshal(w.Email, &wrapped); err != nil {
				return fmt.Errorf("email: %w", err)
			}
			r.Email = &wrapped.Un
		}
	}
	v, err := numOrStr(w.ExpiresIn)
	if err != nil {
		return fmt.Errorf("expires_in: %w", err)
	}
	if v != nil {
		r.ExpiresIn = *v
	}
	return nil
}

// numOrStr accepts a JSON number, numeric string, or null/absent.
func numOrStr(raw json.RawMessage) (*float64, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return &f, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("expected number, got %s", raw)
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return nil, err
	}
	return &f, nil
}

func ptr(s string) *string { return &s }

var now = time.Now

func expDateFor(expiresIn float64) string {
	t := now().UTC().Add(time.Duration(int64(expiresIn)-expiryMargin) * time.Second)
	return t.Format(tsFmt) + " UTC"
}

// isExpired: unparseable or missing dates count as expired.
func isExpired(exp *string) bool {
	if exp == nil {
		return true
	}
	s := strings.TrimSpace(*exp)
	if len(s) > 16 {
		s = s[:16]
	}
	t, err := time.Parse(tsFmt, s)
	if err != nil {
		return true
	}
	return now().UTC().After(t)
}

// tokenResponse from the token endpoint.
type tokenResponse struct {
	AccessToken  string
	TokenType    string
	ExpiresIn    *float64
	RefreshToken *string
	Scope        *string
}

func parseToken(body []byte) (*tokenResponse, bool) {
	var w struct {
		AccessToken  *string         `json:"access_token"`
		TokenType    *string         `json:"token_type"`
		ExpiresIn    json.RawMessage `json:"expires_in"`
		RefreshToken *string         `json:"refresh_token"`
		Scope        *string         `json:"scope"`
	}
	if json.Unmarshal(body, &w) != nil || w.AccessToken == nil {
		return nil, false
	}
	t := &tokenResponse{AccessToken: *w.AccessToken, TokenType: "Bearer", RefreshToken: w.RefreshToken, Scope: w.Scope}
	if w.TokenType != nil {
		t.TokenType = *w.TokenType
	}
	if v, err := numOrStr(w.ExpiresIn); err == nil {
		t.ExpiresIn = v
	} else {
		return nil, false
	}
	return t, true
}

// ---- PKCE (RFC 7636) ----

const pkceChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.~"

type pkce struct{ Verifier, Challenge string }

func randInt(n int) int {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		panic(err)
	}
	return int(v.Int64())
}

func makeChallenge(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func newPKCE() pkce {
	const maxLen, minLen = 128, 43
	lo := (maxLen*7 + 9) / 10
	n := max(minLen, lo+randInt(maxLen-lo+1))
	b := make([]byte, n)
	for i := range b {
		b[i] = pkceChars[randInt(len(pkceChars))]
	}
	v := string(b)
	return pkce{Verifier: v, Challenge: makeChallenge(v)}
}
