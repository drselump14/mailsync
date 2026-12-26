package syncer

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/mail"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/emersion/go-imap/v2"

	"github.com/drselump14/mailsync/internal/layout"
	"github.com/drselump14/mailsync/internal/maildir"
)

// Mail is archived, never lost: a sync takes a message out of a server folder
// only when the server is known to hold it elsewhere.
//
//   - Gmail: folders are labels, and All Mail holds every message.
//   - Other servers: another copy was uploaded in this run (a local move), or
//     is in the archive folder. If neither, the message moves to the archive
//     folder. Messages that leave the local archive folder stay on the server.

// run holds what the folders of one sync need to know of each other.
type run struct {
	labels  bool // Gmail
	archive string
	folders []layout.Folder
	// Message-ID -> folder of the messages uploaded in this run.
	uploaded map[string]string
}

// findArchive returns the server name of the archive folder, "" if none.
func findArchive(list []*imap.ListData, name string) string {
	marked := ""
	for _, mb := range list {
		if hasAttr(mb.Attrs, imap.MailboxAttrNoSelect) || hasAttr(mb.Attrs, imap.MailboxAttrNonExistent) {
			continue
		}
		if mb.Mailbox == name {
			return name
		}
		if hasAttr(mb.Attrs, imap.MailboxAttrArchive) {
			marked = mb.Mailbox
		}
	}
	return marked
}

// uploadsFirst puts folders with local-only messages first: the new copy of a
// moved message must be on the server before the old one goes.
func (s *Syncer) uploadsFirst(lay *layout.Layout, folders []*imap.ListData) {
	waiting := map[string]bool{}
	for _, mb := range folders {
		f := lay.Resolve(mb.Mailbox, mb.Delim)
		if idx, err := (maildir.Dir{Path: lay.MaildirPath(f), MD5: f.MD5}).Scan(); err == nil {
			waiting[mb.Mailbox] = len(idx.Foreign) > 0
		}
	}
	slices.SortStableFunc(folders, func(a, b *imap.ListData) int {
		switch {
		case waiting[a.Mailbox] == waiting[b.Mailbox]:
			return 0
		case waiting[a.Mailbox]:
			return -1
		}
		return 1
	})
}

// removal says what happens to messages that were deleted locally.
type removal struct {
	expunge []uint32 // there is another copy
	archive []uint32 // the only copy
	// The rest is left as it is: its new copy is not uploaded yet, or the
	// message could not be read. The next sync decides again.
}

func (s *Syncer) planRemoval(c Remote, lay *layout.Layout, folder string, gone []uint32) (removal, error) {
	var p removal
	if s.run.labels {
		p.expunge = gone
		return p, nil
	}
	if s.run.archive == "" {
		return p, fmt.Errorf("%d messages were removed locally, but the server has no archive folder %q to keep them in: create it or set archive_folder",
			len(gone), s.Acct.ArchiveFolder)
	}
	ids, err := messageIDs(c, gone)
	if err != nil {
		return p, err
	}
	waiting := s.waitingUploads(lay)
	unsure := map[string][]uint32{}
	for _, u := range gone {
		id, ok := ids[u]
		to, uploaded := s.run.uploaded[id]
		switch {
		case !ok || id != "" && waiting[id]:
		case id == "":
			p.archive = append(p.archive, u)
		case uploaded && to != folder:
			p.expunge = append(p.expunge, u)
		default:
			unsure[id] = append(unsure[id], u)
		}
	}
	if len(unsure) == 0 {
		return p, nil
	}
	var look []string
	for id := range unsure {
		look = append(look, id)
	}
	found, err := c.Find(s.run.archive, look)
	if err != nil {
		return p, fmt.Errorf("look in %s: %w", s.run.archive, err)
	}
	for id, uids := range unsure {
		if slices.Contains(found, id) {
			p.expunge = append(p.expunge, uids...)
		} else {
			p.archive = append(p.archive, uids...)
		}
	}
	return p, nil
}

// movedOut returns the messages missing from the local archive folder that
// were uploaded to another folder in this run, i.e. put back in INBOX.
func (s *Syncer) movedOut(c Remote, folder string, missing []uint32) ([]uint32, error) {
	if len(missing) == 0 || len(s.run.uploaded) == 0 {
		return nil, nil
	}
	ids, err := messageIDs(c, missing)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(missing), func(u uint32) bool {
		to, ok := s.run.uploaded[ids[u]]
		return ids[u] == "" || !ok || to == folder
	}), nil
}

// waitingUploads returns the Message-IDs of local-only messages that a sync
// will upload.
func (s *Syncer) waitingUploads(lay *layout.Layout) map[string]bool {
	ids := map[string]bool{}
	if !s.Acct.PushNew {
		return ids
	}
	for _, f := range s.run.folders {
		dir := lay.MaildirPath(f)
		idx, err := (maildir.Dir{Path: dir, MD5: f.MD5}).Scan()
		if err != nil {
			continue
		}
		for _, rel := range idx.Foreign {
			if !strings.ContainsRune(maildir.FlagsOf(rel), 'T') {
				ids[fileMessageID(filepath.Join(dir, rel))] = true
			}
		}
	}
	return ids
}

// Long lists of UIDs make command lines that servers refuse.
const uidBatch = 500

func inBatches(uids []uint32, do func([]uint32) error) error {
	for b := range slices.Chunk(uids, uidBatch) {
		if err := do(b); err != nil {
			return err
		}
	}
	return nil
}

// messageIDs maps the UIDs that exist to their Message-ID ("" if unusable).
func messageIDs(c Remote, uids []uint32) (map[uint32]string, error) {
	out := map[uint32]string{}
	err := inBatches(uids, func(b []uint32) error {
		ids, err := c.MessageIDs(b)
		for u, id := range ids {
			out[u] = id
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read Message-IDs: %w", err)
	}
	return out, nil
}

func fileMessageID(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	return readMessageID(io.LimitReader(f, 1<<20))
}

func messageID(header []byte) string { return readMessageID(bytes.NewReader(header)) }

// readMessageID returns "" for an ID that cannot safely be searched for.
func readMessageID(r io.Reader) string {
	m, err := mail.ReadMessage(bufio.NewReader(r))
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(m.Header.Get("Message-Id"))
	for _, c := range id {
		if c <= ' ' || c > '~' || c == '"' || c == '\\' {
			return ""
		}
	}
	return id
}
