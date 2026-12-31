package selfhost

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
)

// A node outlives the sign-in of whoever added it, so an account that only its company has opened adds none and shares none.
func TestAnUnconfirmedAccountAddsNoNodePostgres(t *testing.T) {
	f := newSharedFixture(t)
	code := f.code()
	made := func(account string, by any) {
		t.Helper()
		f.exec(`UPDATE paperboat.users SET made_by_company=$2 WHERE id=$1`, account, by)
	}
	refused := func(what string, err error) {
		t.Helper()
		var first *emailpolicy.ConfirmFirstError
		if !errors.As(err, &first) || first.Email == "" {
			t.Errorf("%s: %v, want the refusal that names the email", what, err)
		}
	}
	made(f.lisa, "team")
	made(f.bob, "team")
	_, _, err := f.service.CreateJoin(t.Context(), f.lisa, Scope{}, "cabin", "9", "Ninth", false)
	refused("an install command", err)
	_, err = f.use(f.lisa, Scope{}, code, "cabin")
	refused("using a code", err)
	_, err = f.service.CreateShareCode(t.Context(), f.bob, Scope{}, f.server)
	refused("making a code", err)

	made(f.lisa, nil)
	made(f.bob, nil)
	f.line(f.lisa, "cabin", "9")
	if _, err = f.use(f.lisa, Scope{}, code, "cabin"); err != nil {
		t.Fatalf("after their own sign-in, with the code that is still unused: %v", err)
	}
	f.code()
}
