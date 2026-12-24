package main

import (
	"testing"

	"github.com/drselump14/mailsync/internal/rules"
)

func TestOTPNote(t *testing.T) {
	m := rules.Msg{Account: "work", From: "Example", Addr: "no-reply@example.com", Subject: "Verify Your Account", OTP: "482913"}
	n := otpNote(m, true)
	if n.Title != "482913 · Example" || n.Subtitle != "Verify Your Account" || n.Message != "work · copied to clipboard" || !n.Sticky {
		t.Errorf("got %+v", n)
	}
	m.From = ""
	if n := otpNote(m, false); n.Title != "482913 · no-reply@example.com" || n.Message != "work" {
		t.Errorf("no name, not copied: got %+v", n)
	}
}
