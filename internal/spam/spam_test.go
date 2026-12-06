package spam

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/testimap"
)

func TestReport(t *testing.T) {
	srv := testimap.Start(t, "Junk")
	c := srv.Client()
	testimap.Append(t, c, "INBOX", testimap.Msg("buy now"))
	testimap.Append(t, c, "INBOX", testimap.Msg("keep"))
	Dial = func(context.Context, *config.Config, *config.Account) (*imapclient.Client, error) {
		return srv.Client(), nil
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "1_1.1.h,U=1,FMD5=x:2,")
	os.WriteFile(p, []byte("x"), 0o600)

	folder, err := Report(context.Background(), &config.Config{}, &config.Account{}, p)
	if err != nil || folder != "Junk" {
		t.Fatalf("%q %v", folder, err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("local copy kept")
	}
	for mb, want := range map[string]uint32{"INBOX": 1, "Junk": 1} {
		st, err := c.Status(mb, &imap.StatusOptions{NumMessages: true}).Wait()
		if err != nil || *st.NumMessages != want {
			t.Fatalf("%s: %v %v", mb, st, err)
		}
	}
	if _, err := Report(context.Background(), &config.Config{}, &config.Account{}, filepath.Join(dir, "new-no-uid")); err != ErrNotOnServer {
		t.Fatal(err)
	}
}
