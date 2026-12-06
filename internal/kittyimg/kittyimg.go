// Package kittyimg shows images inside a text UI with the kitty graphics
// protocol's Unicode placeholders: the image is sent once, then drawn by
// printing placeholder characters, which a TUI can lay out, clip and
// scroll like text.
package kittyimg

import (
	"encoding/base64"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// MaxRows is the tallest image (in cells) placeholders can address.
const MaxRows = len(diacritics)

const placeholder = '\U0010EEEE'

// Supported reports whether the terminal is kitty, reached directly (tmux
// would need passthrough).
func Supported() bool {
	return os.Getenv("KITTY_WINDOW_ID") != "" && os.Getenv("TMUX") == "" &&
		os.Getenv("MAILSYNC_NO_IMAGES") == ""
}

// CellSize is the size of one terminal cell in pixels, or 0, 0 if unknown.
func CellSize() (w, h int) {
	ws, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 || ws.Row == 0 || ws.Xpixel == 0 || ws.Ypixel == 0 {
		return 0, 0
	}
	return int(ws.Xpixel) / int(ws.Col), int(ws.Ypixel) / int(ws.Row)
}

func apc(s string) string { return "\x1b_G" + s + "\x1b\\" }

// Transmit loads the PNG at path as image id, with a virtual placement of
// cols×rows cells. kitty reads the file and deletes it afterwards (t=t:
// its name must contain "tty-graphics-protocol").
func Transmit(id uint32, path string, cols, rows int) string {
	return apc(fmt.Sprintf("a=T,U=1,q=2,f=100,t=t,i=%d,c=%d,r=%d;%s", id, cols, rows,
		base64.StdEncoding.EncodeToString([]byte(path))))
}

// Delete frees image id in the terminal.
func Delete(id uint32) string { return apc(fmt.Sprintf("a=d,d=I,q=2,i=%d", id)) }

// Row is placeholder row r (cols cells wide) of image id. The id lives in
// the foreground colour, so ids must fit in 24 bits.
func Row(id uint32, r, cols int) string {
	if r < 0 || r >= MaxRows || cols <= 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\x1b[38;2;%d;%d;%dm", id>>16&0xff, id>>8&0xff, id&0xff)
	b.WriteRune(placeholder)
	b.WriteRune(diacritics[r])
	b.WriteRune(diacritics[0])
	for c := 1; c < min(cols, MaxRows); c++ { // inherits row, column+1
		b.WriteRune(placeholder)
	}
	b.WriteString("\x1b[39m")
	return b.String()
}
