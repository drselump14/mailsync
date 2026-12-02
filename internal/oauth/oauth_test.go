package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

type memStore struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memStore) Get(e string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[e]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}
func (s *memStore) Put(e, d string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[e] = d
	return nil
}
func (s *memStore) Describe(string) string { return "in memory" }

func testEnv(t *testing.T, svc Service) (*Env, *memStore) {
	st := &memStore{m: map[string]string{}}
	def, _ := builtin("google")
	return &Env{StateDir: t.TempDir(), ConfigFile: "test.yaml", Services: map[string]Service{"svc": merge(def, svc)}, Store: st}, st
}

// --- ported from oama-rs ---

func TestPKCE(t *testing.T) {
	if got := makeChallenge("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"); got != "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM" {
		t.Fatal(got) // RFC 7636 appendix B
	}
	for i := 0; i < 50; i++ {
		if n := len(newPKCE().Verifier); n < 43 || n > 128 {
			t.Fatal(n)
		}
	}
}

func TestDecodeHaskellRecord(t *testing.T) {
	j := `{"access_token":"ya29","email":{"unEmailAddress":"a@b.c"},"exp_date":"2025-11-21 11:47 UTC","expires_in":3599,"refresh_token":"1//x","scope":"https://mail.google.com/","service":"google","token_type":"Bearer"}`
	var r Record
	if err := json.Unmarshal([]byte(j), &r); err != nil {
		t.Fatal(err)
	}
	if r.ExpiresIn != 3599 || *r.Email != "a@b.c" || !isExpired(r.ExpDate) {
		t.Fatalf("%+v", r)
	}
	back, _ := json.Marshal(r)
	if !strings.Contains(string(back), `"email":{"unEmailAddress":"a@b.c"}`) {
		t.Fatal(string(back))
	}
	var r2 Record
	json.Unmarshal(back, &r2)
	if *r2.Email != "a@b.c" || *r2.RefreshToken != "1//x" {
		t.Fatalf("%+v", r2)
	}
	var plain Record
	json.Unmarshal([]byte(`{"access_token":"a","token_type":"b","email":"p@q.r"}`), &plain)
	if *plain.Email != "p@q.r" {
		t.Fatal("plain email")
	}
	var nulls Record
	if err := json.Unmarshal([]byte(`{"access_token":"a","email":null,"exp_date":null,"expires_in":3599.5,"refresh_token":null,"scope":null,"service":null,"token_type":"Bearer"}`), &nulls); err != nil || nulls.Email != nil {
		t.Fatalf("nulls: %v %+v", err, nulls)
	}
}

func TestExpiry(t *testing.T) {
	if isExpired(ptr(expDateFor(3600))) || !isExpired(ptr(expDateFor(0))) || !isExpired(ptr("garbage")) || !isExpired(nil) {
		t.Fatal("expiry")
	}
}

func TestTokenResponseVariants(t *testing.T) {
	tk, ok := parseToken([]byte(`{"access_token":"x","expires_in":"3600"}`))
	if !ok || *tk.ExpiresIn != 3600 || tk.TokenType != "Bearer" {
		t.Fatalf("%+v", tk)
	}
	if _, ok := parseToken([]byte(`{"error":"invalid_grant"}`)); ok {
		t.Fatal("error parsed as token")
	}
}

func TestConfigParseAndMerge(t *testing.T) {
	var c Configuration
	if err := yaml.Unmarshal([]byte(Template), &c); err != nil || c.Encryption.GPG() || c.Services["google"].ClientID == "" {
		t.Fatalf("template: %v %+v", err, c)
	}
	y := "encryption:\n  tag: GPG\n  contents: ABCD\nservices:\n  x:\n    auth_http_method: GET\n    token_params_mode: RequestBodyForm\n    unknown_field: 1\n"
	if err := yaml.Unmarshal([]byte(y), &c); err != nil || !c.Encryption.GPG() || c.Encryption.Contents != "ABCD" ||
		c.Services["x"].AuthHTTPMethod != GET || c.Services["x"].TokenParamsMode != RequestBodyForm {
		t.Fatalf("%v %+v", err, c)
	}
	def, _ := builtin("google")
	m := merge(def, Service{AuthScope: "s", ClientID: "id"})
	if m.AuthScope != "s" || m.Prompt != "consent" || m.ClientID != "id" {
		t.Fatalf("%+v", m)
	}
}

