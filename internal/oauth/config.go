// Package oauth is a Go port of oama-rs (github.com/drselump14/oama-rs), itself
// a Rust port of oama (github.com/pdobsan/oama) by Peter Dobsan, BSD-3-Clause
// (see LICENSE in this directory).
//
// It manages OAuth2 credentials for IMAP/SMTP: browser (auth code + PKCE) and
// device-code authorization, automatic renewal, and storage in gpg-encrypted
// files or the OS keyring. Config file, storage layout and record format are
// identical to oama's, so oama and mailsync can share credentials.
package oauth

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

const DefaultConfig = "~/.config/oama/config.yaml"

type HTTPMethod string

const (
	POST HTTPMethod = "POST"
	GET  HTTPMethod = "GET"
)

type ParamsMode string

const (
	RequestBody     ParamsMode = "RequestBody"
	RequestBodyForm ParamsMode = "RequestBodyForm"
	QueryString     ParamsMode = "QueryString"
)

// Encryption: {tag: GPG, contents: KEYID} or {tag: KEYRING}.
type Encryption struct {
	Tag      string `yaml:"tag" toml:"tag"`
	Contents string `yaml:"contents,omitempty" toml:"contents,omitempty"`
}

func (e Encryption) GPG() bool { return strings.EqualFold(e.Tag, "GPG") }

type Service struct {
	AuthEndpoint    string     `yaml:"auth_endpoint,omitempty" toml:"auth_endpoint,omitempty"`
	AuthHTTPMethod  HTTPMethod `yaml:"auth_http_method,omitempty" toml:"auth_http_method,omitempty"`
	AuthParamsMode  ParamsMode `yaml:"auth_params_mode,omitempty" toml:"auth_params_mode,omitempty"`
	TokenEndpoint   string     `yaml:"token_endpoint,omitempty" toml:"token_endpoint,omitempty"`
	TokenHTTPMethod HTTPMethod `yaml:"token_http_method,omitempty" toml:"token_http_method,omitempty"`
	TokenParamsMode ParamsMode `yaml:"token_params_mode,omitempty" toml:"token_params_mode,omitempty"`
	AuthScope       string     `yaml:"auth_scope,omitempty" toml:"auth_scope,omitempty"`
	RedirectURI     string     `yaml:"redirect_uri,omitempty" toml:"redirect_uri,omitempty"`
	Tenant          string     `yaml:"tenant,omitempty" toml:"tenant,omitempty"`
	AccessType      string     `yaml:"access_type,omitempty" toml:"access_type,omitempty"`
	Prompt          string     `yaml:"prompt,omitempty" toml:"prompt,omitempty"`
	ClientID        string     `yaml:"client_id,omitempty" toml:"client_id,omitempty"`
	ClientIDCmd     string     `yaml:"client_id_cmd,omitempty" toml:"client_id_cmd,omitempty"`
	ClientSecret    string     `yaml:"client_secret,omitempty" toml:"client_secret,omitempty"`
	ClientSecretCmd string     `yaml:"client_secret_cmd,omitempty" toml:"client_secret_cmd,omitempty"`
}

func defaults() Service {
	return Service{AuthHTTPMethod: POST, AuthParamsMode: QueryString, TokenHTTPMethod: POST, TokenParamsMode: RequestBody}
}

func builtin(name string) (Service, bool) {
	s := defaults()
	switch name {
	case "google":
		s.AuthEndpoint = "https://accounts.google.com/o/oauth2/auth"
		s.TokenEndpoint = "https://accounts.google.com/o/oauth2/token"
		s.AuthScope = "https://mail.google.com/"
		s.AccessType = "offline"
		s.Prompt = "consent"
		return s, true
	case "microsoft":
		s.AuthEndpoint = "https://login.microsoftonline.com/common/oauth2/v2.0/devicecode"
		s.AuthHTTPMethod = GET
		s.TokenParamsMode = RequestBodyForm
		s.TokenEndpoint = "https://login.microsoftonline.com/common/oauth2/v2.0/token"
		s.AuthScope = "https://outlook.office.com/IMAP.AccessAsUser.All " +
			"https://outlook.office.com/POP.AccessAsUser.All " +
			"https://outlook.office.com/SMTP.Send offline_access"
		s.Tenant = "common"
		return s, true
	}
	return s, false
}

