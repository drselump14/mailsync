package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drselump14/mailsync/internal/secret"
)

func TestWantFolder(t *testing.T) {
	a := Account{Include: []string{"INBOX", "[Gmail]/Starred", "Archive*"}, Exclude: []string{"[Gmail]/Trash", "Archive/old*"}}
	for name, want := range map[string]bool{
		"INBOX": true, "[Gmail]/Starred": true, "Archive/2026": true,
		"Archive/old-2010": false, "[Gmail]/Trash": false, "Spam": false, "G": false,
	} {
		if got := a.WantFolder(name); got != want {
			t.Errorf("WantFolder(%q)=%v want %v", name, got, want)
		}
	}
}

func write(t *testing.T, name, body string) string {
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const yamlCfg = `
general:
  maildir_root: /tmp/mail
  state_dir: /tmp/state
notmuch:
  enabled: true
  debounce: 3s
postsync:
  notify: false
  notify_max_age: 0s
  commands: ["echo hi"]
account:
  - name: gmail
    host: imap.gmail.com
    user: me@example.com
    interval: 2m
    idle: [INBOX]
    push_flags: true
    folders_exclude: ["[Gmail]/Trash", "Notes"]
    nametrans:
      "[Gmail]/All Mail": archive
  - name: other
    host: imap.example.com
    user: u
    auth: password
    password_cmd: echo pw
`

func TestLoadYAML(t *testing.T) {
	c, err := Load(write(t, "config.yaml", yamlCfg))
	if err != nil {
		t.Fatal(err)
	}
	g, _ := c.Account("gmail")
	if g.Interval.Duration != 2*time.Minute || !g.PushFlags || g.NameTrans["[Gmail]/All Mail"] != "archive" ||
		g.Exclude[0] != "[Gmail]/Trash" || g.ArchiveFolder != "[Gmail]/All Mail" || !g.Gmail() {
		t.Fatalf("gmail account: %+v", g)
	}
	if !c.Notmuch.Enabled || c.Notmuch.Debounce.Duration != 3*time.Second {
		t.Fatalf("notmuch: %+v", c.Notmuch)
	}
	if c.Postsync.NotifyEnabled() || c.Postsync.NotifyMaxAge.Duration != 0 || c.Postsync.Commands[0] != "echo hi" {
		t.Fatalf("postsync: %+v", c.Postsync)
	}
	o, _ := c.Account("other")
	if o.Auth != "password" || o.ArchiveFolder != "Archive" || o.Port != 993 {
		t.Fatalf("other: %+v", o)
	}
}

func TestLoadRejectsMistakes(t *testing.T) {
	for name, body := range map[string]string{
		"typo key":         strings.Replace(yamlCfg, "push_flags:", "push_flag:", 1),
		"unquoted [Gmail]": strings.Replace(yamlCfg, `["[Gmail]/Trash", "Notes"]`, "\n      - [Gmail]/Trash", 1),
		"bad duration":     strings.Replace(yamlCfg, "interval: 2m", "interval: soon", 1),
	} {
		if _, err := Load(write(t, "config.yaml", body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	toml := "[general]\nmaildir_root = \"/tmp/m\"\n[[account]]\nname = \"a\"\nhost = \"h\"\nuser = \"u\"\npush_flag = true\n"
	if _, err := Load(write(t, "config.toml", toml)); err == nil || !strings.Contains(err.Error(), "unknown key") {
		t.Errorf("toml typo: %v", err)
	}
	if c, err := Load(write(t, "config.toml", strings.Replace(toml, "push_flag", "push_flags", 1))); err != nil || !c.Accounts[0].PushFlags {
		t.Errorf("toml: %v", err)
	}
}

func TestDefaultPathPrefersYAML(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	os.MkdirAll(filepath.Join(dir, "mailsync"), 0o700)
	if p := DefaultPath(); filepath.Base(p) != "config.yaml" {
		t.Fatal(p)
	}
	os.WriteFile(filepath.Join(dir, "mailsync", "config.toml"), nil, 0o600)
	if p := DefaultPath(); filepath.Base(p) != "config.toml" {
		t.Fatal(p)
	}
	os.WriteFile(filepath.Join(dir, "mailsync", "config.yaml"), nil, 0o600)
	if p := DefaultPath(); filepath.Base(p) != "config.yaml" {
		t.Fatal(p)
	}
}

func TestInlineOAuth(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	y := yamlCfg + `
oauth:
  encryption:
    tag: GPG
    contents: ABCD1234
  services:
    google:
      client_id: cid
      client_secret_cmd: echo sec
`
	c, err := Load(write(t, "config.yaml", y))
	if err != nil {
		t.Fatal(err)
	}
	env, err := c.General.OAuthEnv()
	if err != nil {
		t.Fatal(err)
	}
	s, err := env.Service("google")
	if err != nil || s.ClientID != "cid" || s.ClientSecret != "sec" || s.TokenEndpoint == "" || !env.Config.Encryption.GPG() {
		t.Fatalf("%v %+v", err, s)
	}
	tm := "[general]\nmaildir_root=\"/tmp/m\"\n[oauth.encryption]\ntag=\"KEYRING\"\n[oauth.services.microsoft]\nclient_id=\"mid\"\ntenant=\"contoso\"\n"
	c2, err := Load(write(t, "config.toml", tm))
	if err != nil {
		t.Fatal(err)
	}
	env2, err := c2.General.OAuthEnv()
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := env2.Service("microsoft"); s.ClientID != "mid" || !strings.Contains(s.TokenEndpoint, "/contoso/") {
		t.Fatalf("toml oauth: %+v", s)
	}
	bad := yamlCfg + "\noauth:\n  encryption:\n    tag: GPG\n"
	c3, _ := Load(write(t, "config.yaml", bad))
	if _, err := c3.General.OAuthEnv(); err == nil || !strings.Contains(err.Error(), "key id") {
		t.Fatalf("missing gpg key: %v", err)
	}
}

func TestKeychainDefaults(t *testing.T) {
	y := `
account:
  - name: ic
    host: imap.example.com
    user: u
    auth: password
oauth:
  encryption: {tag: KEYRING}
  services:
    google: {}
    microsoft: {client_id: inline-id}
`
	c, err := Load(write(t, "config.yaml", y))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := c.Account("ic")
	if a.PasswordCmd != secret.LookupCmd("account:ic", false) {
		t.Fatalf("password_cmd = %q", a.PasswordCmd)
	}
	g := c.OAuth.Services["google"]
	if g.ClientIDCmd != secret.LookupCmd("oauth:google:client_id", false) ||
		g.ClientSecretCmd != secret.LookupCmd("oauth:google:client_secret", true) {
		t.Fatalf("google: %+v", g)
	}
	m := c.OAuth.Services["microsoft"]
	if m.ClientID != "inline-id" || m.ClientIDCmd != "" {
		t.Fatalf("inline value must win: %+v", m)
	}
}

func TestDurationDays(t *testing.T) {
	var d Duration
	if err := d.UnmarshalText([]byte("365d")); err != nil || d.Duration != 365*24*time.Hour {
		t.Fatalf("365d = %v %v", d.Duration, err)
	}
	if err := d.UnmarshalText([]byte("90m")); err != nil || d.Duration != 90*time.Minute {
		t.Fatalf("90m = %v %v", d.Duration, err)
	}
	if err := d.UnmarshalText([]byte("xd")); err == nil {
		t.Fatal("xd accepted")
	}
}