func TestLoadTenantAndCmds(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	cfg := filepath.Join(dir, "c.yaml")
	os.WriteFile(cfg, []byte("encryption:\n  tag: KEYRING\nservices:\n  microsoft:\n    client_id_cmd: echo cid\n    tenant: contoso\n"), 0o600)
	env, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s, err := env.Service("microsoft")
	if err != nil || s.ClientID != "cid" || !strings.Contains(s.TokenEndpoint, "/contoso/") || s.TokenParamsMode != RequestBodyForm {
		t.Fatalf("%v %+v", err, s)
	}
	if _, ok := env.Store.(KeyringStore); !ok {
		t.Fatal("expected keyring store")
	}
	if _, err := env.Service("nope"); err == nil {
		t.Fatal("unknown service accepted")
	}
}

// --- flows against fake servers ---

func tokenServer(t *testing.T, h func(form url.Values) (int, string)) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		form := url.Values{}
		if strings.Contains(r.Header.Get("Content-Type"), "json") {
			var m map[string]string
			json.Unmarshal(b, &m)
			for k, v := range m {
				form.Set(k, v)
			}
		} else {
			form, _ = url.ParseQuery(string(b))
		}
		code, body := h(form)
		w.WriteHeader(code)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func seed(st *memStore, exp string, refresh string) {
	b, _ := json.Marshal(&Record{Email: ptr("u@x.com"), Service: ptr("svc"), RefreshToken: ptr(refresh),
		AccessToken: "old", TokenType: "Bearer", ExpDate: ptr(exp), ExpiresIn: 3600, Scope: ptr("orig-scope")})
	st.m["u@x.com"] = string(b)
}

func TestAccessRenewRotation(t *testing.T) {
	calls := 0
	srv := tokenServer(t, func(f url.Values) (int, string) {
		calls++
		if f.Get("grant_type") != "refresh_token" || f.Get("refresh_token") != "r1" || f.Get("client_id") != "cid" {
			return 400, `{"error":"bad_request"}`
		}
		return 200, `{"access_token":"new","expires_in":3599,"refresh_token":"r2"}`
	})
	env, st := testEnv(t, Service{TokenEndpoint: srv.URL, ClientID: "cid", ClientSecret: "sec"})

	seed(st, expDateFor(3600), "r1") // fresh: no refresh
	if tok, err := env.Access(context.Background(), "u@x.com"); err != nil || tok != "old" || calls != 0 {
		t.Fatalf("fresh: %q %v calls=%d", tok, err, calls)
	}
	seed(st, "2000-01-01 00:00 UTC", "r1") // expired: refresh + rotation
	tok, err := env.Access(context.Background(), "u@x.com")
	if err != nil || tok != "new" || calls != 1 {
		t.Fatalf("expired: %q %v calls=%d", tok, err, calls)
	}
	var r Record
	json.Unmarshal([]byte(st.m["u@x.com"]), &r)
	if *r.RefreshToken != "r2" || *r.Scope != "orig-scope" || isExpired(r.ExpDate) {
		t.Fatalf("stored: %+v", r)
	}
	// forced renew with the rotated token
	srv2 := tokenServer(t, func(f url.Values) (int, string) {
		if f.Get("refresh_token") != "r2" {
			return 400, `{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`
		}
		return 200, `{"access_token":"newer","expires_in":"3600"}`
	})
	env.Services["svc"] = merge(env.Services["svc"], Service{TokenEndpoint: srv2.URL, ClientID: "cid"})
	if exp, err := env.Renew(context.Background(), "u@x.com"); err != nil || exp == "" {
		t.Fatal(exp, err)
	}
	seed(st, "2000-01-01 00:00 UTC", "revoked")
	_, err = env.Access(context.Background(), "u@x.com")
	var oe *OAuthError
	if !errors.As(err, &oe) || oe.Code != "invalid_grant" || !strings.Contains(err.Error(), "authorize") {
		t.Fatalf("invalid_grant: %v", err)
	}
	if _, err := env.Access(context.Background(), "nobody@x.com"); !errors.As(err, new(ErrNotAuthorized)) {
		t.Fatalf("missing record: %v", err)
	}
}

