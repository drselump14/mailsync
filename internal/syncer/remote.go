package syncer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/drselump14/mailsync/internal/config"
)

// Remote is the server side of a sync. Flags are maildir letters. Calls after
// Select act on the selected folder.
type Remote interface {
	List() ([]*imap.ListData, error)
	Gmail() bool
	// Status asks for the number of messages and UIDVALIDITY of a folder.
	Status(folder string) (*imap.SelectData, error)
	Select(folder string, readOnly bool) (*imap.SelectData, error)
	// UIDs lists every message.
	UIDs() ([]uint32, error)
	// Flags of the messages in set; with since only those changed after that
	// MODSEQ.
	Flags(set imap.UIDSet, since uint64) (map[uint32]string, error)
	// Fetch calls each for every message that still exists.
	Fetch(uids []uint32, each func(Message) error) error
	// MessageIDs of those messages that exist, "" if missing or unusable.
	MessageIDs(uids []uint32) (map[uint32]string, error)
	// Find returns which of these Message-IDs are in another folder.
	Find(folder string, ids []string) ([]string, error)
	Store(uids []uint32, add, del string) error
	Move(uids []uint32, folder string) error
	Delete(uids []uint32) error
	// Append returns the new UID, or 0 when the server does not tell.
	Append(folder string, data []byte, flags string, date time.Time) (uid, validity uint32, err error)
	Close()
}

type Message struct {
	UID   uint32
	Flags string
	Date  time.Time // INTERNALDATE
	Body  []byte
}

// goRemote is Remote with go-imap.
type goRemote struct {
	c        *imapclient.Client
	folder   string // selected
	readOnly bool
}

func (r *goRemote) Close() {
	// Closing twice is fine. LOGOUT only says goodbye: do not wait long for it.
	done := make(chan struct{})
	go func() { _ = r.c.Logout().Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	r.c.Close()
}

func (r *goRemote) List() ([]*imap.ListData, error) { return r.c.List("", "*", nil).Collect() }

func (r *goRemote) Gmail() bool { return r.c.Caps().Has("X-GM-EXT-1") }

func (r *goRemote) Select(folder string, readOnly bool) (*imap.SelectData, error) {
	r.folder, r.readOnly = folder, readOnly
	return r.c.Select(folder, &imap.SelectOptions{ReadOnly: readOnly, CondStore: r.c.Caps().Has(imap.CapCondStore)}).Wait()
}

func (r *goRemote) UIDs() ([]uint32, error) {
	data, err := r.c.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
	if err != nil {
		return nil, err
	}
	var uids []uint32
	for _, u := range data.AllUIDs() {
		uids = append(uids, uint32(u))
	}
	return uids, nil
}

func (r *goRemote) Flags(set imap.UIDSet, since uint64) (map[uint32]string, error) {
	opts := &imap.FetchOptions{UID: true, Flags: true}
	if since > 0 {
		opts.ChangedSince = since
	}
	msgs, err := r.c.Fetch(set, opts).Collect()
	if err != nil {
		return nil, err
	}
	out := make(map[uint32]string, len(msgs))
	for _, m := range msgs {
		out[uint32(m.UID)] = toMaildirFlags(m.Flags)
	}
	return out, nil
}

func (r *goRemote) Fetch(uids []uint32, each func(Message) error) error {
	section := &imap.FetchItemBodySection{Peek: true}
	cmd := r.c.Fetch(uidSet(uids), &imap.FetchOptions{
		UID: true, Flags: true, InternalDate: true,
		BodySection: []*imap.FetchItemBodySection{section},
	})
	var failed error
	for {
		msg := cmd.Next()
		if msg == nil {
			break
		}
		buf, err := msg.Collect()
		if err != nil {
			failed = err
			break
		}
		body := buf.FindBodySection(section)
		if body == nil {
			continue
		}
		if failed = each(Message{uint32(buf.UID), toMaildirFlags(buf.Flags), buf.InternalDate, body}); failed != nil {
			break
		}
	}
	if err := cmd.Close(); err != nil && failed == nil {
		return fmt.Errorf("fetch bodies: %w", err)
	}
	return failed
}

func (r *goRemote) Store(uids []uint32, add, del string) error {
	set := uidSet(uids)
	if add != "" {
		if err := r.c.Store(set, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: toIMAPFlags(add)}, nil).Close(); err != nil {
			return err
		}
	}
	if del != "" {
		if err := r.c.Store(set, &imap.StoreFlags{Op: imap.StoreFlagsDel, Silent: true, Flags: toIMAPFlags(del)}, nil).Close(); err != nil {
			return err
		}
	}
	return nil
}

func hasUIDPlus(c *imapclient.Client) bool {
	return c.Caps().Has(imap.CapUIDPlus) || c.Caps().Has(imap.CapIMAP4rev2)
}

var messageIDSection = &imap.FetchItemBodySection{Specifier: imap.PartSpecifierHeader,
	HeaderFields: []string{"Message-ID"}, Peek: true}

