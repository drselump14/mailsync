// Package config loads the mailsync TOML configuration.
package config

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/drselump14/mailsync/internal/layout"
)

type Duration struct{ time.Duration }

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

type Config struct {
	Path     string    `toml:"-"`
	General  General   `toml:"general"`
	Notmuch  Notmuch   `toml:"notmuch"`
	Postsync Postsync  `toml:"postsync"`
	Accounts []Account `toml:"account"`
}

// Postsync runs after the notmuch stage for syncs that changed mail.
type Postsync struct {
	Commands []string `toml:"commands"` // sh -c, with MAILSYNC_ACCOUNTS / MAILSYNC_NEW
	// New-mail notification (default on): unread messages arriving in
	// NotifyFolders. Notifier: "terminal-notifier" (default; falls back to
	// osascript when missing), "osascript", "none", or a path to a
	// terminal-notifier-compatible command.
	Notify        *bool    `toml:"notify"`
	Notifier      string   `toml:"notifier"`
	NotifyFolders []string `toml:"notify_folders"` // default ["INBOX"]
	NotifyClick   string   `toml:"notify_click"`   // shell command on click (terminal-notifier -execute)
	// Skip messages that arrived (server INTERNALDATE) longer ago than this:
	// old mail restored or moved into INBOX isn't "new". Default 24h; "0s" = no limit.
	NotifyMaxAge *Duration `toml:"notify_max_age"`
	Sound        string    `toml:"sound"` // default "default"; "" or "none" for silent
}

func (p Postsync) NotifyEnabled() bool { return (p.Notify == nil || *p.Notify) && p.Notifier != "none" }

// Notmuch runs `notmuch new` after syncs that changed mail.
type Notmuch struct {
	Enabled  bool     `toml:"enabled"`
	Cmd      string   `toml:"cmd"`       // default "notmuch"
	Config   string   `toml:"config"`    // NOTMUCH_CONFIG, optional
	TagBatch string   `toml:"tag_batch"` // notmuch tag --batch --input=FILE after new
	After    []string `toml:"after"`     // sh -c commands run after tagging
	Debounce Duration `toml:"debounce"`  // daemon: coalesce changes, default 2s
}

type General struct {
	MaildirRoot string `toml:"maildir_root"`
	StateDir    string `toml:"state_dir"`
	Socket      string `toml:"socket"`
	Notify      bool   `toml:"notify"`
	OamaCmd     string `toml:"oama_cmd"`
	// OAuth: "builtin" (default; Go port of oama-rs) or "oama" (run OamaCmd).
	// Both use the same oama config file and token storage.
	OAuth      string `toml:"oauth"`
	OamaConfig string `toml:"oama_config"` // default ~/.config/oama/config.yaml
}

type Account struct {
	Name string `toml:"name"`
	Host string `toml:"host"`
	Port int    `toml:"port"`
	// TLS: "implicit" (default, port 993), "starttls", or "none" (testing only).
	TLS  string `toml:"tls"`
	User string `toml:"user"`
	// Auth: "oauth2" (via oama, XOAUTH2) or "password" (via password_cmd).
	Auth        string `toml:"auth"`
	OamaEmail   string `toml:"oama_email"`   // defaults to user
	OamaService string `toml:"oama_service"` // google | microsoft, for `mailsync auth`
	PasswordCmd string `toml:"password_cmd"`

	Interval Duration `toml:"interval"`
	Idle     []string `toml:"idle"`
	Include  []string `toml:"folders_include"` // glob patterns; empty = all
	Exclude  []string `toml:"folders_exclude"`
	Maildir  string   `toml:"maildir"` // defaults to <maildir_root>/<name>

	// offlineimap-compatible layout. Point state_dir at ~/.offlineimap,
	// maildir at offlineimap's localfolders, and set offlineimap_account to
	// the [Account X] name to share state with an existing offlineimap setup.
	OfflineimapAccount string            `toml:"offlineimap_account"` // default: name
	LocalRepository    string            `toml:"local_repository"`    // default: <account>-Local
	RemoteRepository   string            `toml:"remote_repository"`   // default: <account>-Remote
	Sep                string            `toml:"sep"`                 // local folder separator, default "."
	NameTrans          map[string]string `toml:"nametrans"`           // remote folder -> local folder

	// Command run (via sh -c) after a sync that changed something.
	PostsyncHook string `toml:"postsync_hook"`

	// Two-way options (off by default: the server is never modified).
	PushFlags   bool `toml:"push_flags"`   // local flag changes -> server
	PushDeletes bool `toml:"push_deletes"` // locally deleted files -> \Deleted + UID EXPUNGE
	PushNew     bool `toml:"push_new"`     // local-only messages (mutt moves, drafts) -> APPEND

	// ArchiveFolder for `mailsync archive` (server name). Default: Gmail
	// "[Gmail]/All Mail" (archive = drop the INBOX label), else "Archive".
	ArchiveFolder string `toml:"archive_folder"`
}

// ReadOnly reports whether folders can be opened with EXAMINE.
func (a *Account) ReadOnly() bool { return !a.PushFlags && !a.PushDeletes && !a.PushNew }

func DefaultPath() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "mailsync", "config.toml")
	}
	return filepath.Join(home(), ".config", "mailsync", "config.toml")
}

