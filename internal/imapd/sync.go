package imapd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/drselump14/mailsync/internal/auth"
)

// Large folders and mails take a while.
const syncTimeout = 11 * time.Minute

// Sync does the IMAP side of syncing one account. After Select, requests go to
// that folder.
type Sync struct {
	Socket, Account string

	folder   string
	validity uint32
}

type Folder struct {
	Name  string   `json:"name"`
	Delim string   `json:"delim"`
	Attrs []string `json:"attrs"`
}

type Selected struct {
	Messages    uint32 `json:"messages"`
	UIDNext     uint32 `json:"uid_next"`
	UIDValidity uint32 `json:"uid_validity"`
	ModSeq      uint64 `json:"modseq"` // 0 without CONDSTORE
}

type Flags struct {
	UID   uint32   `json:"uid"`
	Flags []string `json:"flags"`
}

// Message is followed by Size bytes on the wire.
type Message struct {
	UID   uint32    `json:"uid"`
	Flags []string  `json:"flags"`
	Date  time.Time `json:"date"`
	Size  int64     `json:"size"`
}

func (s *Sync) request(cmd string) request {
	return request{Cmd: cmd, Account: s.Account, Folder: s.folder, UIDValidity: s.validity}
}

func (s *Sync) List(ctx context.Context) (folders []Folder, gmail bool, err error) {
	var r struct {
		Folders []Folder `json:"folders"`
		Gmail   bool     `json:"gmail"`
	}
	err = ask(ctx, s.Socket, s.request("list"), &r)
	return r.Folders, r.Gmail, err
}

func (s *Sync) Select(ctx context.Context, folder string) (Selected, error) {
	s.folder, s.validity = folder, 0
	var r Selected
	err := ask(ctx, s.Socket, s.request("select"), &r)
	s.validity = r.UIDValidity
	return r, err
}

// Status fills in only Messages and UIDValidity.
func (s *Sync) Status(ctx context.Context, folder string) (Selected, error) {
	var r Selected
	err := ask(ctx, s.Socket, request{Cmd: "status", Account: s.Account, Folder: folder}, &r)
	return r, err
}

func (s *Sync) UIDs(ctx context.Context) ([]uint32, error) {
	var r struct {
		UIDs []uint32 `json:"uids"`
	}
	err := ask(ctx, s.Socket, s.request("uids"), &r)
	return r.UIDs, err
}

func (s *Sync) Flags(ctx context.Context, set string, since uint64) ([]Flags, error) {
	req := s.request("flags")
	req.Set, req.Since = set, since
	var r struct {
		Messages []Flags `json:"messages"`
	}
	err := ask(ctx, s.Socket, req, &r)
	return r.Messages, err
}

// Fetch calls each for every message in set that still exists.
func (s *Sync) Fetch(ctx context.Context, set string, each func(Message, []byte) error) error {
	req := s.request("fetch")
	req.Set = set
	return exchange(ctx, s.Socket, req, nil, func(in *bufio.Reader) error {
		for {
			var r struct {
				Message *Message `json:"message"`
			}
			// {"message":...} and its bytes, again and again, then {"ok":true}.
			if err := readReply(in, &r); err != nil {
				return err
			}
			if r.Message == nil {
				return nil
			}
			body := make([]byte, r.Message.Size)
			if _, err := io.ReadFull(in, body); err != nil {
				return fmt.Errorf("Elixir IMAP service: mail cut off: %w", err)
			}
			if err := each(*r.Message, body); err != nil {
				return err
			}
		}
	})
}

// Header holds the Message-ID header line of a message.
type Header struct {
	UID    uint32 `json:"uid"`
	Header []byte `json:"header"`
}

func (s *Sync) headers(ctx context.Context, req request) ([]Header, error) {
	var r struct {
		Messages []Header `json:"messages"`
	}
	err := ask(ctx, s.Socket, req, &r)
	return r.Messages, err
}

func (s *Sync) Headers(ctx context.Context, set string) ([]Header, error) {
	req := s.request("message_ids")
	req.Set = set
	return s.headers(ctx, req)
}

// Find searches another folder for Message-IDs. SEARCH matches parts too, so
// the caller has to compare.
func (s *Sync) Find(ctx context.Context, folder string, ids []string) ([]Header, error) {
	return s.headers(ctx, request{Cmd: "find", Account: s.Account, Folder: folder, IDs: ids})
}

func (s *Sync) change(ctx context.Context, req request) error {
	var r struct{}
	return ask(ctx, s.Socket, req, &r)
}

func (s *Sync) Store(ctx context.Context, set string, add, remove []imap.Flag) error {
	req := s.request("store")
	req.Set, req.Add, req.Remove = set, add, remove
	return s.change(ctx, req)
}

func (s *Sync) Move(ctx context.Context, set, to string) error {
	req := s.request("move")
	req.Set, req.To = set, to
	return s.change(ctx, req)
}

func (s *Sync) Delete(ctx context.Context, set string) error {
	req := s.request("delete")
	req.Set = set
	return s.change(ctx, req)
}

// Append returns zeros when the server does not tell the new UID.
func (s *Sync) Append(ctx context.Context, folder string, data []byte, flags []imap.Flag, date time.Time) (uid, validity uint32, err error) {
	req := request{Cmd: "append", Account: s.Account, Folder: folder, Add: flags, Size: len(data)}
	if !date.IsZero() {
		req.Date = &date
	}
	var r struct {
		UID         uint32 `json:"uid"`
		UIDValidity uint32 `json:"uid_validity"`
	}
	err = exchange(ctx, s.Socket, req, data, func(in *bufio.Reader) error { return readReply(in, &r) })
	return r.UID, r.UIDValidity, err
}

func ask(ctx context.Context, socket string, req request, into any) error {
	return exchange(ctx, socket, req, nil, func(in *bufio.Reader) error { return readReply(in, into) })
}

func exchange(ctx context.Context, socket string, req request, data []byte, read func(*bufio.Reader) error) error {
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	conn, err := dial(ctx, socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return fmt.Errorf("Elixir IMAP service: %w", err)
	}
	if _, err := conn.Write(data); err != nil {
		return fmt.Errorf("Elixir IMAP service: %w", err)
	}
	return read(bufio.NewReaderSize(conn, 64<<10))
}

func readReply(in *bufio.Reader, into any) error {
	line, err := in.ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("Elixir IMAP service: no answer: %w", err)
	}
	var r reply
	if err := json.Unmarshal(line, &r); err != nil {
		return fmt.Errorf("Elixir IMAP service: %w", err)
	}
	switch {
	case !r.OK && r.Kind == "needs_auth":
		return fmt.Errorf("%w: %s", auth.ErrAuth, r.Error)
	case !r.OK:
		return errors.New("Elixir IMAP service: " + r.Error)
	}
	if err := json.Unmarshal(line, into); err != nil {
		return fmt.Errorf("Elixir IMAP service: %w", err)
	}
	return nil
}
