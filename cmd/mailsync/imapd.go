package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/drselump14/mailsync/internal/auth"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/imapd"
)

// What the Elixir IMAP service (imapd/) asks for. Config parsing, OAuth and
// the keychain stay here, so there is one copy of each.

type imapdAccounts struct {
	Socket      string         `json:"socket"`
	IMAPDSocket string         `json:"imapd_socket"`
	Accounts    []imapdAccount `json:"accounts"`
}

type imapdAccount struct {
	Name string   `json:"name"`
	Host string   `json:"host"`
	Port int      `json:"port"`
	TLS  string   `json:"tls"` // implicit|starttls|none
	Idle []string `json:"idle"`
	// Backend is "elixir" when the service does this account's syncs.
	Backend string `json:"backend"`
}

// imapdCredential holds either a secret or an error. NeedsAuth: only the user
// can fix it (sign in again), so retrying soon is pointless.
type imapdCredential struct {
	Auth      string `json:"auth,omitempty"` // xoauth2|password
	User      string `json:"user,omitempty"`
	Secret    string `json:"secret,omitempty"`
	Error     string `json:"error,omitempty"`
	NeedsAuth bool   `json:"needs_auth,omitempty"`
}

func imapdCmd(ctx context.Context, cfgPath string, out io.Writer, args []string) error {
	usage := errors.New("imapd: need accounts, check <account>, or credential <account> [--renew]")
	if len(args) == 0 {
		return usage
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	switch {
	case args[0] == "accounts" && len(args) == 1:
		return json.NewEncoder(out).Encode(imapdAccountList(cfg))
	case args[0] == "check" && len(args) == 2:
		start := time.Now()
		if err := imapd.Check(ctx, cfg.General.IMAPDSocket, args[1]); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "%s: ok (%s)\n", args[1], time.Since(start).Round(time.Millisecond))
		return err
	case args[0] == "credential" && (len(args) == 2 || len(args) == 3 && args[2] == "--renew"):
		a, ok := cfg.Account(args[1])
		if !ok {
			return fmt.Errorf("unknown account %q", args[1])
		}
		p := &auth.Provider{Gen: cfg.General, Acct: *a}
		return json.NewEncoder(out).Encode(imapdCredentialFor(ctx, p, len(args) == 3))
	}
	return usage
}

func imapdAccountList(cfg *config.Config) imapdAccounts {
	res := imapdAccounts{Socket: cfg.General.Socket, IMAPDSocket: cfg.General.IMAPDSocket, Accounts: []imapdAccount{}}
	for _, a := range cfg.Accounts {
		tls := a.TLS
		if tls == "" {
			tls = "implicit"
		}
		res.Accounts = append(res.Accounts, imapdAccount{Name: a.Name, Host: a.Host, Port: a.Port,
			TLS: tls, Idle: append([]string{}, a.Idle...), Backend: a.IMAPBackend})
	}
	return res
}

func imapdCredentialFor(ctx context.Context, p *auth.Provider, renew bool) imapdCredential {
	fail := func(err error) imapdCredential {
		return imapdCredential{Error: err.Error(), NeedsAuth: auth.NeedsAuthorize(err)}
	}
	if p.Acct.Auth == "password" {
		pw, err := p.Password(ctx)
		if err != nil {
			return fail(err)
		}
		return imapdCredential{Auth: "password", User: p.Acct.User, Secret: pw}
	}
	if renew {
		if err := p.Renew(ctx); err != nil {
			return fail(err)
		}
	}
	tok, err := p.Token(ctx)
	if err != nil {
		return fail(err)
	}
	return imapdCredential{Auth: "xoauth2", User: p.Acct.User, Secret: tok}
}
