// Package secret stores mailsync secrets (IMAP passwords, OAuth client
// id/secret) in the OS keychain: macOS `security` (generic password,
// service "mailsync") or libsecret `secret-tool` on Linux.
//
// Keys: "account:<name>" for IMAP passwords, "oauth:<service>:<field>"
// for OAuth client settings.
package secret

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

const Service = "mailsync"

var ErrNotFound = errors.New("secret not found")

func AccountKey(name string) string         { return "account:" + name }
func OAuthKey(service, field string) string { return "oauth:" + service + ":" + field }

// Backend is the storage; replaced in tests.
type Backend interface {
	Get(key string) (string, error)
	Set(key, label, value string) error
	Delete(key string) error
}

var Default Backend = osBackend{}

func Get(key string) (string, error)     { return Default.Get(key) }
func Set(key, label, value string) error { return Default.Set(key, label, value) }
func Delete(key string) error            { return Default.Delete(key) }

// LookupCmd returns a shell command printing the secret, for config fields
// like password_cmd / client_secret_cmd. With optional=true a missing item
// yields empty output instead of an error.
func LookupCmd(key string, optional bool) string {
	q := "'" + strings.ReplaceAll(key, "'", `'\''`) + "'"
	var cmd string
	if runtime.GOOS == "darwin" {
		cmd = "security find-generic-password -s " + Service + " -a " + q + " -w"
	} else {
		cmd = "secret-tool lookup service " + Service + " account " + q
	}
	if optional {
		return cmd + " 2>/dev/null || true"
	}
	return cmd
}

type osBackend struct{}

func run(stdin string, name string, args ...string) (string, string, int, error) {
	cmd := exec.Command(name, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code, err = ee.ExitCode(), nil
	}
	return strings.TrimRight(out.String(), "\n"), strings.TrimSpace(errb.String()), code, err
}

func (osBackend) Get(key string) (string, error) {
	var (
		out, errs string
		code      int
		err       error
	)
	switch runtime.GOOS {
	case "darwin":
		out, errs, code, err = run("", "security", "find-generic-password", "-s", Service, "-a", key, "-w")
		if code == 44 {
			return "", ErrNotFound
		}
	case "linux":
		out, errs, code, err = run("", "secret-tool", "lookup", "service", Service, "account", key)
		if code == 1 && out == "" {
			return "", ErrNotFound
		}
	default:
		return "", fmt.Errorf("keychain not supported on %s", runtime.GOOS)
	}
	if err != nil || code != 0 {
		return "", fmt.Errorf("keychain lookup %s: %v %s", key, err, errs)
	}
	return out, nil
}

func (osBackend) Set(key, label, value string) error {
	var (
		errs string
		code int
		err  error
	)
	switch runtime.GOOS {
	case "darwin":
		// `security` only takes the secret as an argument (as oama does).
		_, errs, code, err = run("", "security", "add-generic-password", "-U", "-s", Service, "-a", key, "-l", label, "-w", value)
	case "linux":
		_, errs, code, err = run(value, "secret-tool", "store", "--label", label, "service", Service, "account", key)
	default:
		return fmt.Errorf("keychain not supported on %s", runtime.GOOS)
	}
	if err != nil || code != 0 {
		return fmt.Errorf("keychain store %s: %v %s", key, err, errs)
	}
	return nil
}

func (osBackend) Delete(key string) error {
	var (
		errs string
		code int
		err  error
	)
	switch runtime.GOOS {
	case "darwin":
		_, errs, code, err = run("", "security", "delete-generic-password", "-s", Service, "-a", key)
		if code == 44 {
			return ErrNotFound
		}
	case "linux":
		_, errs, code, err = run("", "secret-tool", "clear", "service", Service, "account", key)
	default:
		return fmt.Errorf("keychain not supported on %s", runtime.GOOS)
	}
	if err != nil || code != 0 {
		return fmt.Errorf("keychain delete %s: %v %s", key, err, errs)
	}
	return nil
}

// Exists reports whether a secret is stored (without returning it).
func Exists(key string) bool {
	_, err := Get(key)
	return err == nil
}
