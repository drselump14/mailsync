package syncer

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"

	"github.com/drselump14/mailsync/internal/testimap"
)

// TestOfflineimapInterop runs a two-way mailsync session (incl. a mutt-style
// move and a local draft, uploaded with push_new), then asks a real
// offlineimap (--dry-run) whether it would change anything. Set
// OFFLINEIMAP=/path/to/offlineimap to enable.
func TestOfflineimapInterop(t *testing.T) {
	oi := os.Getenv("OFFLINEIMAP")
	if oi == "" {
		t.Skip("OFFLINEIMAP not set")
	}
	srv := testimap.Start(t, "Archive", "Sent Mail", "Sub/Folder")
	c := srv.Client()
	for i := 0; i < 5; i++ {
		testimap.Append(t, c, "INBOX", testimap.Msg(fmt.Sprint("in", i)))
	}
	testimap.Append(t, c, "Sent Mail", testimap.Msg("sent"), imap.FlagSeen)
	testimap.Append(t, c, "Sub/Folder", testimap.Msg("nested"), imap.FlagFlagged)

	s := newSyncer(t, srv.Addr)
	s.Acct.PushFlags, s.Acct.PushDeletes, s.Acct.PushNew = true, true, true
	s.Acct.NameTrans = map[string]string{"Sent Mail": "sent"}
	s.mustRun(t)

	root := s.Acct.Maildir
	inbox, archive := filepath.Join(root, "INBOX"), filepath.Join(root, "Archive")
	// Local activity: read 1, flag 2, delete 3, mutt-move 4 to Archive, new draft.
	for uid, fl := range map[int]string{1: "S", 2: "F"} {
		f := fileFor(t, inbox, uid)
		prefix, _, _ := strings.Cut(f[4:], ":2,")
		os.Rename(filepath.Join(inbox, f), filepath.Join(inbox, "cur", prefix+":2,"+fl))
	}
	os.Remove(filepath.Join(inbox, fileFor(t, inbox, 3)))
	f4 := fileFor(t, inbox, 4)
	os.Rename(filepath.Join(inbox, f4), filepath.Join(archive, f4))
	os.WriteFile(filepath.Join(archive, "new", "1700000000.d.h"), testimap.Msg("draft"), 0o600)
	// Server activity: new mail.
	testimap.Append(t, c, "INBOX", testimap.Msg("fresh"))

	s.mustRun(t)
	if r := total(s.mustRun(t)); r.Changed() {
		t.Fatalf("mailsync not converged: %+v", r)
	}

	host, port, _ := net.SplitHostPort(srv.Addr)
	rc := filepath.Join(t.TempDir(), "offlineimaprc")
	os.WriteFile(rc, []byte(fmt.Sprintf(`[general]
accounts = test
metadata = %s
ui = basic

[Account test]
localrepository = test-Local
remoterepository = test-Remote

[Repository test-Local]
type = Maildir
localfolders = %s
nametrans = lambda f: {'sent': 'Sent Mail'}.get(f, f)

[Repository test-Remote]
type = IMAP
remotehost = %s
remoteport = %s
ssl = no
starttls = no
remoteuser = %s
remotepass = %s
nametrans = lambda f: {'Sent Mail': 'sent'}.get(f, f)
`, s.Gen.StateDir, root, host, port, testimap.User, testimap.Pass)), 0o600)

	out, err := exec.Command(oi, "-c", rc, "--dry-run", "-o").CombinedOutput()
	log := string(out)
	if err != nil || strings.Contains(log, "ERROR") {
		t.Fatalf("offlineimap failed: %v\n%s", err, log)
	}
	for _, f := range []string{"INBOX", "Archive", "Sent Mail", "Sub/Folder"} {
		if !strings.Contains(log, "Syncing "+f) {
			t.Errorf("offlineimap did not sync %s\n%s", f, log)
		}
	}
	// Any planned action (dry-run prints some without a [DRYRUN] tag).
	for _, line := range strings.Split(log, "\n") {
		for _, act := range []string{"[DRYRUN]", "Deleting", "Adding flag", "Copy message", "Uploading", "Creating"} {
			if strings.Contains(line, act) {
				t.Errorf("offlineimap would act: %s", strings.TrimSpace(line))
			}
		}
	}
	t.Logf("offlineimap output:\n%s", log)
}
