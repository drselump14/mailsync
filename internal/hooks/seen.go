package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/drselump14/mailsync/internal/syncer"
)

// seenTTL: how long a notified Message-ID is remembered.
const seenTTL = 90 * 24 * time.Hour

// seenStore remembers which messages were already notified, so a message
// re-downloaded later (restored from archive/trash, moved back to INBOX, the
// same mail reaching two accounts) doesn't alert again.
type seenStore struct {
	path string
	m    map[string]int64 // key -> unix time notified
}

func loadSeen(path string) *seenStore {
	s := &seenStore{path: path, m: map[string]int64{}}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &s.m)
	}
	cutoff := now().Add(-seenTTL).Unix()
	for k, t := range s.m {
		if t < cutoff {
			delete(s.m, k)
		}
	}
	return s
}

func msgKey(account string, m syncer.NewMsg) string {
	if m.MessageID != "" {
		return m.MessageID
	}
	return "nomsgid|" + account + "|" + m.From + "|" + m.Subject + "|" + strconv.FormatInt(m.Date.Unix(), 10)
}

func (s *seenStore) has(k string) bool { _, ok := s.m[k]; return ok }

func (s *seenStore) add(k string) { s.m[k] = now().Unix() }

func (s *seenStore) save() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(s.m)
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

var now = time.Now
