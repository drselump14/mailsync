// Package config loads the mailsync TOML configuration.
package config

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"

	"github.com/drselump14/mailsync/internal/layout"
	"github.com/drselump14/mailsync/internal/oauth"
	"github.com/drselump14/mailsync/internal/secret"
)

type Duration struct{ time.Duration }

func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

// UnmarshalText takes Go durations plus whole days ("365d").
func (d *Duration) UnmarshalText(b []byte) error {
	s := string(b)
	if n, ok := strings.CutSuffix(s, "d"); ok {
		if days, err := strconv.Atoi(n); err == nil && days >= 0 {
			d.Duration = time.Duration(days) * 24 * time.Hour
			return nil
		}
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

type Config struct {
	Path     string   `toml:"-" yaml:"-"`
	General  General  `toml:"general" yaml:"general"`
	Notmuch  Notmuch  `toml:"notmuch" yaml:"notmuch"`
	Postsync Postsync `toml:"postsync" yaml:"postsync"`
	// OnNewMail rules run for new unread mail before notifications.
	OnNewMail []Rule   `toml:"on_new_mail" yaml:"on_new_mail"`
	Index     Index    `toml:"index" yaml:"index"`
	Views     Views    `toml:"views" yaml:"views"`
	API       API      `toml:"api" yaml:"api"`
	Ask       Ask      `toml:"ask" yaml:"ask"`
	Summary   Summary  `toml:"summary" yaml:"summary"`
	Todoist   Todoist  `toml:"todoist" yaml:"todoist"`
	Mail      Mail     `toml:"mail" yaml:"mail"`
	Calendar  Calendar `toml:"calendar" yaml:"calendar"`
	MCP       MCP      `toml:"mcp" yaml:"mcp"`
	// OAuth: oama-style settings (encryption + services) inline, instead of
	// a separate ~/.config/oama/config.yaml. Token storage stays oama's.
	OAuth    *oauth.Configuration `toml:"oauth" yaml:"oauth"`
	Accounts []Account            `toml:"account" yaml:"account"`
}

// API is the daemon's HTTP API (for Home Assistant, clocks, dashboards).
type API struct {
	Listen string `toml:"listen" yaml:"listen"` // e.g. 127.0.0.1:8767 or 0.0.0.0:8767; "" = off
	// TokenCmd prints the bearer token; default: keychain item api:token
	// (`mailsync api token --generate`). Required unless listening on loopback.
	TokenCmd string `toml:"token_cmd" yaml:"token_cmd"`
	CORS     string `toml:"cors_origin" yaml:"cors_origin"` // Access-Control-Allow-Origin, e.g. "*"
}

// Ask is `mailsync ask`: an LLM behind an OpenAI-compatible API turns a
// question into searches. It sees only the question and account names,
// never mail, so a local (Osaurus, Ollama) or remote (DeepSeek) one works.
type Ask struct {
	// Endpoint is the API base URL; default http://localhost:1337/v1
	// (Osaurus). Ollama: http://localhost:11434/v1.
	Endpoint string `toml:"endpoint" yaml:"endpoint"`
	// Model id; default: the first model the endpoint lists.
	Model string `toml:"model" yaml:"model"`
	// APIKeyCmd prints a bearer token; "" = none (local servers).
	APIKeyCmd string `toml:"api_key_cmd" yaml:"api_key_cmd"`
	// Command, when set, is used instead of Endpoint: a shell command that
	// reads the prompt on stdin and prints the reply, e.g.
	// `aichat -S -m deepseek:deepseek-chat`.
	Command string `toml:"command" yaml:"command"`
}

// Views are cross-account maildirs of hard links (@Inbox, @Unread,
// @Flagged, @Sent, optionally @All) kept in sync both ways, replacing
// notmuch views.
type Views struct {
	Enabled bool   `toml:"enabled" yaml:"enabled"`
	Root    string `toml:"root" yaml:"root"` // default: general.maildir_root
	// AllMail adds @All: every account's mail in one folder (Gmail: All
	// Mail; others: INBOX, archive and sent). Off by default: large.
	AllMail bool `toml:"all_mail" yaml:"all_mail"`
	// AllMailMaxAge keeps @All to mail sent (Date header) within this long;
	// default 365d, 0 = everything. Mail clients load a whole folder.
	AllMailMaxAge *Duration `toml:"all_mail_max_age" yaml:"all_mail_max_age"`
	// Triage writes triage.muttrc (state dir): neomutt scores that put
	// important INBOX mail above bulk (newsletters, notifications), and
	// an A macro marking the bulk mail read. Per-sender overrides:
	// mailsync triage important|bulk ADDR.
	Triage bool `toml:"triage" yaml:"triage"`
}

// Index is mailsync's own full-text search index.
type Index struct {
	Enabled *bool  `toml:"enabled" yaml:"enabled"` // default true
	Path    string `toml:"path" yaml:"path"`       // default ~/.local/state/mailsync/index.db
	// Semantic search: local Model2Vec embeddings, hybrid with keywords.
	// Default on when the model is installed (mailsync index model).
	Semantic *bool  `toml:"semantic" yaml:"semantic"`
	Model    string `toml:"model" yaml:"model"` // model dir; default ~/.local/state/mailsync/models/potion-multilingual-128M
	// Embedd: socket of the embedd service (shared model + your vocab file),
	// e.g. ~/.local/state/embedd/embedd.sock. When set, stored vectors come
	// only from embedd; empty = embed in-process with Model.
	Embedd string `toml:"embedd" yaml:"embedd"`
	// Contexts: a database of LLM-written notes on mail (built by
	// email_ctx.py), searched too when it exists; "none" = don't. Default
	// ~/.local/state/mailsync/contexts.db.
	Contexts string `toml:"contexts" yaml:"contexts"`
}

func (i Index) On() bool { return i.Enabled == nil || *i.Enabled }

// SemanticOn: semantic search wanted (the model must still be installed).
func (i Index) SemanticOn() bool { return i.On() && (i.Semantic == nil || *i.Semantic) }

// Postsync runs after the notmuch stage for syncs that changed mail.
type Postsync struct {
	Commands []string `toml:"commands" yaml:"commands"` // sh -c, with MAILSYNC_ACCOUNTS / MAILSYNC_NEW
	// New-mail notification (default on): unread messages arriving in
	// NotifyFolders. Notifier: "terminal-notifier" (default; mailsync's
	// own build from notifier/build.sh when installed (/Applications or
	// ~/.local/state/mailsync); falls back to
	// osascript when missing), "osascript", "none", or a path to a
	// terminal-notifier-compatible command.
	Notify        *bool    `toml:"notify" yaml:"notify"`
	Notifier      string   `toml:"notifier" yaml:"notifier"`
	NotifyFolders []string `toml:"notify_folders" yaml:"notify_folders"` // default ["INBOX"]
	NotifyClick   string   `toml:"notify_click" yaml:"notify_click"`     // shell command on click (terminal-notifier -execute)
	// Skip messages that arrived (server INTERNALDATE) longer ago than this:
	// old mail restored or moved into INBOX isn't "new". Default 24h; "0s" = no limit.
	NotifyMaxAge *Duration `toml:"notify_max_age" yaml:"notify_max_age"`
	Sound        string    `toml:"sound" yaml:"sound"` // default "default"; "" or "none" for silent
}

func (p Postsync) NotifyEnabled() bool { return (p.Notify == nil || *p.Notify) && p.Notifier != "none" }

// Rule acts on new unread mail (in postsync.notify_folders) that matches.
// Rules run in order; the first match wins unless it sets continue.
type Rule struct {
	Name  string    `toml:"name" yaml:"name"`
	Match RuleMatch `toml:"match" yaml:"match"`
	// Run: plugin command (sh -c). The message is passed as JSON on stdin;
	// MAILSYNC_RULE and MAILSYNC_ACCOUNT are set. A leading "mailsync "
	// runs this binary.
	Run     string   `toml:"run" yaml:"run"`
	Notify  *bool    `toml:"notify" yaml:"notify"`   // false: no new-mail notification for it
	Sound   string   `toml:"sound" yaml:"sound"`     // notification sound for it
	Actions []string `toml:"actions" yaml:"actions"` // read, flag, archive
	// Continue: also apply later matching rules.
	Continue bool `toml:"continue" yaml:"continue"`
}

// RuleMatch: every field set must match. Strings are regular expressions
// (Go syntax, case-insensitive unless the pattern says otherwise with (?-i)).
type RuleMatch struct {
	Account string `toml:"account" yaml:"account"`
	Folder  string `toml:"folder" yaml:"folder"`   // server folder name, e.g. INBOX
	From    string `toml:"from" yaml:"from"`       // sender address or "Name <addr>"
	To      string `toml:"to" yaml:"to"`           // To + Cc
	Subject string `toml:"subject" yaml:"subject"` //
	Body    string `toml:"body" yaml:"body"`       // decoded text body
	OTP     *bool  `toml:"otp" yaml:"otp"`         // a one-time code was found (or not)
	// Newsletter: the mail offers a way to unsubscribe (List-Unsubscribe
	// header, or unsubscribe wording in English/Japanese/Indonesian).
	Newsletter *bool `toml:"newsletter" yaml:"newsletter"`
	// MaxAge: only mail that arrived (server time) at most this long ago.
	MaxAge *Duration `toml:"max_age" yaml:"max_age"`
}

var ruleActions = []string{"read", "flag", "archive"}

func (c *Config) checkRules() error {
	for i, r := range c.OnNewMail {
		name := r.Name
		if name == "" {
			name = fmt.Sprintf("#%d", i+1)
			c.OnNewMail[i].Name = name
		}
		m := r.Match
		for _, p := range []string{m.Account, m.Folder, m.From, m.To, m.Subject, m.Body} {
			if p == "" {
				continue
			}
			if _, err := regexp.Compile("(?i)" + p); err != nil {
				return fmt.Errorf("on_new_mail rule %s: %w", name, err)
			}
		}
		for _, a := range r.Actions {
			if !slices.Contains(ruleActions, a) {
				return fmt.Errorf("on_new_mail rule %s: unknown action %q (want %s)", name, a, strings.Join(ruleActions, ", "))
			}
		}
	}
	return nil
}

// Notmuch runs `notmuch new` after syncs that changed mail.
type Notmuch struct {
	Enabled  bool   `toml:"enabled" yaml:"enabled"`
	Cmd      string `toml:"cmd" yaml:"cmd"`             // default "notmuch"
	Config   string `toml:"config" yaml:"config"`       // NOTMUCH_CONFIG, optional
	TagBatch string `toml:"tag_batch" yaml:"tag_batch"` // notmuch tag --batch --input=FILE after new
	// ArchiveTag: messages given this tag while still in an INBOX folder are
	// archived by the daemon (e.g. neomutt: <modify-labels-then-hide>+archive).
	ArchiveTag string   `toml:"archive_tag" yaml:"archive_tag"`
	After      []string `toml:"after" yaml:"after"`       // sh -c commands run after tagging
	Debounce   Duration `toml:"debounce" yaml:"debounce"` // daemon: coalesce changes, default 2s
}

type General struct {
	MaildirRoot string `toml:"maildir_root" yaml:"maildir_root"`
	StateDir    string `toml:"state_dir" yaml:"state_dir"`
	Socket      string `toml:"socket" yaml:"socket"`
	// IMAPDSocket: where the Elixir IMAP service (imapd/) listens, for
	// accounts with imap_backend: elixir. Default <state_dir>/imapd.sock.
	IMAPDSocket string `toml:"imapd_socket" yaml:"imapd_socket"`
	Notify      bool   `toml:"notify" yaml:"notify"`
	OamaCmd     string `toml:"oama_cmd" yaml:"oama_cmd"`
	// OAuth: "builtin" (default; Go port of oama-rs) or "oama" (run OamaCmd).
	// Both use the same oama config file and token storage.
	OAuth string `toml:"oauth" yaml:"oauth"`
	// Daemon: when an account's OAuth grant is revoked/expired, open the
	// browser to re-authorize (default true), at most once per cooldown.
	AutoReauth     *bool    `toml:"auto_reauth" yaml:"auto_reauth"`
	ReauthCooldown Duration `toml:"reauth_cooldown" yaml:"reauth_cooldown"` // default 30m
	OamaConfig     string   `toml:"oama_config" yaml:"oama_config"`         // default ~/.config/oama/config.yaml; unused if the config has an oauth section

	// OAuthInline is the top-level `oauth:` section, copied here so code that
	// only sees General can find it.
	OAuthInline *oauth.Configuration `toml:"-" yaml:"-"`
}

type Account struct {
	Name string `toml:"name" yaml:"name"`
	Host string `toml:"host" yaml:"host"`
	Port int    `toml:"port" yaml:"port"`
	// TLS: "implicit" (default, port 993), "starttls", or "none" (testing only).
	TLS string `toml:"tls" yaml:"tls"`
	// IMAPBackend: "go" (default), or "elixir" to let the Elixir IMAP
	// service do what it can do so far (moving spam). Sync is always Go.
	IMAPBackend string `toml:"imap_backend" yaml:"imap_backend"`
	User        string `toml:"user" yaml:"user"`
	// Auth: "oauth2" (via oama, XOAUTH2) or "password" (via password_cmd).
	Auth        string `toml:"auth" yaml:"auth"`
	OamaEmail   string `toml:"oama_email" yaml:"oama_email"`     // defaults to user
	OamaService string `toml:"oama_service" yaml:"oama_service"` // google | microsoft, for `mailsync auth`
	PasswordCmd string `toml:"password_cmd" yaml:"password_cmd"`

	Interval Duration `toml:"interval" yaml:"interval"`
	Idle     []string `toml:"idle" yaml:"idle"`
	Include  []string `toml:"folders_include" yaml:"folders_include"` // glob patterns; empty = all
	Exclude  []string `toml:"folders_exclude" yaml:"folders_exclude"`
	Maildir  string   `toml:"maildir" yaml:"maildir"` // defaults to <maildir_root>/<name>

	// offlineimap-compatible layout. Point state_dir at ~/.offlineimap,
	// maildir at offlineimap's localfolders, and set offlineimap_account to
	// the [Account X] name to share state with an existing offlineimap setup.
	OfflineimapAccount string            `toml:"offlineimap_account" yaml:"offlineimap_account"` // default: name
	LocalRepository    string            `toml:"local_repository" yaml:"local_repository"`       // default: <account>-Local
	RemoteRepository   string            `toml:"remote_repository" yaml:"remote_repository"`     // default: <account>-Remote
	Sep                string            `toml:"sep" yaml:"sep"`                                 // local folder separator, default "."
	NameTrans          map[string]string `toml:"nametrans" yaml:"nametrans"`                     // remote folder -> local folder

	// Command run (via sh -c) after a sync that changed something.
	PostsyncHook string `toml:"postsync_hook" yaml:"postsync_hook"`

	// Two-way options (off by default: the server is never modified).
	PushFlags   bool `toml:"push_flags" yaml:"push_flags"`     // local flag changes -> server
	PushDeletes bool `toml:"push_deletes" yaml:"push_deletes"` // locally deleted files -> \Deleted + UID EXPUNGE
	PushNew     bool `toml:"push_new" yaml:"push_new"`         // local-only messages (mutt moves, drafts) -> APPEND

	// ArchiveFolder for `mailsync archive` (server name). Default: Gmail
	// "[Gmail]/All Mail" (archive = drop the INBOX label), else "Archive".
	ArchiveFolder string `toml:"archive_folder" yaml:"archive_folder"`
	// SpamFolder: where mail marked spam goes (server name); default: the
	// folder the server marks \Junk ([Gmail]/Spam, Junk).
	SpamFolder string `toml:"spam_folder" yaml:"spam_folder"`

	// Sending (mailsync tui: c, r, R, f). From: the address mail is sent
	// as (default: user, when it is an address). SendCmd: a sendmail-like
	// command given the recipients as arguments and the message on stdin
	// (default: msmtp -a <name>).
	From    string `toml:"from" yaml:"from"`
	SendCmd string `toml:"send_cmd" yaml:"send_cmd"`
}

// FromAddr is the address mail from this account is sent as ("" if unknown).
func (a *Account) FromAddr() string {
	if a.From != "" {
		return a.From
	}
	if strings.Contains(a.User, "@") {
		return a.User
	}
	return ""
}

// Sender is the command that sends this account's mail.
func (a *Account) Sender() string {
	if a.SendCmd != "" {
		return a.SendCmd
	}
	return "msmtp -a " + a.Name
}

// ReadOnly reports whether folders can be opened with EXAMINE.
func (a *Account) ReadOnly() bool { return !a.PushFlags && !a.PushDeletes && !a.PushNew }

// DefaultPath: ~/.config/mailsync/config.yaml, or config.toml if only that
// exists (both formats are supported, chosen by extension).
func DefaultPath() string {
	dir := filepath.Join(home(), ".config", "mailsync")
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		dir = filepath.Join(x, "mailsync")
	}
	for _, n := range []string{"config.yaml", "config.yml", "config.toml"} {
		if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
			return filepath.Join(dir, n)
		}
	}
	return filepath.Join(dir, "config.yaml")
}