// merge: config values win; client id/secret come only from config.
func merge(def, c Service) Service {
	or := func(a, b string) string {
		if a != "" {
			return a
		}
		return b
	}
	return Service{
		AuthEndpoint:    or(c.AuthEndpoint, def.AuthEndpoint),
		AuthHTTPMethod:  HTTPMethod(or(string(c.AuthHTTPMethod), string(def.AuthHTTPMethod))),
		AuthParamsMode:  ParamsMode(or(string(c.AuthParamsMode), string(def.AuthParamsMode))),
		TokenEndpoint:   or(c.TokenEndpoint, def.TokenEndpoint),
		TokenHTTPMethod: HTTPMethod(or(string(c.TokenHTTPMethod), string(def.TokenHTTPMethod))),
		TokenParamsMode: ParamsMode(or(string(c.TokenParamsMode), string(def.TokenParamsMode))),
		AuthScope:       or(c.AuthScope, def.AuthScope),
		RedirectURI:     or(c.RedirectURI, def.RedirectURI),
		Tenant:          or(c.Tenant, def.Tenant),
		AccessType:      or(c.AccessType, def.AccessType),
		Prompt:          or(c.Prompt, def.Prompt),
		ClientID:        c.ClientID,
		ClientIDCmd:     c.ClientIDCmd,
		ClientSecret:    c.ClientSecret,
		ClientSecretCmd: c.ClientSecretCmd,
	}
}

type Configuration struct {
	Encryption Encryption         `yaml:"encryption" toml:"encryption"`
	Services   map[string]Service `yaml:"services" toml:"services"`
}

// Env is a loaded oama environment.
type Env struct {
	StateDir   string
	ConfigFile string
	Config     Configuration
	Services   map[string]Service // merged with builtins; *_cmd not yet run
	Store      Store
}

func home() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

func xdgDir(v, fallback string) string {
	if p := os.Getenv(v); filepath.IsAbs(p) {
		return filepath.Join(p, "oama")
	}
	return filepath.Join(home(), fallback, "oama")
}

func expandTilde(p string) string {
	if p == "~" {
		return home()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home(), p[2:])
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// Load reads the oama config ("" or DefaultConfig = XDG default location).
func Load(configArg string) (*Env, error) {
	cfgFile := filepath.Join(xdgDir("XDG_CONFIG_HOME", ".config"), "config.yaml")
	if configArg != "" && configArg != DefaultConfig {
		cfgFile = expandTilde(configArg)
	}
	b, err := os.ReadFile(cfgFile)
	if err != nil {
		return nil, fmt.Errorf("can't read oama configuration file %s (create one with `mailsync oauth template`): %w", cfgFile, err)
	}
	var c Configuration
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("invalid oama configuration file %s: %w", cfgFile, err)
	}
	return New(c, cfgFile)
}

// New builds an environment from an in-memory configuration (e.g. the
// `oauth:` section of mailsync's own config). source names it in messages.
// Token storage is the same as oama's.
func New(c Configuration, source string) (*Env, error) {
	stateDir := xdgDir("XDG_STATE_HOME", ".local/state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, fmt.Errorf("can't create state dir %s: %w", stateDir, err)
	}
	if c.Encryption.Tag == "" {
		return nil, fmt.Errorf("%s: oauth encryption.tag must be GPG or KEYRING", source)
	}
	if c.Encryption.GPG() && c.Encryption.Contents == "" {
		return nil, fmt.Errorf("%s: GPG encryption needs contents: <key id>", source)
	}
	cfgFile := source
	env := &Env{StateDir: stateDir, ConfigFile: cfgFile, Config: c, Services: map[string]Service{}}
	for name, sc := range c.Services {
		def, ok := builtin(name)
		if !ok {
			def = defaults()
		}
		s := merge(def, sc)
		if name == "microsoft" && s.Tenant != "" {
			s.AuthEndpoint = strings.Replace(s.AuthEndpoint, "/common/", "/"+s.Tenant+"/", 1)
			s.TokenEndpoint = strings.Replace(s.TokenEndpoint, "/common/", "/"+s.Tenant+"/", 1)
		}
		env.Services[name] = s
	}
	if c.Encryption.GPG() {
		env.Store = &GPGStore{Dir: stateDir, KeyID: c.Encryption.Contents}
	} else {
		env.Store = KeyringStore{}
	}
	return env, nil
}

