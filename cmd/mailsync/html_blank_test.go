package main

import (
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drselump14/mailsync/internal/config"
)

// fakeRenderer is a mailsync-html that always outputs img.
func fakeRenderer(t *testing.T, img image.Image) string {
	t.Helper()
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "out.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	f.Close()
	bin := filepath.Join(dir, "mailsync-html")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat >/dev/null\ncat '"+f.Name()+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestBlankRenderShowsText(t *testing.T) {
	t.Setenv("MAILSYNC_NO_IMAGES", "1")
	white := image.NewGray(image.Rect(0, 0, 200, 4))
	for i := range white.Pix {
		white.Pix[i] = 255
	}
	drawn := image.NewGray(image.Rect(0, 0, 200, 40))
	for x := range 10 {
		drawn.SetGray(x, 5, color.Gray{Y: uint8(20 * x)})
	}

	root := t.TempDir()
	cfg := &config.Config{General: config.General{StateDir: root}, Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: "."}}}
	writeRaw(t, filepath.Join(root, "w", "INBOX"), "new", "1,U=1", "Message-ID: <a@x>\nFrom: A <a@corp.jp>\nSubject: Hi\nDate: Tue, 01 Dec 2026 10:00:00 +0900\nMIME-Version: 1.0\nContent-Type: multipart/alternative; boundary=b\n\n--b\nContent-Type: text/plain\n\nplain words\n--b\nContent-Type: text/html\n\n<p>html words</p>\n--b--\n")

	for _, tc := range []struct {
		name  string
		img   image.Image
		empty bool
	}{{"blank", white, true}, {"drawn", drawn, false}} {
		m := newMailModel(cfg)
		m.renderer, m.rich, m.cellW, m.cellH = fakeRenderer(t, tc.img), true, 10, 20
		m.width, m.height = 140, 30
		m.reload()
		cmd := m.renderCmd()
		if cmd == nil {
			t.Fatal("nothing to render")
		}
		msg := cmd().(mailRender)
		if errors.Is(msg.err, errBlankRender) != tc.empty {
			t.Fatalf("%s: err %v", tc.name, msg.err)
		}
		m.update(msg)
		v := m.View()
		if strings.Contains(v, "plain words") != tc.empty || strings.Contains(v, "came out empty") != tc.empty {
			t.Fatalf("%s:\n%s", tc.name, v)
		}
		if msg.file != "" {
			os.Remove(msg.file)
		}
	}
}