func Load(p string) (*Config, error) {
	var c Config
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	switch strings.ToLower(filepath.Ext(p)) {
	case ".yaml", ".yml":
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true) // typos and unquoted "[Gmail]/..." fail loudly
		if err := dec.Decode(&c); err != nil && err != io.EOF {
			return nil, fmt.Errorf("load config %s: %w", p, err)
		}
	default:
		md, err := toml.Decode(string(b), &c)
		if err != nil {
			return nil, fmt.Errorf("load config %s: %w", p, err)
		}
		if und := md.Undecoded(); len(und) > 0 {
			return nil, fmt.Errorf("load config %s: unknown key(s): %v", p, und)
		}
	}
	c.Path = p
	if err := c.normalize(); err != nil {
		return nil, err
	}
	if err := c.checkRules(); err != nil {
		return nil, err
	}
	if err := c.checkMCP(); err != nil {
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
	if g.IMAPDSocket == "" {
		g.IMAPDSocket = filepath.Join(g.StateDir, "imapd.sock")
	}
	g.IMAPDSocket = expand(g.IMAPDSocket)
	if g.OamaCmd == "" {
		g.OamaCmd = "oama"
	}
	if g.OAuth == "" {
		g.OAuth = "builtin"
	}
	if g.ReauthCooldown.Duration == 0 {
		g.ReauthCooldown.Duration = 30 * time.Minute
	}
	if g.OAuth != "builtin" && g.OAuth != "oama" {
		return fmt.Errorf("general.oauth must be \"builtin\" or \"oama\", got %q", g.OAuth)
	}
	g.OamaConfig = expand(g.OamaConfig)
	if c.OAuth != nil {
		// Empty client id/secret: read from the keychain
		// (`mailsync secret set <service> client_id|client_secret`).
		for name, s := range c.OAuth.Services {
			if s.ClientID == "" && s.ClientIDCmd == "" {
				s.ClientIDCmd = secret.LookupCmd(secret.OAuthKey(name, "client_id"), false)
			}
			if s.ClientSecret == "" && s.ClientSecretCmd == "" {
				s.ClientSecretCmd = secret.LookupCmd(secret.OAuthKey(name, "client_secret"), true)
			}
			c.OAuth.Services[name] = s
		}
		g.OAuthInline = c.OAuth
	}
	n := &c.Notmuch
	if n.Cmd == "" {
		n.Cmd = "notmuch"
	}
	n.Config, n.TagBatch = expand(n.Config), expand(n.TagBatch)
	if n.Debounce.Duration == 0 {
		n.Debounce.Duration = 2 * time.Second
	}
	if c.API.TokenCmd == "" {
		c.API.TokenCmd = secret.LookupCmd("api:token", true)
	}
	if c.Views.Root == "" {
		c.Views.Root = g.MaildirRoot
	}
	c.Views.Root = expand(c.Views.Root)
	if c.Views.AllMailMaxAge == nil {
		c.Views.AllMailMaxAge = &Duration{365 * 24 * time.Hour}
	}
	if c.Index.Path == "" {
		c.Index.Path = "~/.local/state/mailsync/index.db"
	}
	c.Index.Path = expand(c.Index.Path)
	if c.Index.Model == "" {
		c.Index.Model = "~/.local/state/mailsync/models/potion-multilingual-128M"
	}
	c.Index.Model = expand(c.Index.Model)
	c.Index.Embedd = expand(c.Index.Embedd)
	switch c.Index.Contexts {
	case "":
		c.Index.Contexts = expand("~/.local/state/mailsync/contexts.db")
	case "none":
		c.Index.Contexts = ""
	default:
		c.Index.Contexts = expand(c.Index.Contexts)
	}
	if c.Ask.Endpoint == "" {
		c.Ask.Endpoint = "http://localhost:1337/v1"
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
		switch a.IMAPBackend {
		case "":
			a.IMAPBackend = "go"
		case "go", "elixir":
		default:
			return fmt.Errorf("account %s: imap_backend must be \"go\" or \"elixir\", got %q", a.Name, a.IMAPBackend)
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
			if a.PasswordCmd == "" { // stored with `mailsync secret set <account>`
				a.PasswordCmd = secret.LookupCmd(secret.AccountKey(a.Name), false)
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

func (g *General) AutoReauthEnabled() bool { return g.AutoReauth == nil || *g.AutoReauth }

// OAuthEnv returns the OAuth environment: the inline `oauth:` section if
// present, else the oama config file.
func (g *General) OAuthEnv() (*oauth.Env, error) {
	if g.OAuthInline != nil {
		return oauth.New(*g.OAuthInline, "mailsync config (oauth section)")
	}
	return oauth.Load(g.OamaConfig)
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

// Summary is the S key of mailsync tui: a local LLM sums up unread mail.
// The mail's text goes to Endpoint, so keep it a model on this machine.
// SummaryEndpoint is another model to sum up with (summary.fallback,
// summary.fallbacks).
type SummaryEndpoint struct {
	// Provider: "openai" (default) or "gemini" (native Gemini REST API).
	// Auto-detected when Endpoint is "gemini" or generativelanguage.googleapis.com.
	Provider string `toml:"provider" yaml:"provider"`
	Endpoint string `toml:"endpoint" yaml:"endpoint"`
	Model    string `toml:"model" yaml:"model"`
	// APIKey: bearer token or Gemini API key (supports $ENV_VAR expansion).
	APIKey string `toml:"api_key" yaml:"api_key"`
	// APIKeyCmd prints the API key; "" = none (or GEMINI_API_KEY for Gemini).
	APIKeyCmd string `toml:"api_key_cmd" yaml:"api_key_cmd"`
	Parallel  int    `toml:"parallel" yaml:"parallel"`
	// Reasoning: sent as reasoning_effort; "none" for a thinking model.
	Reasoning string `toml:"reasoning" yaml:"reasoning"`
}

// MCP is what an AI gets through mailsync mcp.
type MCP struct {
	// Tools it may use; default all but read_email (the mail's text).
	Tools []string `toml:"tools" yaml:"tools"`
	// Accounts it knows of; default all.
	Accounts []string `toml:"accounts" yaml:"accounts"`
	// Hide: regular expressions (case-insensitive); mail whose sender or
	// subject matches is not there for it.
	Hide []string `toml:"hide" yaml:"hide"`
	// Redact: regular expressions taken out of all text, besides
	// masked addresses, and links, long numbers and passwords.
	Redact []string `toml:"redact" yaml:"redact"`
}

var mcpTools = []string{"list_unreads", "list_inbox", "search_mail", "list_events", "mark_read", "archive", "add_todo", "undo",
	"create_event", "list_contacts", "send_email", "read_email"}

// ToolNames are the tools on.
func (m MCP) ToolNames() []string {
	if m.Tools == nil {
		return mcpTools[:len(mcpTools)-1]
	}
	return m.Tools
}

func (m MCP) HideRe() ([]*regexp.Regexp, error)   { return compileAll("mcp.hide", m.Hide) }
func (m MCP) RedactRe() ([]*regexp.Regexp, error) { return compileAll("mcp.redact", m.Redact) }

func compileAll(what string, ps []string) ([]*regexp.Regexp, error) {
	var out []*regexp.Regexp
	for _, p := range ps {
		r, err := regexp.Compile("(?i)" + p)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		if r.MatchString("") {
			return nil, fmt.Errorf("%s: %q matches everything", what, p)
		}
		out = append(out, r)
	}
	return out, nil
}

// checkMCP fails on a typo: one in a list that hides mail would show it.
func (c *Config) checkMCP() error {
	for _, t := range c.MCP.Tools {
		if !slices.Contains(mcpTools, t) {
			return fmt.Errorf("mcp.tools: unknown tool %q (%s)", t, strings.Join(mcpTools, ", "))
		}
	}
	for _, a := range c.MCP.Accounts {
		if _, ok := c.Account(a); !ok {
			return fmt.Errorf("mcp.accounts: unknown account %q", a)
		}
	}
	if _, err := c.MCP.HideRe(); err != nil {
		return err
	}
	_, err := c.MCP.RedactRe()
	return err
}

// Calendar is what happens with the event read from a mail (E in mailsync
// tui).
type Calendar struct {
	// Run: plugin command (sh -c). The event is passed as JSON on stdin;
	// MAILSYNC_EVENT_LINE (qkal quick-add syntax), MAILSYNC_ACCOUNT and
	// MAILSYNC_CONFIG are set. A leading "mailsync " runs this binary.
	// Default "mailsync plugin event" (qkal's add screen in a kitty window);
	// "here" asks in a box in mailsync tui (the default without kitty).
	Run string `toml:"run" yaml:"run"`
}

type Summary struct {
	// Provider: "gemini" (default) or "openai" (OpenAI-compatible local/remote).
	// Auto-detected when Endpoint is set.
	Provider string `toml:"provider" yaml:"provider"`
	// Endpoint: API base URL; default https://generativelanguage.googleapis.com/v1beta
	// (Gemini). For OpenAI-compatible local servers: http://localhost:1337/v1 (Osaurus)
	// or http://localhost:11434/v1 (Ollama).
	Endpoint string `toml:"endpoint" yaml:"endpoint"`
	// Model id; default: gemini-3.5-flash-lite for Gemini, or the first model the
	// OpenAI-compatible endpoint lists.
	Model string `toml:"model" yaml:"model"`
	// APIKey: bearer token or Gemini API key (supports $ENV_VAR expansion).
	APIKey string `toml:"api_key" yaml:"api_key"`
	// APIKeyCmd prints the API key; "" = none (or GEMINI_API_KEY for Gemini).
	APIKeyCmd string `toml:"api_key_cmd" yaml:"api_key_cmd"`
	// Language of the summaries; default English.
	Language string `toml:"language" yaml:"language"`
	// Max: at most this many mails are summed up at once; default 40.
	Max int `toml:"max" yaml:"max"`
	// Parallel: how many mails the daemon sends the model at once; default
	// 1. Osaurus answers one at a time, so more does not help there; with
	// Ollama (OLLAMA_NUM_PARALLEL=4) set 4 to sum up a burst of mail faster.
	Parallel int `toml:"parallel" yaml:"parallel"`
	// Reasoning: sent to the model as reasoning_effort when set. "none"
	// keeps a thinking model (qwen3:8b on Ollama) from thinking first,
	// which is slow and can use up the answer.
	Reasoning string `toml:"reasoning" yaml:"reasoning"`
	// Fallback: a second endpoint used while Endpoint does not answer (a PC
	// that is off, asleep or gaming), e.g. Osaurus on this Mac. Its
	// summaries are kept apart (by model), so they are not asked again.
	Fallback SummaryEndpoint `toml:"fallback" yaml:"fallback"`
	// Fallbacks: more endpoints, tried in order after Fallback (e.g. the
	// PC's CPU-only model while a game has the GPU, then the Mac).
	Fallbacks []SummaryEndpoint `toml:"fallbacks" yaml:"fallbacks"`
	// Auto: the daemon sums up new unread INBOX mail after each sync, so
	// S opens with the lines ready; default true. It does nothing while
	// the endpoint is not running.
	Auto *bool `toml:"auto" yaml:"auto"`
	// Pane: mailsync tui opens with the summary pane shown (S hides it);
	// default true.
	Pane *bool `toml:"pane" yaml:"pane"`
	// History: keep what you do with each mail (archive, todo, reply...)
	// and what was suggested, in actions.jsonl on this machine, for
	// smarter suggestions; default true.
	History *bool `toml:"history" yaml:"history"`
}

// HistoryOn reports whether what is done with mail in mailsync tui is
// kept (actions.jsonl next to the index), to learn suggestions from.
func (s Summary) HistoryOn() bool { return s.History == nil || *s.History }

// PaneOn reports whether mailsync tui shows the summary from the start.
func (s Summary) PaneOn() bool { return s.Pane == nil || *s.Pane }

// AutoOn reports whether the daemon sums up new mail as it comes.
func (s Summary) AutoOn() bool { return s.Auto == nil || *s.Auto }

// Mail configures the mailsync tui mail reader.
type Mail struct {
	// RemoteImages: HTML mail loads remote images and styles when rendered
	// (senders can see when you open their mail). Off by default; the I key
	// switches it per mail.
	RemoteImages bool `toml:"remote_images" yaml:"remote_images"`
	// Name: your name in the From of mail you write.
	Name string `toml:"name" yaml:"name"`
	// Editor for writing mail (default: $VISUAL, $EDITOR, nvim, vi).
	Editor string `toml:"editor" yaml:"editor"`
}

// Todoist: mail made a todo in mailsync tui becomes a Todoist task (the
// model's line, sender, subject, date; a due date when the line names
// one), and a task completed in Todoist completes the mail (unstarred,
// archived). The task text goes to Todoist.
type Todoist struct {
	Enabled bool `toml:"enabled" yaml:"enabled"`
	// TokenCmd prints the API token; default: the keychain item
	// todoist:token, else the todoist CLI's ~/.config/todoist/config.json.
	TokenCmd string `toml:"token_cmd" yaml:"token_cmd"`
	// Poll: how often the daemon looks for tasks completed in Todoist;
	// default 5m.
	Poll Duration `toml:"poll" yaml:"poll"`
	API  string   `toml:"api" yaml:"api"` // tests
}
