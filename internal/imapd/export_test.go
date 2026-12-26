package imapd

import "time"

// SetStartWait changes startWait for a test; call the result to undo it.
func SetStartWait(d time.Duration) (undo func()) {
	old := startWait
	startWait = d
	return func() { startWait = old }
}
