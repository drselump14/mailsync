// Package auth obtains IMAP credentials: OAuth2 access tokens via oama, or
// passwords via a shell command.
package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-sasl"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/oauth"
	"github.com/drselump14/mailsync/internal/secret"
)

// ErrAuth marks a failure the user must fix (e.g. re-run `oama authorize`).
var ErrAuth = errors.New("authentication failed")

// NeedsAuthorize reports whether err means the OAuth grant itself is gone
// (refresh token revoked/expired, or never authorized), so only a new
// interactive authorization can fix it.
func NeedsAuthorize(err error) bool {
	var oe *oauth.OAuthError
	if errors.As(err, &oe) && oe.Code == "invalid_grant" {
		return true
	}
	var na oauth.ErrNotAuthorized
	return errors.As(err, &na)
}

type Provider struct {
	Gen  config.General
	Acct config.Account
}

// Login authenticates c. For oauth2 it fetches a token with `oama access`;
// if the server rejects it, it forces `oama renew` and retries once.
func (p *Provider) Login(ctx context.Context, c *imapclient.Client) error {
	switch p.Acct.Auth {
	case "password":
		pw, err := p.Password(ctx)
		if err != nil {
			return err
		}
		if err := c.Login(p.Acct.User, pw).Wait(); err != nil {
			return fmt.Errorf("%w: %w", ErrAuth, err)
		}
		return nil
	case "oauth2":
		tok, err := p.Token(ctx)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrAuth, err)
		}
		err = c.Authenticate(&xoauth2{user: p.Acct.User, token: tok})
		if err == nil {
			return nil
		}
		// Token may be stale/revoked: force renewal, retry once.
		if rerr := p.Renew(ctx); rerr != nil {
			return fmt.Errorf("%w: %v (renew: %w)", ErrAuth, err, rerr)
		}
		tok, terr := p.Token(ctx)
		if terr != nil {
			return fmt.Errorf("%w: %w", ErrAuth, terr)
		}
		if err := c.Authenticate(&xoauth2{user: p.Acct.User, token: tok}); err != nil {
			return fmt.Errorf("%w: %w", ErrAuth, err)
		}
		return nil
	}
	return fmt.Errorf("unknown auth %q", p.Acct.Auth)
}

// Password runs password_cmd.
func (p *Provider) Password(ctx context.Context) (string, error) {
	pw, err := runCmd(ctx, "sh", "-c", p.Acct.PasswordCmd)
	if err == nil {
		return pw, nil
	}
	if p.Acct.PasswordCmd == secret.LookupCmd(secret.AccountKey(p.Acct.Name), false) {
		return "", fmt.Errorf("no password in the keychain for %s: run `mailsync secret set %s`", p.Acct.Name, p.Acct.Name)
	}
	return "", fmt.Errorf("password_cmd: %w", err)
}

func (p *Provider) builtin() bool { return p.Gen.OAuth != "oama" }

func (p *Provider) env() (*oauth.Env, error) { return p.Gen.OAuthEnv() }

// Token returns an access token, renewing it when expired (built-in OAuth,
// or the external `oama access`).
func (p *Provider) Token(ctx context.Context) (string, error) {
	if p.builtin() {
		env, err := p.env()
		if err != nil {
			return "", err
		}
		return env.Access(ctx, p.Acct.OamaEmail)
	}
	out, err := runCmd(ctx, p.Gen.OamaCmd, "access", p.Acct.OamaEmail)
	if err != nil {
		return "", fmt.Errorf("oama access: %w", err)
	}
	if out == "" {
		return "", errors.New("oama access: empty token")
	}
	return out, nil
}

// Renew forces a refresh of the access token using the stored refresh token.
func (p *Provider) Renew(ctx context.Context) error {
	if p.Acct.Auth != "oauth2" {
		return nil
	}
	if p.builtin() {
		env, err := p.env()
		if err != nil {
			return err
		}
		_, err = env.Renew(ctx, p.Acct.OamaEmail)
		return err
	}
	_, err := runCmd(ctx, p.Gen.OamaCmd, "renew", p.Acct.OamaEmail)
	if err != nil {
		return fmt.Errorf("oama renew: %w", err)
	}
	return nil
}

// Authorize runs the interactive authorization (browser, or device code for
// Microsoft's default device endpoint).
func (p *Provider) Authorize(ctx context.Context, out io.Writer) error {
	if p.Acct.Auth != "oauth2" {
		return fmt.Errorf("account %s does not use oauth2", p.Acct.Name)
	}
	if p.Acct.OamaService == "" {
		return fmt.Errorf("account %s: set oama_service (google|microsoft)", p.Acct.Name)
	}
	if p.builtin() {
		env, err := p.env()
		if err != nil {
			return err
		}
		svc, err := env.Service(p.Acct.OamaService)
		if err != nil {
			return err
		}
		device := strings.HasSuffix(svc.AuthEndpoint, "/devicecode")
		return env.Authorize(ctx, p.Acct.OamaService, p.Acct.OamaEmail, oauth.AuthorizeOpts{Open: true, Device: device, Out: out})
	}
	cmd := exec.CommandContext(ctx, p.Gen.OamaCmd, "authorize", p.Acct.OamaService, p.Acct.OamaEmail)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func runCmd(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("%v: %s", err, msg)
		}
		return "", err
	}
	return strings.TrimSpace(stdout.String()), nil
}

// xoauth2 implements the non-standard XOAUTH2 SASL mechanism used by Gmail
// and Microsoft 365 (go-sasl only ships OAUTHBEARER).
type xoauth2 struct{ user, token string }

var _ sasl.Client = (*xoauth2)(nil)

func (x *xoauth2) Start() (string, []byte, error) {
	ir := "user=" + x.user + "\x01auth=Bearer " + x.token + "\x01\x01"
	return "XOAUTH2", []byte(ir), nil
}

// Next: on failure the server sends a JSON error challenge; an empty reply
// makes it finish with a tagged NO.
func (x *xoauth2) Next(challenge []byte) ([]byte, error) { return []byte{}, nil }
