package oauth

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// ErrNotFound: no stored record for the email.
var ErrNotFound = errors.New("no authorization record")

// Store keeps one JSON record per email.
type Store interface {
	Get(email string) (string, error) // ErrNotFound if missing
	Put(email, data string) error
	Describe(email string) string
}

// GPGStore: <dir>/<email>.oama encrypted to KeyID (same as oama).
type GPGStore struct {
	Dir   string
	KeyID string
}

func (g *GPGStore) path(email string) string { return filepath.Join(g.Dir, email+".oama") }

func (g *GPGStore) Get(email string) (string, error) {
	p := g.path(email)
	if _, err := os.Stat(p); os.IsNotExist(err) {
		return "", ErrNotFound
	}
	var out, stderr bytes.Buffer
	cmd := exec.Command("gpg", "--quiet", "--decrypt", p)
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("gpg decrypt of %s failed: %v: %s", p, err, strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

func (g *GPGStore) Put(email, data string) error {
	p := g.path(email)
	tmp := p + ".tmp"
	var stderr bytes.Buffer
	cmd := exec.Command("gpg", "--batch", "--yes", "--quiet", "--encrypt", "--recipient", g.KeyID, "-o", tmp)
	cmd.Stdin, cmd.Stderr = strings.NewReader(data), &stderr
	if err := cmd.Run(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("gpg encryption failed: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return os.Rename(tmp, p)
}

func (g *GPGStore) Describe(email string) string { return "saved in " + g.path(email) + " encrypted" }

// KeyringStore: macOS login keychain (`security`) or libsecret (`secret-tool`),
// service "oama", account <email> (same items as oama).
type KeyringStore struct{}

const keyringAttr = "oama"

func dbusEnv() []string {
	env := os.Environ()
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		env = append(env, fmt.Sprintf("DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/%d/bus", os.Getuid()))
	}
	return env
}

func (KeyringStore) Get(email string) (string, error) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("security", "find-generic-password", "-s", keyringAttr, "-a", email, "-w")
	case "linux":
		cmd = exec.Command("secret-tool", "lookup", keyringAttr, email)
		cmd.Env = dbusEnv()
	default:
		return "", fmt.Errorf("keyring not supported on %s", runtime.GOOS)
	}
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	s := strings.TrimSpace(out.String())
	if err == nil && s != "" {
		return s, nil
	}
	// macOS: exit 44 = errSecItemNotFound; secret-tool: exit 1 with no output.
	var ee *exec.ExitError
	if (errors.As(err, &ee) && ee.ExitCode() == 44) || strings.Contains(stderr.String(), "could not be found") ||
		strings.TrimSpace(stderr.String()) == "" {
		return "", ErrNotFound
	}
	return "", fmt.Errorf("keyring lookup failed: %s", strings.TrimSpace(stderr.String()))
}

func (KeyringStore) Put(email, data string) error {
	label := "oama - " + email
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		// `security` takes the secret only as an argument (same as oama).
		cmd = exec.Command("security", "add-generic-password", "-l", label, "-a", email, "-s", keyringAttr,
			"-T", "/usr/bin/security", "-U", "-w", data)
	case "linux":
		cmd = exec.Command("secret-tool", "store", "--label", label, keyringAttr, email)
		cmd.Env = dbusEnv()
		cmd.Stdin = strings.NewReader(data)
	default:
		return fmt.Errorf("keyring not supported on %s", runtime.GOOS)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("storing secret failed: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (KeyringStore) Describe(string) string { return "stored in the keyring of your password manager" }