// Service returns a configured service with client_*_cmd resolved. Only the
// requested service's commands run.
func (e *Env) Service(name string) (Service, error) {
	s, ok := e.Services[name]
	if !ok {
		return s, fmt.Errorf("no service named %q is configured in %s", name, e.ConfigFile)
	}
	if err := resolveCmds(&s); err != nil {
		return s, err
	}
	return s, nil
}

func resolveCmds(s *Service) error {
	if s.ClientIDCmd != "" {
		v, err := runCmd(s.ClientIDCmd)
		if err != nil {
			return err
		}
		s.ClientID, s.ClientIDCmd = v, ""
	}
	if s.ClientSecretCmd != "" {
		v, err := runCmd(s.ClientSecretCmd)
		if err != nil {
			return err
		}
		s.ClientSecret, s.ClientSecretCmd = v, ""
	}
	return nil
}

func runCmd(cmd string) (string, error) {
	c := exec.Command("/bin/sh", "-c", cmd)
	c.Stdin = os.Stdin
	var stderr strings.Builder
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		return "", fmt.Errorf("failed to execute shell command: %s\n%s", cmd, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// Printenv renders the environment (secrets from *_cmd resolved) as YAML.
func (e *Env) Printenv() (string, error) {
	svc := map[string]Service{}
	names := make([]string, 0, len(e.Services))
	for n := range e.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		s, err := e.Service(n)
		if err != nil {
			return "", err
		}
		svc[n] = s
	}
	out, err := yaml.Marshal(map[string]any{
		"state_dir": e.StateDir, "config_file": e.ConfigFile,
		"encryption": e.Config.Encryption, "services": svc,
	})
	return "###  Runtime environment (mailsync oauth)  ###\n" + string(out) + "######\n", err
}

const Template = `## oama-compatible configuration (used by mailsync's built-in OAuth and by oama)
## This is a YAML configuration file, indentation matters.

## Possible options for keeping refresh and access tokens:
## GPG - in a gpg encrypted file $XDG_STATE_HOME/oama/<email-address>.oama
##       (XDG_STATE_HOME defaults to ~/.local/state)
## KEYRING - in the keyring of a password manager with Secret Service API
##           (macOS: login keychain via ` + "`security`" + `)
##
## Choose exactly one.

encryption:
    tag: KEYRING

# encryption:
#   tag: GPG
#   contents: your-KEY-ID

## Builtin service providers: google, microsoft
## Required fields: client_id, client_secret
services:
  google:
    client_id: application-CLIENT-ID
    client_secret: application-CLIENT-SECRET
  ## or from a password manager (the _cmd variants take priority):
  # client_id_cmd: |
  #   pass email/my-app | head -1
  # client_secret_cmd: |
  #   pass email/my-app | head -2 | tail -1

  microsoft:
     client_id: application-CLIENT-ID
  ## client_secret is not needed for device code flow
  #  tenant: common

  ## User configured providers
  ## Required: client_id, client_secret, auth_endpoint, auth_scope, token_endpoint
  # yahoo:
  #   client_id: application-CLIENT-ID
  #   client_secret: application-CLIENT_SECRET
  #   auth_endpoint: EDIT-ME!
  #   auth_scope: EDIT-ME!
  #   token_endpoint: EDIT-ME!
`
