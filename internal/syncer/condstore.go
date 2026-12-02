package syncer

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// ModState is the server state recorded at SELECT time after the last clean
// sync of a folder (RFC 7162 CONDSTORE).
type ModState struct {
	UIDValidity uint32 `json:"uidvalidity"`
	ModSeq      uint64 `json:"highestmodseq"`
	UIDNext     uint32 `json:"uidnext"`
	Exists      uint32 `json:"exists"`
}

func LoadModState(p string) (ModState, error) {
	var m ModState
	b, err := os.ReadFile(p)
	if err != nil {
		return m, err
	}
	err = json.Unmarshal(b, &m)
	return m, err
}

func (m ModState) Save(p string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(m)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func fetchFlags(c *imapclient.Client, set imap.UIDSet, since uint64) (map[uint32]string, error) {
	opts := &imap.FetchOptions{UID: true, Flags: true}
	if since > 0 {
		opts.ChangedSince = since
	}
	msgs, err := c.Fetch(set, opts).Collect()
	if err != nil {
		return nil, fmt.Errorf("fetch flags: %w", err)
	}
	out := make(map[uint32]string, len(msgs))
	for _, m := range msgs {
		out[uint32(m.UID)] = toMaildirFlags(m.Flags)
	}
	return out, nil
}

// RemoteFlags returns uid -> flags for every message in the selected folder.
//
// Full mode: UID FETCH 1:* FLAGS.
// Incremental mode (CONDSTORE, same UIDVALIDITY, known previous MODSEQ):
//   - UID list: the status DB if EXISTS/UIDNEXT/HIGHESTMODSEQ are unchanged,
//     else UID SEARCH ALL (cheap, catches expunges CONDSTORE can't report);
//   - flags: FETCH CHANGEDSINCE <prev> for changed messages; everything else
//     still has the flags recorded in the status DB (which always holds the
//     server's flags as of the last clean sync);
//   - UIDs with no status row (e.g. status rebuilt by offlineimap) get a
//     plain FLAGS fetch.
//
// Sync modes reported per folder.
const (
	ModeEmpty       = "empty"       // no messages on the server
	ModeFull        = "full"        // UID FETCH 1:* FLAGS
	ModeUnchanged   = "unchanged"   // CONDSTORE: nothing changed, nothing fetched
	ModeIncremental = "incremental" // CONDSTORE: UID SEARCH + FETCH CHANGEDSINCE
)

// The string reports which mode was used (Mode* constants).
func RemoteFlags(c *imapclient.Client, sel *imap.SelectData, prev ModState, st map[uint32]string) (map[uint32]string, string, error) {
	if sel.NumMessages == 0 {
		return map[uint32]string{}, ModeEmpty, nil
	}
	all := imap.UIDSet{{Start: 1, Stop: 0}}
	if sel.HighestModSeq == 0 || prev.UIDValidity != sel.UIDValidity || prev.ModSeq == 0 ||
		prev.ModSeq > sel.HighestModSeq || len(st) == 0 {
		m, err := fetchFlags(c, all, 0)
		return m, ModeFull, err
	}

	mode := ModeIncremental
	var uids []uint32
	if prev.ModSeq == sel.HighestModSeq && prev.UIDNext == uint32(sel.UIDNext) && prev.Exists == sel.NumMessages &&
		uint32(len(st)) == sel.NumMessages {
		for u := range st {
			uids = append(uids, u)
		}
		mode = ModeUnchanged
	} else {
		data, err := c.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
		if err != nil {
			return nil, mode, fmt.Errorf("uid search: %w", err)
		}
		for _, u := range data.AllUIDs() {
			uids = append(uids, uint32(u))
		}
	}

	changed := map[uint32]string{}
	if prev.ModSeq < sel.HighestModSeq {
		var err error
		if changed, err = fetchFlags(c, all, prev.ModSeq); err != nil {
			return nil, mode, err
		}
	}

	remote := make(map[uint32]string, len(uids))
	var unknown []imap.UID
	for _, u := range uids {
		if f, ok := changed[u]; ok {
			remote[u] = f
		} else if f, ok := st[u]; ok {
			remote[u] = f
		} else {
			unknown = append(unknown, imap.UID(u))
		}
	}
	if len(unknown) > 0 {
		m, err := fetchFlags(c, imap.UIDSetNum(unknown...), 0)
		if err != nil {
			return nil, mode, err
		}
		for u, f := range m {
			remote[u] = f
		}
	}
	return remote, mode, nil
}
