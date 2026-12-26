package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/drselump14/mailsync/internal/auth"
	"github.com/drselump14/mailsync/internal/config"
)

func TestImapdAccountsHasNoSecrets(t *testing.T) {
	cfg := &config.Config{Accounts: []config.Account{
		{Name: "a", Host: "imap.example.com", Port: 993, User: "me@example.com", PasswordCmd: "echo hunter2", Idle: []string{"INBOX"}},
		{Name: "b", Host: "localhost", Port: 143, TLS: "none"},
	}}
	cfg.General.Socket, cfg.General.IMAPDSocket = "/run/m.sock", "/run/i.sock"
	var out bytes.Buffer
	if err := json.NewEncoder(&out).Encode(imapdAccountList(cfg)); err != nil {
		t.Fatal(err)
	}
	want := `{"socket":"/run/m.sock","imapd_socket":"/run/i.sock","accounts":[` +
		`{"name":"a","host":"imap.example.com","port":993,"tls":"implicit","idle":["INBOX"],"backend":""},` +
		`{"name":"b","host":"localhost","port":143,"tls":"none","idle":[],"backend":""}]}`
	if got := strings.TrimSpace(out.String()); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestImapdCredentialPassword(t *testing.T) {
	acct := config.Account{Name: "a", User: "me", Auth: "password", PasswordCmd: "echo hunter2"}
	got := imapdCredentialFor(context.Background(), &auth.Provider{Acct: acct}, false)
	if got != (imapdCredential{Auth: "password", User: "me", Secret: "hunter2"}) {
		t.Errorf("got %+v", got)
	}

	acct.PasswordCmd = "exit 3"
	got = imapdCredentialFor(context.Background(), &auth.Provider{Acct: acct}, false)
	if got.Secret != "" || !strings.Contains(got.Error, "password_cmd") || got.NeedsAuth {
		t.Errorf("failing password_cmd: got %+v", got)
	}
}
