package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Param is one request parameter; empty values are dropped (oama's None).
type param struct{ k, v string }

var httpClient = &http.Client{Timeout: 60 * time.Second}

// send returns the body whatever the HTTP status: OAuth servers report errors
// as JSON bodies on 4xx.
func send(ctx context.Context, method HTTPMethod, mode ParamsMode, endpoint string, ps []param) ([]byte, error) {
	vals := url.Values{}
	obj := map[string]string{}
	for _, p := range ps {
		if p.v != "" {
			vals.Add(p.k, p.v)
			obj[p.k] = p.v
		}
	}
	m := http.MethodPost
	if method == GET {
		m = http.MethodGet
	}
	u := endpoint
	var body io.Reader
	ctype := ""
	switch mode {
	case RequestBody:
		b, _ := json.Marshal(obj)
		body, ctype = bytes.NewReader(b), "application/json"
	case RequestBodyForm:
		body, ctype = strings.NewReader(vals.Encode()), "application/x-www-form-urlencoded"
	default: // QueryString
		pu, err := url.Parse(endpoint)
		if err != nil {
			return nil, fmt.Errorf("invalid URL %s: %w", endpoint, err)
		}
		q := pu.Query()
		for k, vs := range vals {
			for _, v := range vs {
				q.Add(k, v)
			}
		}
		pu.RawQuery = q.Encode()
		u = pu.String()
	}
	req, err := http.NewRequestWithContext(ctx, m, u, body)
	if err != nil {
		return nil, err
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("User-Agent", "mailsync-oauth (oama-compatible)")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request to %s failed: %w", endpoint, err)
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func urlWithQuery(endpoint string, ps []param) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("invalid URL %s: %w", endpoint, err)
	}
	q := u.Query()
	for _, p := range ps {
		if p.v != "" {
			q.Add(p.k, p.v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// OAuthError is an error response from the authorization server.
type OAuthError struct{ Code, Desc string }

func (e *OAuthError) Error() string {
	if e.Desc != "" {
		return e.Code + ": " + e.Desc
	}
	return e.Code
}

var (
	errPending  = errors.New("authorization_pending")
	errSlowDown = errors.New("slow_down")
)

func fetchToken(ctx context.Context, s Service, ps []param) (*tokenResponse, error) {
	body, err := send(ctx, s.TokenHTTPMethod, s.TokenParamsMode, s.TokenEndpoint, ps)
	if err != nil {
		return nil, err
	}
	if t, ok := parseToken(body); ok {
		return t, nil
	}
	var e struct {
		Error string `json:"error"`
		Desc  string `json:"error_description"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		switch e.Error {
		case "authorization_pending":
			return nil, errPending
		case "slow_down":
			return nil, errSlowDown
		}
		return nil, &OAuthError{Code: e.Error, Desc: e.Desc}
	}
	return nil, fmt.Errorf("unexpected token endpoint response: %s", strings.TrimSpace(string(body)))
}

// ---- records ----

// lock takes the same per-email flock as oama-rs, so concurrent access from
// mailsync and the oama CLI does a single refresh.
func (e *Env) lock(email string) (func(), error) {
	p := filepath.Join(e.StateDir, "."+email+".lock")
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("can't lock %s: %w", p, err)
	}
	return func() { f.Close() }, nil
}

// ErrNotAuthorized means `authorize` must be run first.
type ErrNotAuthorized struct{ Email string }

func (e ErrNotAuthorized) Error() string {
	return "can't find authorization record for " + e.Email +
		"; run `mailsync oauth authorize <service> " + e.Email + "` (or `oama authorize`) first"
}

func (e *Env) get(email string) (*Record, error) {
	data, err := e.Store.Get(email)
	if errors.Is(err, ErrNotFound) {
		return nil, ErrNotAuthorized{email}
	}
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal([]byte(strings.TrimSpace(data)), &r); err != nil {
		return nil, fmt.Errorf("can't decode stored authorization record: %w", err)
	}
	return &r, nil
}

func (e *Env) put(email string, r *Record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return e.Store.Put(email, string(b))
}

func (e *Env) renew(ctx context.Context, r *Record) (string, error) {
	if r.Service == nil {
		return "", errors.New("record has no service")
	}
	if r.RefreshToken == nil {
		return "", errors.New("record has no refresh_token")
	}
	s, err := e.Service(*r.Service)
	if err != nil {
		return "", err
	}
	t, err := fetchToken(ctx, s, []param{
		{"client_id", s.ClientID}, {"client_secret", s.ClientSecret},
		{"grant_type", "refresh_token"}, {"refresh_token", *r.RefreshToken},
	})
	if err != nil {
		return "", err
	}
	expiresIn := 3600.0
	if t.ExpiresIn != nil {
		expiresIn = *t.ExpiresIn
	}
	exp := expDateFor(expiresIn)
	r.AccessToken, r.TokenType, r.ExpiresIn, r.ExpDate = t.AccessToken, t.TokenType, expiresIn, ptr(exp)
	// keep old values unless the server sends new ones (rotation)
	if t.RefreshToken != nil {
		r.RefreshToken = t.RefreshToken
	}
	if t.Scope != nil {
		r.Scope = t.Scope
	}
	return exp, nil
}

func (e *Env) valid(ctx context.Context, email string, force bool) (*Record, string, error) {
	unlock, err := e.lock(email)
	if err != nil {
		return nil, "", err
	}
	defer unlock()
	r, err := e.get(email)
	if err != nil {
		return nil, "", err
	}
	if !force && !isExpired(r.ExpDate) {
		return r, "", nil
	}
	exp, err := e.renew(ctx, r)
	if err != nil {
		var oe *OAuthError
		if errors.As(err, &oe) && oe.Code == "invalid_grant" {
			return nil, "", fmt.Errorf("%w; the refresh token for %s is no longer valid: run `mailsync oauth authorize <service> %s`",
				err, email, email)
		}
		return nil, "", err
	}
	if err := e.put(email, r); err != nil {
		return nil, "", err
	}
	return r, exp, nil
}

// Access returns a valid access token, renewing it first if expired.
func (e *Env) Access(ctx context.Context, email string) (string, error) {
	r, _, err := e.valid(ctx, email, false)
	if err != nil {
		return "", err
	}
	return r.AccessToken, nil
}

// Renew forces a refresh and returns the new expiry ("YYYY-MM-DD HH:MM UTC").
func (e *Env) Renew(ctx context.Context, email string) (string, error) {
	_, exp, err := e.valid(ctx, email, true)
	return exp, err
}

// Show returns the stored record (renewed if expired).
func (e *Env) Show(ctx context.Context, email string) (*Record, error) {
	r, _, err := e.valid(ctx, email, false)
	return r, err
}

// ---- authorize ----

type AuthorizeOpts struct {
	NoHint bool      // don't pass login_hint
	Device bool      // device code flow (RFC 8628)
	Open   bool      // open the browser automatically
	Out    io.Writer // progress messages (default os.Stdout)
}

func (e *Env) storeNew(service, email string, t *tokenResponse, out io.Writer) error {
	if t.RefreshToken == nil {
		fmt.Fprintln(out, "WARNING -- no refresh_token received; automatic renewal won't work.")
	}
	expiresIn := 3600.0
	if t.ExpiresIn != nil {
		expiresIn = *t.ExpiresIn
	}
	r := &Record{Email: ptr(email), Service: ptr(service), Scope: t.Scope, RefreshToken: t.RefreshToken,
		AccessToken: t.AccessToken, TokenType: t.TokenType, ExpDate: ptr(expDateFor(expiresIn)), ExpiresIn: expiresIn}
	unlock, err := e.lock(email)
	if err != nil {
		return err
	}
	defer unlock()
	if err := e.put(email, r); err != nil {
		return err
	}
	fmt.Fprintf(out, "Received refresh and access tokens ...\nThey have been %s ...\n", e.Store.Describe(email))
	return nil
}

var openBrowser = func(u string) {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	if err := exec.Command(opener, u).Run(); err != nil {
		fmt.Fprintf(os.Stderr, "Could not auto-open browser (%v); visit the URL above manually.\n", err)
	}
}

// Authorize runs the interactive authorization and stores the new record.
func (e *Env) Authorize(ctx context.Context, service, email string, o AuthorizeOpts) error {
	if o.Out == nil {
		o.Out = os.Stdout
	}
	s, err := e.Service(service)
	if err != nil {
		return err
	}
	if o.Device {
		err = e.deviceFlow(ctx, service, s, email, o)
	} else {
		err = e.authCodeFlow(ctx, service, s, email, o)
	}
	if err == nil {
		fmt.Fprintln(o.Out, "... done.")
	}
	return err
}

// deviceSleep is replaceable in tests.
var deviceSleep = func(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (e *Env) deviceFlow(ctx context.Context, service string, s Service, email string, o AuthorizeOpts) error {
	body, err := send(ctx, POST, RequestBodyForm, s.AuthEndpoint, []param{
		{"client_id", s.ClientID}, {"scope", s.AuthScope}, {"tenant", s.Tenant}})
	if err != nil {
		return err
	}
	var da struct {
		DeviceCode      string          `json:"device_code"`
		UserCode        string          `json:"user_code"`
		VerificationURI string          `json:"verification_uri"`
		VerificationURL string          `json:"verification_url"` // Google
		ExpiresIn       json.RawMessage `json:"expires_in"`
		Interval        json.RawMessage `json:"interval"`
		Error           string          `json:"error"`
		Desc            string          `json:"error_description"`
	}
	if err := json.Unmarshal(body, &da); err != nil || da.DeviceCode == "" {
		if da.Error != "" {
			return &OAuthError{Code: da.Error, Desc: da.Desc}
		}
		return fmt.Errorf("unexpected device authorization response: %s", strings.TrimSpace(string(body)))
	}
	verify := da.VerificationURI
	if verify == "" {
		verify = da.VerificationURL
	}
	fmt.Fprintf(o.Out, "Visit:\n%s\n\nand enter the code:\n%s\n", verify, da.UserCode)
	if o.Open {
		openBrowser(verify)
	}
	interval := 5.0
	if v, _ := numOrStr(da.Interval); v != nil {
		interval = *v
	}
	interval = max(1, interval)
	life := 900.0
	if v, _ := numOrStr(da.ExpiresIn); v != nil {
		life = *v
	}
	deadline := time.Now().Add(time.Duration(life) * time.Second)
	ps := []param{{"tenant", s.Tenant}, {"grant_type", "urn:ietf:params:oauth:grant-type:device_code"},
		{"client_id", s.ClientID}, {"client_secret", s.ClientSecret}, {"device_code", da.DeviceCode}}
	for {
		if err := deviceSleep(ctx, time.Duration(interval)*time.Second); err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return errors.New("device code expired before authorization completed")
		}
		t, err := fetchToken(ctx, s, ps)
		switch {
		case err == nil:
			return e.storeNew(service, email, t, o.Out)
		case errors.Is(err, errPending):
		case errors.Is(err, errSlowDown):
			interval += 5
		default:
			return err
		}
	}
}

func (e *Env) authCodeFlow(ctx context.Context, service string, s Service, email string, o AuthorizeOpts) error {
	// Bind first and keep the socket: no free-port race, and the server is
	// listening before the URL is printed / the browser is opened.
	var (
		ln          net.Listener
		redirectURI string
		host        string
		err         error
	)
	if s.RedirectURI != "" {
		u, perr := url.Parse(s.RedirectURI)
		if perr != nil || u.Hostname() == "" {
			return fmt.Errorf("invalid redirect_uri: %s", s.RedirectURI)
		}
		host = u.Hostname()
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		bind := host
		if bind == "localhost" {
			bind = "127.0.0.1"
		}
		if ln, err = net.Listen("tcp", net.JoinHostPort(bind, port)); err != nil {
			return fmt.Errorf("can't listen on %s:%s: %w", host, port, err)
		}
		redirectURI = s.RedirectURI
	} else {
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return fmt.Errorf("can't open local port: %w", err)
		}
		host = "localhost"
		redirectURI = "http://localhost:" + strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	ru, _ := url.Parse(redirectURI)
	callbackPath := ru.Path
	if callbackPath == "" {
		callbackPath = "/"
	}

	pk := newPKCE()
	state := newPKCE().Challenge
	hint := email
	if o.NoHint {
		hint = "dummy-email-address"
	}
	ps := []param{{"client_id", s.ClientID}, {"response_type", "code"}, {"scope", s.AuthScope},
		{"login_hint", hint}, {"redirect_uri", redirectURI}, {"access_type", s.AccessType},
		{"code_challenge", pk.Challenge}, {"code_challenge_method", "S256"}, {"state", state}, {"prompt", s.Prompt}}

	// A browser can only follow a GET, so query-string params are a plain redirect.
	var redirect, content string
	if s.AuthHTTPMethod == GET || s.AuthParamsMode == QueryString || s.AuthParamsMode == "" {
		if redirect, err = urlWithQuery(s.AuthEndpoint, ps); err != nil {
			return err
		}
	} else {
		b, err := send(ctx, s.AuthHTTPMethod, s.AuthParamsMode, s.AuthEndpoint, ps)
		if err != nil {
			return err
		}
		content = string(b)
	}

	startURL := "http://" + net.JoinHostPort(host, port) + "/start"
	fmt.Fprintf(o.Out, "Authorization to grant OAuth2 access to %s started ...\nVisit %s in your browser ...\n", email, startURL)
	if o.Open {
		go openBrowser(startURL)
	}

	done := make(chan error, 1)
	finish := func(err error) {
		select {
		case done <- err:
		default:
		}
	}
	page := func(w http.ResponseWriter, code int, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
		io.WriteString(w, body)
	}
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/start":
			if redirect != "" {
				http.Redirect(w, r, redirect, http.StatusFound)
			} else {
				page(w, 200, content)
			}
		case r.URL.Path == "/cas/login" && q.Has("service"):
			http.Redirect(w, r, q.Get("service"), http.StatusFound)
		case r.URL.Path == callbackPath && (q.Has("code") || q.Has("error")):
			if q.Has("error") {
				oe := &OAuthError{Code: q.Get("error"), Desc: q.Get("error_description")}
				page(w, 200, "<h4>Authorization failed</h4><p>"+html.EscapeString(oe.Error())+"</p>")
				finish(fmt.Errorf("authorization failed: %w", oe))
				return
			}
			if q.Get("state") != state {
				page(w, 400, "<h4>Authorization failed: state mismatch</h4>")
				finish(errors.New("states don't match"))
				return
			}
			t, err := fetchToken(r.Context(), s, []param{{"client_id", s.ClientID}, {"client_secret", s.ClientSecret},
				{"code", q.Get("code")}, {"code_verifier", pk.Verifier}, {"grant_type", "authorization_code"},
				{"tenant", s.Tenant}, {"redirect_uri", redirectURI}})
			if err == nil {
				err = e.storeNew(service, email, t, o.Out)
			} else {
				err = fmt.Errorf("token exchange failed: %w", err)
			}
			if err != nil {
				page(w, 200, "<h4>Authorization failed</h4><pre>"+html.EscapeString(err.Error())+"</pre>")
			} else {
				page(w, 200, "<h4>Received new refresh and access tokens for "+html.EscapeString(email)+
					"</h4><p>They have been "+html.EscapeString(e.Store.Describe(email))+".</p>")
			}
			finish(err)
		case r.URL.Path == "/favicon.ico":
			page(w, 404, "missing favicon.ico")
		default:
			page(w, 404, "<h3>invalid request</h3><pre>"+html.EscapeString(r.Method+" "+r.URL.String())+"</pre>")
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 30 * time.Second}
	go func() { finish(srv.Serve(ln)) }()
	defer func() { // let the browser receive the result page
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return errors.New("local web server stopped unexpectedly")
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