func TestDeviceFlow(t *testing.T) {
	var sleeps []time.Duration
	deviceSleep = func(_ context.Context, d time.Duration) error { sleeps = append(sleeps, d); return nil }
	defer func() { deviceSleep = func(ctx context.Context, d time.Duration) error { return nil } }()
	polls := 0
	tok := tokenServer(t, func(f url.Values) (int, string) {
		if f.Get("device_code") != "dev123" {
			return 400, `{"error":"bad"}`
		}
		polls++
		switch polls {
		case 1:
			return 400, `{"error":"authorization_pending"}`
		case 2:
			return 400, `{"error":"slow_down"}`
		}
		return 200, `{"access_token":"at","refresh_token":"rt","expires_in":3600}`
	})
	da := tokenServer(t, func(f url.Values) (int, string) {
		return 200, `{"device_code":"dev123","user_code":"ABCD","verification_url":"https://g.co/device","interval":"2","expires_in":600}`
	})
	env, st := testEnv(t, Service{AuthEndpoint: da.URL, TokenEndpoint: tok.URL, TokenParamsMode: RequestBodyForm, ClientID: "cid"})
	var out strings.Builder
	if err := env.Authorize(context.Background(), "svc", "u@x.com", AuthorizeOpts{Device: true, Out: &out}); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(sleeps) != "[2s 2s 7s]" {
		t.Fatalf("sleeps = %v (slow_down must add 5s)", sleeps)
	}
	if !strings.Contains(out.String(), "https://g.co/device") || !strings.Contains(out.String(), "ABCD") {
		t.Fatal(out.String())
	}
	var r Record
	json.Unmarshal([]byte(st.m["u@x.com"]), &r)
	if r.AccessToken != "at" || *r.RefreshToken != "rt" || *r.Service != "svc" || *r.Email != "u@x.com" {
		t.Fatalf("%+v", r)
	}
}

func TestAuthCodeFlow(t *testing.T) {
	var gotVerifier, gotRedirect string
	tok := tokenServer(t, func(f url.Values) (int, string) {
		gotVerifier, gotRedirect = f.Get("code_verifier"), f.Get("redirect_uri")
		if f.Get("code") != "the-code" || f.Get("grant_type") != "authorization_code" {
			return 400, `{"error":"invalid_request"}`
		}
		return 200, `{"access_token":"at","refresh_token":"rt","expires_in":3600,"scope":"s"}`
	})
	challenges := make(chan string, 1)
	authz := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		challenges <- q.Get("code_challenge")
		if q.Get("login_hint") != "u@x.com" || q.Get("code_challenge_method") != "S256" || q.Get("prompt") != "consent" {
			http.Error(w, "bad auth request: "+r.URL.RawQuery, 400)
			return
		}
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=the-code&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	}))
	defer authz.Close()
	env, st := testEnv(t, Service{AuthEndpoint: authz.URL, TokenEndpoint: tok.URL, ClientID: "cid", ClientSecret: "sec"})

	// The "browser": opens /start and follows redirects to the callback.
	opened := make(chan string, 1)
	openBrowser = func(u string) { opened <- u }
	pages := make(chan string, 1)
	go func() {
		resp, err := http.Get(<-opened)
		if err != nil {
			pages <- err.Error()
			return
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		pages <- string(b)
	}()
	var out strings.Builder
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := env.Authorize(ctx, "svc", "u@x.com", AuthorizeOpts{Open: true, Out: &out}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if makeChallenge(gotVerifier) != <-challenges || !strings.HasPrefix(gotRedirect, "http://localhost:") {
		t.Fatalf("PKCE/redirect mismatch: %q %q", gotVerifier, gotRedirect)
	}
	var r Record
	json.Unmarshal([]byte(st.m["u@x.com"]), &r)
	if r.AccessToken != "at" || *r.Scope != "s" {
		t.Fatalf("%+v", r)
	}
	if page := <-pages; !strings.Contains(page, "Received new refresh and access tokens") {
		t.Fatalf("browser page: %q", page)
	}
}

func TestAuthCodeFlowDenied(t *testing.T) {
	authz := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Query().Get("redirect_uri")+"?error=access_denied&error_description=nope", http.StatusFound)
	}))
	defer authz.Close()
	env, _ := testEnv(t, Service{AuthEndpoint: authz.URL, TokenEndpoint: "http://127.0.0.1:1", ClientID: "cid"})
	opened := make(chan string, 1)
	openBrowser = func(u string) { opened <- u }
	go func() {
		if resp, err := http.Get(<-opened); err == nil {
			resp.Body.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := env.Authorize(ctx, "svc", "u@x.com", AuthorizeOpts{Open: true, Out: io.Discard})
	var oe *OAuthError
	if !errors.As(err, &oe) || oe.Code != "access_denied" {
		t.Fatalf("want access_denied (no hang), got %v", err)
	}
}
