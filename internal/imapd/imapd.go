// Package imapd is the client of the Elixir IMAP service (imapd/ in this
// repository): one JSON line each way over a unix socket.
package imapd

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/drselump14/mailsync/internal/auth"
)

// The service gives up after 60s; wait a little longer to get its answer.
const timeout = 70 * time.Second

type request struct {
	Cmd         string `json:"cmd"`
	Account     string `json:"account"`
	UID         uint32 `json:"uid,omitempty"`
	UIDValidity uint32 `json:"uid_validity"`
	Folder      string `json:"folder"`
	Set         string `json:"set,omitempty"`
	Since       uint64 `json:"since,omitempty"`

	IDs    []string    `json:"ids,omitempty"`
	To     string      `json:"to,omitempty"`
	Add    []imap.Flag `json:"add,omitempty"`
	Remove []imap.Flag `json:"remove,omitempty"`
	Date   *time.Time  `json:"date,omitempty"`
	Size   int         `json:"size,omitempty"` // bytes that follow the request
}

type reply struct {
	OK     bool   `json:"ok"`
	Folder string `json:"folder"`
	Kind   string `json:"kind"`
	Error  string `json:"error"`
}

// Check reports whether the service can reach the account.
func Check(ctx context.Context, socket, account string) error {
	_, err := call(ctx, socket, request{Cmd: "check", Account: account})
	return err
}

// Login makes the service log in anew, to try a changed password.
func Login(ctx context.Context, socket, account string) error {
	_, err := call(ctx, socket, request{Cmd: "login", Account: account})
	return err
}

// startWait is how long to wait for a service that is just (re)starting.
var startWait = 15 * time.Second

func dial(ctx context.Context, socket string) (net.Conn, error) {
	var d net.Dialer
	for deadline := time.Now().Add(startWait); ; {
		conn, err := d.DialContext(ctx, "unix", socket)
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return nil, fmt.Errorf("the Elixir IMAP service is not running: %w", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// Spam moves INBOX message uid to folder ("": the account's spam folder) and
// returns the folder. validity is INBOX's UIDVALIDITY as last synced, or 0.
// After an error the message may have been moved all the same, when the
// connection broke in between; the next sync finds out.
func Spam(ctx context.Context, socket, account string, uid, validity uint32, folder string) (string, error) {
	r, err := call(ctx, socket, request{Cmd: "spam", Account: account, UID: uid, UIDValidity: validity, Folder: folder})
	return r.Folder, err
}

func call(ctx context.Context, socket string, req request) (reply, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := dial(ctx, socket)
	if err != nil {
		return reply{}, err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return reply{}, fmt.Errorf("Elixir IMAP service: %w", err)
	}
	var r reply
	if err := json.NewDecoder(conn).Decode(&r); err != nil {
		return reply{}, fmt.Errorf("Elixir IMAP service: no answer: %w", err)
	}
	switch {
	case r.OK:
		return r, nil
	case r.Kind == "needs_auth":
		return reply{}, fmt.Errorf("%w: %s", auth.ErrAuth, r.Error)
	}
	return reply{}, fmt.Errorf("Elixir IMAP service: %s", r.Error)
}
