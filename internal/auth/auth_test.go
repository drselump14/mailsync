package auth

import (
	"errors"
	"fmt"
	"testing"

	"github.com/drselump14/mailsync/internal/oauth"
)

func TestNeedsAuthorize(t *testing.T) {
	revoked := fmt.Errorf("%w: %v (renew: %w)", ErrAuth, errors.New("AUTHENTICATIONFAILED"),
		&oauth.OAuthError{Code: "invalid_grant", Desc: "Token has been expired or revoked."})
	missing := fmt.Errorf("%w: %w", ErrAuth, oauth.ErrNotAuthorized{Email: "a@b"})
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"revoked via renew": {revoked, true},
		"never authorized":  {missing, true},
		"network":           {fmt.Errorf("%w: %w", ErrAuth, errors.New("dial tcp: i/o timeout")), false},
		"other oauth error": {fmt.Errorf("%w: %w", ErrAuth, &oauth.OAuthError{Code: "invalid_client"}), false},
		"nil":               {nil, false},
	} {
		if got := NeedsAuthorize(tc.err); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
