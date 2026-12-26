// Package testimap runs an in-memory IMAP server for tests.
package testimap

import (
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
)

const User, Pass = "user", "pass"

var msgSeq atomic.Int64 // unique Message-IDs

type Server struct {
	Addr string
	t    *testing.T
}

func Start(t *testing.T, mailboxes ...string) *Server {
	t.Helper()
	return StartCaps(t, imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapIMAP4rev2: {}}, mailboxes...)
}

// StartCaps starts a server with other capabilities.
func StartCaps(t *testing.T, caps imap.CapSet, mailboxes ...string) *Server {
	t.Helper()
	mem := imapmemserver.New()
	u := imapmemserver.NewUser(User, Pass)
	for _, m := range append([]string{"INBOX"}, mailboxes...) {
		if err := u.Create(m, nil); err != nil {
			t.Fatal(err)
		}
	}
	mem.AddUser(u)
	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps:         caps,
		InsecureAuth: true,
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(flagCaseListener{ln})
	t.Cleanup(func() { srv.Close() })
	return &Server{Addr: ln.Addr().String(), t: t}
}

func (s *Server) Client() *imapclient.Client {
	s.t.Helper()
	c, err := imapclient.DialInsecure(s.Addr, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := c.Login(User, Pass).Wait(); err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { c.Close() })
	return c
}

func Msg(subject string) []byte {
	return []byte(fmt.Sprintf("From: a@example.com\r\nTo: b@example.com\r\nSubject: %s\r\nMessage-ID: <%d.%s@test>\r\nDate: %s\r\n\r\nbody of %s\r\n",
		subject, msgSeq.Add(1), strings.ReplaceAll(subject, " ", "_"), time.Now().Format(time.RFC1123Z), subject))
}

func Append(t *testing.T, c *imapclient.Client, mbox string, msg []byte, flags ...imap.Flag) {
	t.Helper()
	cmd := c.Append(mbox, int64(len(msg)), &imap.AppendOptions{Flags: flags})
	if _, err := cmd.Write(msg); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

// imapmemserver stores flags lower-cased ("\\seen"); real servers (and
// case-sensitive clients such as offlineimap) use "\\Seen". Restore the
// canonical case on the wire. Same length, so literals are unaffected.
var flagCase = strings.NewReplacer(
	`\seen`, `\Seen`, `\answered`, `\Answered`, `\flagged`, `\Flagged`,
	`\deleted`, `\Deleted`, `\draft`, `\Draft`, `\recent`, `\Recent`)

type flagCaseListener struct{ net.Listener }

func (l flagCaseListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return flagCaseConn{c}, nil
}

type flagCaseConn struct{ net.Conn }

func (c flagCaseConn) Write(b []byte) (int, error) {
	out := flagCase.Replace(string(b))
	if _, err := c.Conn.Write([]byte(out)); err != nil {
		return 0, err
	}
	return len(b), nil
}