func Load(p string) (*Config, error) {
	var c Config
	if _, err := toml.DecodeFile(p, &c); err != nil {
		return nil, fmt.Errorf("load config %s: %w", p, err)
	}
	c.Path = p
	if err := c.normalize(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) normalize() error {
	g := &c.General
	if g.MaildirRoot == "" {
		g.MaildirRoot = "~/Mail"
	}
	if g.StateDir == "" {
		g.StateDir = "~/.local/state/mailsync"
	}
	g.MaildirRoot = expand(g.MaildirRoot)
	g.StateDir = expand(g.StateDir)
	if g.Socket == "" {
		g.Socket = filepath.Join(g.StateDir, "ctl.sock")
	}
	g.Socket = expand(g.Socket)
	if g.OamaCmd == "" {
		g.OamaCmd = "oama"
	}
	if g.OAuth == "" {
		g.OAuth = "builtin"
	}
	if g.OAuth != "builtin" && g.OAuth != "oama" {
		return fmt.Errorf("general.oauth must be \"builtin\" or \"oama\", got %q", g.OAuth)
	}
	g.OamaConfig = expand(g.OamaConfig)
	n := &c.Notmuch
	if n.Cmd == "" {
		n.Cmd = "notmuch"
	}
	n.Config, n.TagBatch = expand(n.Config), expand(n.TagBatch)
	if n.Debounce.Duration == 0 {
		n.Debounce.Duration = 2 * time.Second
	}
	ps := &c.Postsync
	if ps.Notifier == "" {
		ps.Notifier = "terminal-notifier"
	}
	ps.Notifier = expand(ps.Notifier)
	if ps.NotifyFolders == nil {
		ps.NotifyFolders = []string{"INBOX"}
	}
	if ps.Sound == "" {
		ps.Sound = "default"
	}
	if ps.NotifyMaxAge == nil {
		ps.NotifyMaxAge = &Duration{24 * time.Hour}
	}
	seen := map[string]bool{}
	for i := range c.Accounts {
		a := &c.Accounts[i]
		if a.Name == "" || strings.ContainsAny(a.Name, "/ ") {
			return fmt.Errorf("account %d: name required, no '/' or spaces", i)
		}
		if seen[a.Name] {
			return fmt.Errorf("duplicate account %q", a.Name)
		}
		seen[a.Name] = true
		if a.Host == "" || a.User == "" {
			return fmt.Errorf("account %s: host and user required", a.Name)
		}
		if a.TLS == "" {
			a.TLS = "implicit"
		}
		if a.Port == 0 {
			if a.TLS == "implicit" {
				a.Port = 993
			} else {
				a.Port = 143
			}
		}
		if a.Auth == "" {
			a.Auth = "oauth2"
		}
		switch a.Auth {
		case "oauth2":
			if a.OamaEmail == "" {
				a.OamaEmail = a.User
			}
		case "password":
			if a.PasswordCmd == "" {
				return fmt.Errorf("account %s: password_cmd required for auth=password", a.Name)
			}
		default:
			return fmt.Errorf("account %s: auth must be oauth2 or password", a.Name)
		}
		if a.Interval.Duration == 0 {
			a.Interval.Duration = 5 * time.Minute
		}
		if a.OfflineimapAccount == "" {
			a.OfflineimapAccount = a.Name
		}
		if a.LocalRepository == "" {
			a.LocalRepository = a.OfflineimapAccount + "-Local"
		}
		if a.RemoteRepository == "" {
			a.RemoteRepository = a.OfflineimapAccount + "-Remote"
		}
		if a.Sep == "" {
			a.Sep = "."
		}
		if a.ArchiveFolder == "" {
			a.ArchiveFolder = "Archive"
			if a.Gmail() {
				a.ArchiveFolder = "[Gmail]/All Mail"
			}
		}
		if a.Maildir == "" {
			a.Maildir = filepath.Join(g.MaildirRoot, a.Name)
		}
		a.Maildir = expand(a.Maildir)
	}
	return nil
}

func (c *Config) Account(name string) (*Account, bool) {
	for i := range c.Accounts {
		if c.Accounts[i].Name == name {
			return &c.Accounts[i], true
		}
	}
	return nil, false
}

func (c *General) Layout(a *Account) *layout.Layout {
	return &layout.Layout{
		MetaDir:    c.StateDir,
		Account:    a.OfflineimapAccount,
		LocalRepo:  a.LocalRepository,
		RemoteRepo: a.RemoteRepository,
		Root:       a.Maildir,
		Sep:        a.Sep,
		NameTrans:  a.NameTrans,
	}
}

// Gmail reports whether the account is on Gmail / Google Workspace.
func (a *Account) Gmail() bool {
	h := strings.ToLower(a.Host)
	return h == "imap.gmail.com" || h == "imap.googlemail.com"
}

// WantFolder applies include/exclude patterns to a server folder name. A
// pattern matches if equal to the name (so "[Gmail]/Trash" works literally)
// or as a glob where '*' also crosses '/'.
func (a *Account) WantFolder(name string) bool {
	match := func(p string) bool {
		if p == name {
			return true
		}
		// '*' should span hierarchy levels ("Archive*" covers "Archive/2026"),
		// so hide '/' from path.Match.
		ok, _ := path.Match(strings.ReplaceAll(p, "/", "\x00"), strings.ReplaceAll(name, "/", "\x00"))
		return ok
	}
	for _, p := range a.Exclude {
		if match(p) {
			return false
		}
	}
	if len(a.Include) == 0 {
		return true
	}
	for _, p := range a.Include {
		if match(p) {
			return true
		}
	}
	return false
}

func home() string {
	h, _ := os.UserHomeDir()
	return h
}

func expand(p string) string {
	if p == "~" {
		return home()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home(), p[2:])
	}
	return os.ExpandEnv(p)
}
