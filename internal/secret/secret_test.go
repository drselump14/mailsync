package secret

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func TestLookupCmdQuoting(t *testing.T) {
	c := LookupCmd("oauth:it's:client_id", false)
	if !strings.Contains(c, `'oauth:it'\''s:client_id'`) {
		t.Fatal(c)
	}
	if !strings.HasSuffix(LookupCmd("k", true), "2>/dev/null || true") {
		t.Fatal("optional suffix")
	}
}

// Real keychain round trip (macOS), using a throwaway key.
func TestKeychainRoundTrip(t *testing.T) {
	if runtime.GOOS != "darwin" || testing.Short() {
		t.Skip("macOS keychain only")
	}
	key := "test:mailsync-unit-" + t.Name()
	defer Delete(key)
	if err := Set(key, "mailsync unit test", "s3cr3t with spaces & 'quotes'"); err != nil {
		t.Fatal(err)
	}
	if v, err := Get(key); err != nil || v != "s3cr3t with spaces & 'quotes'" {
		t.Fatalf("get: %q %v", v, err)
	}
	out, err := exec.Command("sh", "-c", LookupCmd(key, false)).Output()
	if err != nil || strings.TrimSpace(string(out)) != "s3cr3t with spaces & 'quotes'" {
		t.Fatalf("lookup cmd: %q %v", out, err)
	}
	if err := Delete(key); err != nil {
		t.Fatal(err)
	}
	if _, err := Get(key); err != ErrNotFound {
		t.Fatalf("after delete: %v", err)
	}
	if out, err := exec.Command("sh", "-c", LookupCmd(key, true)).Output(); err != nil || len(out) != 0 {
		t.Fatalf("optional lookup of missing key: %q %v", out, err)
	}
}