func (r *goRemote) MessageIDs(uids []uint32) (map[uint32]string, error) {
	msgs, err := r.c.Fetch(uidSet(uids), &imap.FetchOptions{UID: true,
		BodySection: []*imap.FetchItemBodySection{messageIDSection}}).Collect()
	if err != nil {
		return nil, err
	}
	out := map[uint32]string{}
	for _, m := range msgs {
		if h := m.FindBodySection(messageIDSection); h != nil {
			out[uint32(m.UID)] = messageID(h)
		}
	}
	return out, nil
}

func (r *goRemote) Find(folder string, ids []string) (found []string, err error) {
	back, readOnly := r.folder, r.readOnly
	if _, err := r.c.Select(folder, &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		return nil, err
	}
	defer func() {
		if _, e := r.c.Select(back, &imap.SelectOptions{ReadOnly: readOnly}).Wait(); err == nil {
			err = e
		}
	}()
	var hits []uint32
	for _, id := range ids {
		data, err := r.c.UIDSearch(&imap.SearchCriteria{
			Header: []imap.SearchCriteriaHeaderField{{Key: "Message-ID", Value: id}}}, nil).Wait()
		if err != nil {
			return nil, err
		}
		for _, u := range data.AllUIDs() {
			hits = append(hits, uint32(u))
		}
	}
	// SEARCH also finds parts of a header: compare.
	return exactIDs(hits, r.MessageIDs)
}

func exactIDs(hits []uint32, read func([]uint32) (map[uint32]string, error)) (found []string, err error) {
	err = inBatches(hits, func(b []uint32) error {
		m, err := read(b)
		for _, id := range m {
			found = append(found, id)
		}
		return err
	})
	return found, err
}

// Without UIDPLUS, EXPUNGE would also delete the messages that other programs
// marked as deleted.
var errNoUIDPlus = errors.New("the server cannot remove single messages (no UIDPLUS); nothing was removed")

func (r *goRemote) Move(uids []uint32, folder string) error { return MoveUIDs(r.c, uids, folder) }

func (r *goRemote) Delete(uids []uint32) error { return deleteUIDs(r.c, uids) }

// MoveUIDs moves messages of the selected folder. Not with go-imap's Move when
// the server has no MOVE: that sends COPY, STORE and EXPUNGE at once, and the
// messages are lost when COPY fails.
func MoveUIDs(c *imapclient.Client, uids []uint32, folder string) error {
	if c.Caps().Has(imap.CapMove) {
		_, err := c.Move(uidSet(uids), folder).Wait()
		return err
	}
	if !hasUIDPlus(c) {
		return errNoUIDPlus
	}
	if _, err := c.Copy(uidSet(uids), folder).Wait(); err != nil {
		return err
	}
	return deleteUIDs(c, uids)
}

func deleteUIDs(c *imapclient.Client, uids []uint32) error {
	if !hasUIDPlus(c) {
		return errNoUIDPlus
	}
	err := c.Store(uidSet(uids), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true,
		Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close()
	if err != nil {
		return err
	}
	return c.UIDExpunge(uidSet(uids)).Close()
}

func (r *goRemote) Append(folder string, data []byte, flags string, date time.Time) (uint32, uint32, error) {
	cmd := r.c.Append(folder, int64(len(data)), &imap.AppendOptions{Flags: toIMAPFlags(flags), Time: date})
	if _, err := cmd.Write(data); err != nil {
		cmd.Close()
		return 0, 0, err
	}
	if err := cmd.Close(); err != nil {
		return 0, 0, err
	}
	ad, err := cmd.Wait()
	if err != nil || ad == nil || !hasUIDPlus(r.c) {
		return 0, 0, err
	}
	return uint32(ad.UID), ad.UIDValidity, nil
}

func uidSet(uids []uint32) imap.UIDSet {
	ids := make([]imap.UID, len(uids))
	for i, u := range uids {
		ids[i] = imap.UID(u)
	}
	return imap.UIDSetNum(ids...)
}

func (r *goRemote) Status(folder string) (*imap.SelectData, error) {
	st, err := r.c.Status(folder, &imap.StatusOptions{NumMessages: true, UIDValidity: true}).Wait()
	if err != nil {
		return nil, err
	}
	if st.NumMessages == nil {
		return nil, errors.New("STATUS without MESSAGES")
	}
	return &imap.SelectData{NumMessages: *st.NumMessages, UIDValidity: st.UIDValidity}, nil
}

// Connect opens the account's server side, through the backend it is set to.
func Connect(ctx context.Context, gen config.General, acct config.Account) (Remote, error) {
	return (&Syncer{Gen: gen, Acct: acct}).connect(ctx)
}

func (s *Syncer) connect(ctx context.Context) (Remote, error) {
	if s.Acct.IMAPBackend == "elixir" {
		return newServiceRemote(ctx, s.Gen, s.Acct), nil
	}
	c, err := Dial(ctx, s.Gen, s.Acct, nil)
	if err != nil {
		return nil, err
	}
	return &goRemote{c: c}, nil
}
