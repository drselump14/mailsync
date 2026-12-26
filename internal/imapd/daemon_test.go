package imapd_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drselump14/mailsync/internal/imapd"
	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/syncer"
	"github.com/drselump14/mailsync/internal/testimap"
)

// TestDaemonWithService runs the whole thing: `mailsync daemon`, which does no
// IMAP itself, and the service, which tells it when to sync.
func TestDaemonWithService(t *testing.T) {
	srv := testimap.Start(t, usual...)
	c := srv.Client()
	testimap.Append(t, c, "INBOX", testimap.Msg("one"))
	cfg, dir := loadConfig(t, srv)
	stop := startService(t, cfg, dir)

	log, err := os.Create(filepath.Join(dir, "daemon.log"))
	if err != nil {
		t.Fatal(err)
	}
	mailsync := func(args ...string) *exec.Cmd {
		cmd := exec.Command(buildMailsync(t), append([]string{"-c", dir + "/config.yaml"}, args...)...)
		cmd.Env = append(os.Environ(), "HOME="+dir)
		cmd.Stdout, cmd.Stderr = log, log
		return cmd
	}
	daemon := mailsync("daemon")
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		daemon.Process.Kill()
		daemon.Wait()
		if out, _ := os.ReadFile(log.Name()); t.Failed() {
			t.Logf("%s", out)
		}
	})
	b := &box{t, c, &syncer.Syncer{Gen: cfg.General, Acct: cfg.Accounts[0]}}
	arrives := func(folder, subject string) {
		t.Helper()
		start := time.Now()
		for time.Since(start) < 15*time.Second {
			for _, sub := range []string{"new", "cur"} {
				files, _ := filepath.Glob(filepath.Join(b.dir(folder), sub, "*"))
				for _, f := range files {
					if data, _ := os.ReadFile(f); subjectOf(data) == subject {
						t.Logf("%s after %s", subject, time.Since(start).Round(time.Millisecond))
						return
					}
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%q did not arrive in %s", subject, folder)
	}
	arrives("INBOX", "one")
	testimap.Append(t, c, "INBOX", testimap.Msg("two"))
	arrives("INBOX", "two")

	// The service dies. A sync that starts meanwhile waits for the new one,
	// and mail that came in between is found.
	stop()
	testimap.Append(t, c, "INBOX", testimap.Msg("three"))
	b.move("INBOX", "one", "Archive")
	waiting := mailsync("ctl", "sync", "-w")
	if err := waiting.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	startService(t, cfg, dir)
	if err := waiting.Wait(); err != nil {
		t.Fatal(err)
	}
	arrives("INBOX", "three")
	b.want("INBOX", "three,two")
	b.want("Archive", "one")

	if _, err := maildir.RenameFlags(b.file("INBOX", "two"), "S"); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(buildMailsync(t), "-c", dir+"/config.yaml", "ctl", "sync", "-w").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	b.want("INBOX", `three,two\seen`)
	if out, err := exec.Command(buildMailsync(t), "-c", dir+"/config.yaml", "folders", "a").CombinedOutput(); err != nil ||
		!strings.Contains(string(out), "Archive  1 ") {
		t.Fatalf("%v: %s", err, out)
	}
	if err := imapd.Login(context.Background(), cfg.General.IMAPDSocket, "a"); err != nil {
		t.Fatal(err)
	}
}
