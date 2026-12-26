package syncer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/drselump14/mailsync/internal/auth"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/imapd"
)

// serviceRemote is Remote through the Elixir IMAP service. Every request names
// the folder and its UIDVALIDITY, so it does not matter to the caller when the
// service has to connect again in between.
type serviceRemote struct {
	ctx    context.Context
	cancel context.CancelFunc
	api    imapd.Sync
	gmail  bool
	auth   auth.Provider
}

func newServiceRemote(ctx context.Context, gen config.General, acct config.Account) *serviceRemote {
	ctx, cancel := context.WithCancel(ctx)
	return &serviceRemote{ctx: ctx, cancel: cancel, auth: auth.Provider{Gen: gen, Acct: acct},
		api: imapd.Sync{Socket: gen.IMAPDSocket, Account: acct.Name}}
}

// signIn adds the cause to a refused login. The service only says that the
// user is needed; whether signing in again helps (auth.NeedsAuthorize) shows
// when asking for a token here.
func (r *serviceRemote) signIn(err error) error {
	if !errors.Is(err, auth.ErrAuth) || r.auth.Acct.Auth != "oauth2" {
		return err
	}
	if _, terr := r.auth.Token(r.ctx); terr != nil {
		return fmt.Errorf("%w (%w)", err, terr)
	}
	return err
}

func (r *serviceRemote) Status(folder string) (*imap.SelectData, error) {
	s, err := r.api.Status(r.ctx, folder)
	if err != nil {
		return nil, err
	}
	return &imap.SelectData{NumMessages: s.Messages, UIDValidity: s.UIDValidity}, nil
}

func (r *serviceRemote) Close()      { r.cancel() }
func (r *serviceRemote) Gmail() bool { return r.gmail }

func (r *serviceRemote) List() ([]*imap.ListData, error) {
	folders, gmail, err := r.api.List(r.ctx)
	r.gmail = gmail
	var out []*imap.ListData
	for _, f := range folders {
		mb := &imap.ListData{Mailbox: f.Name}
		for _, d := range f.Delim {
			mb.Delim = d
		}
		for _, a := range f.Attrs {
			mb.Attrs = append(mb.Attrs, imap.MailboxAttr(a))
		}
		out = append(out, mb)
	}
	return out, r.signIn(err)
}

func (r *serviceRemote) Select(folder string, _ bool) (*imap.SelectData, error) {
	s, err := r.api.Select(r.ctx, folder)
	if err != nil {
		return nil, err
	}
	return &imap.SelectData{NumMessages: s.Messages, UIDNext: imap.UID(s.UIDNext),
		UIDValidity: s.UIDValidity, HighestModSeq: s.ModSeq}, nil
}

func (r *serviceRemote) UIDs() ([]uint32, error) { return r.api.UIDs(r.ctx) }

func (r *serviceRemote) Flags(set imap.UIDSet, since uint64) (map[uint32]string, error) {
	flags, err := r.api.Flags(r.ctx, set.String(), since)
	if err != nil {
		return nil, err
	}
	out := make(map[uint32]string, len(flags))
	for _, f := range flags {
		out[f.UID] = maildirFlags(f.Flags)
	}
	return out, nil
}

func (r *serviceRemote) Fetch(uids []uint32, each func(Message) error) error {
	return r.api.Fetch(r.ctx, uidSet(uids).String(), func(m imapd.Message, body []byte) error {
		return each(Message{m.UID, maildirFlags(m.Flags), m.Date, body})
	})
}

func maildirFlags(names []string) string {
	flags := make([]imap.Flag, len(names))
	for i, n := range names {
		flags[i] = imap.Flag(n)
	}
	return toMaildirFlags(flags)
}

func (r *serviceRemote) MessageIDs(uids []uint32) (map[uint32]string, error) {
	headers, err := r.api.Headers(r.ctx, uidSet(uids).String())
	if err != nil {
		return nil, err
	}
	out := make(map[uint32]string, len(headers))
	for _, h := range headers {
		out[h.UID] = messageID(h.Header)
	}
	return out, nil
}

func (r *serviceRemote) Find(folder string, ids []string) (found []string, err error) {
	headers, err := r.api.Find(r.ctx, folder, ids)
	for _, h := range headers {
		found = append(found, messageID(h.Header))
	}
	return found, err
}

func (r *serviceRemote) Store(uids []uint32, add, del string) error {
	return r.api.Store(r.ctx, uidSet(uids).String(), toIMAPFlags(add), toIMAPFlags(del))
}

func (r *serviceRemote) Move(uids []uint32, folder string) error {
	return r.api.Move(r.ctx, uidSet(uids).String(), folder)
}

func (r *serviceRemote) Delete(uids []uint32) error {
	return r.api.Delete(r.ctx, uidSet(uids).String())
}

func (r *serviceRemote) Append(folder string, data []byte, flags string, date time.Time) (uint32, uint32, error) {
	return r.api.Append(r.ctx, folder, data, toIMAPFlags(flags), date)
}
