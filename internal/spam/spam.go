// Package spam reports an INBOX message as spam: it is moved, on the
// server, to the account's spam folder (the one LIST marks \Junk: Gmail's
// [Gmail]/Spam, iCloud's Junk), which is also how Gmail learns from it.
// The spam folder is usually not synced, so the move is done over IMAP
// rather than in the maildir; the local copy is then removed.
package spam

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/imapd"
	"github.com/drselump14/mailsync/internal/layout"
	"github.com/drselump14/mailsync/internal/syncer"
)

var uidRe = regexp.MustCompile(`,U=(\d+)`)

// ErrNotOnServer: the file has no UID yet (written here, not uploaded).
var ErrNotOnServer = errors.New("not on the server yet (sync first)")

// Dial is how the server is reached (tests replace it).
var Dial = func(ctx context.Context, cfg *config.Config, a *config.Account) (*imapclient.Client, error) {
	return syncer.Dial(ctx, cfg.General, *a, nil)
}

// Report moves INBOX file path of account a to its spam folder on the
// server and removes the local file. It returns the folder.
func Report(ctx context.Context, cfg *config.Config, a *config.Account, path string) (string, error) {
	m := uidRe.FindStringSubmatch(path)
	if m == nil {
		return "", ErrNotOnServer
	}
	uid, err := strconv.ParseUint(m[1], 10, 32)
	if err != nil {
		return "", ErrNotOnServer
	}
	folder, err := move(ctx, cfg, a, uint32(uid))
	if err != nil {
		return "", err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return folder, err
	}
	return folder, nil
}

// move moves the message to the spam folder on the server.
func move(ctx context.Context, cfg *config.Config, a *config.Account, uid uint32) (string, error) {
	if a.IMAPBackend == "elixir" {
		lay := cfg.General.Layout(a)
		validity, err := layout.ReadValidity(lay.RemoteValidityPath(lay.Resolve("INBOX", '/')))
		if err != nil {
			return "", err
		}
		return imapd.Spam(ctx, cfg.General.IMAPDSocket, a.Name, uid, validity, a.SpamFolder)
	}
	c, err := Dial(ctx, cfg, a)
	if err != nil {
		return "", err
	}
	defer c.Close()
	folder := a.SpamFolder
	if folder == "" {
		if folder, err = junkFolder(c); err != nil {
			return "", err
		}
	}
	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		return "", fmt.Errorf("select INBOX: %w", err)
	}
	if err := syncer.MoveUIDs(c, []uint32{uid}, folder); err != nil {
		return "", fmt.Errorf("move to %s: %w", folder, err)
	}
	return folder, nil
}

func junkFolder(c *imapclient.Client) (string, error) {
	list, err := c.List("", "*", nil).Collect()
	if err != nil {
		return "", fmt.Errorf("list folders: %w", err)
	}
	return findJunk(list, c.Caps().Has("X-GM-EXT-1"))
}

// findJunk is the folder LIST marks \Junk, else one named Junk or Spam. Not by
// name on Gmail: when its spam folder is hidden from IMAP, a folder of that
// name is an ordinary label, and moving mail there reports nothing.
func findJunk(list []*imap.ListData, gmail bool) (string, error) {
	byName := ""
	for _, mb := range list {
		for _, at := range mb.Attrs {
			if at == imap.MailboxAttrJunk {
				return mb.Mailbox, nil
			}
		}
		base := mb.Mailbox[strings.LastIndexAny(mb.Mailbox, "/.")+1:]
		if n := strings.ToLower(base); byName == "" && (n == "junk" || n == "spam") {
			byName = mb.Mailbox
		}
	}
	if gmail {
		return "", errors.New("Gmail hides its Spam folder: turn on Settings > Labels > Spam > Show in IMAP")
	}
	if byName == "" {
		return "", errors.New("no spam folder on the server (set spam_folder)")
	}
	return byName, nil
}
