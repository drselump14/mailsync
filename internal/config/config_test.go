package config

import "testing"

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
