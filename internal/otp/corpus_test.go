package otp

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/drselump14/mailsync/internal/msginfo"
)

// TestCorpus scans the newest 20000 files of a maildir
// (MAILSYNC_OTP_CORPUS) and prints only counts: no codes, no message text.
func TestCorpus(t *testing.T) {
	root := os.Getenv("MAILSYNC_OTP_CORPUS")
	if root == "" {
		t.Skip("MAILSYNC_OTP_CORPUS not set")
	}
	subjHint := regexp.MustCompile(`(?i)code|コード|otp|passcode|パスワード|認証|確認|verif|sign.?in|login|ログイン|security|2fa|one.?time`)
	var files []string
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && (strings.Contains(p, "/cur/") || strings.Contains(p, "/new/")) {
			files = append(files, p)
		}
		return nil
	})
	sort.Sort(sort.Reverse(sort.StringSlice(files)))
	files = files[:min(20000, len(files))]
	var hits, hinted int
	lens := map[int]int{}
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		in := msginfo.ParseAll(b)
		c := Find(in.Subject, msginfo.Extract(b, 16<<10).Body)
		if c == "" {
			continue
		}
		hits++
		lens[len(c)]++
		if subjHint.MatchString(in.Subject) {
			hinted++
		}
	}
	t.Logf("scanned %d, hits %d, subject looks OTP-ish %d, code lengths %v", len(files), hits, hinted, lens)
}
