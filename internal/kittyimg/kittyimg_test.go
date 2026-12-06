package kittyimg

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestRow(t *testing.T) {
	r := Row(0x010203, 1, 4)
	if !strings.HasPrefix(r, "\x1b[38;2;1;2;3m\U0010EEEE̍̅\U0010EEEE") || !strings.HasSuffix(r, "\x1b[39m") {
		t.Fatalf("row %q", r)
	}
	if w := ansi.StringWidth(r); w != 4 {
		t.Fatalf("width %d, want 4 (the TUI must lay it out as 4 cells)", w)
	}
	if Row(1, MaxRows, 4) != "" {
		t.Fatal("row past the table")
	}
	if tx := Transmit(7, "/tmp/x", 3, 2); !strings.Contains(tx, "i=7,c=3,r=2;L3RtcC94") {
		t.Fatalf("transmit %q", tx)
	}
}
