package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/inbox"
)

func writeMsg(t *testing.T, dir, sub, name, id, from, subj, date string) {
	os.MkdirAll(filepath.Join(dir, sub), 0o700)
	body := "Message-ID: <" + id + ">\r\nFrom: " + from + "\r\nSubject: " + subj + "\r\nDate: " + date + "\r\n\r\nhi\r\n"
	if err := os.WriteFile(filepath.Join(dir, sub, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInboxMessages(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root},
		Views: config.Views{Enabled: true, Root: root},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."},
			{Name: "h", Maildir: filepath.Join(root, "h"), OfflineimapAccount: "h", Sep: "."}}}
	writeMsg(t, filepath.Join(root, "w", "INBOX"), "new", "1,U=1", "a.b+c@x", "Billing <b@acme.com>", "Invoice", "Mon, 30 Nov 2026 10:00:00 +0900")
	writeMsg(t, filepath.Join(root, "w", "INBOX"), "cur", "2,U=2:2,S", "old@x", "Tanaka <t@corp.jp>", "会議の件", "Sun, 29 Nov 2026 10:00:00 +0900")
	writeMsg(t, filepath.Join(root, "w", "INBOX"), "cur", "3,U=3:2,ST", "trash@x", "X <x@x>", "trashed", "Tue, 01 Dec 2026 10:00:00 +0900")
	writeMsg(t, filepath.Join(root, "h", "INBOX"), "new", "4,U=4", "new@x", "Mom <m@home>", "Dinner", "Wed, 02 Dec 2026 18:00:00 +0900")
	writeMsg(t, filepath.Join(root, "h", "INBOX"), "new", "5,U=5", "a.b+c@x", "Billing <b@acme.com>", "Invoice", "Mon, 30 Nov 2026 10:00:00 +0900") // same mail, 2nd account

	ms := inbox.Messages(cfg)
	var got []string
	for _, m := range ms {
		u := "read"
		if m.Unread {
			u = "unread"
		}
		got = append(got, m.Subject+"/"+m.Account+"/"+u)
	}
	if strings.Join(got, " ") != "Dinner/h/unread Invoice/w/unread 会議の件/w/read" && strings.Join(got, " ") != "Dinner/h/unread Invoice/h/unread 会議の件/w/read" {
		t.Fatalf("inbox = %v", got)
	}
	if ms[0].From != "Mom" || ms[0].ID != "new@x" {
		t.Fatalf("first = %+v", ms[0])
	}

	args := neomuttArgs(cfg, "a.b+c@x", filepath.Join(root, "w", "INBOX", "new", "1,U=1"))
	if args[2] != filepath.Join(root, "@Inbox") {
		t.Fatalf("folder = %s (want @Inbox view)", args[2])
	}
	if want := `push "<first-entry><search>~i a\\.b\\+c@x<enter><display-message>"`; args[4] != want {
		t.Fatalf("push = %s\nwant   %s", args[4], want)
	}
	args = neomuttArgs(cfg, "x@y", filepath.Join(root, "w", "archive", "cur", "9:2,S"))
	if args[2] != filepath.Join(root, "w", "archive") {
		t.Fatalf("non-inbox folder = %s", args[2])
	}
}
