package emailpolicy

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// ConfirmFirstError refuses what an account that a company's sign-in made may not do before its person signed in to it
// once on the usual page: whoever controls that company's provider can open it until then.
type ConfirmFirstError struct {
	Email string
	// SignInURL is the console's sign-in, which asks again instead of reusing the company's ("" without a console).
	SignInURL string
}

func (e *ConfirmFirstError) Error() string {
	return "Confirm your email first: sign in once with " + e.Email + "."
}

var signInURL atomic.Value // string

// Configure names the console whose sign-in confirms an account.
func Configure(consoleOrigin string) {
	if consoleOrigin = strings.TrimRight(consoleOrigin, "/"); consoleOrigin != "" {
		consoleOrigin += "/auth/sign-in?reauth=1"
	}
	signInURL.Store(consoleOrigin)
}

// ConfirmedTx refuses an account whose person has not signed in to it on the usual page yet. Everything that adds a
// machine asks it: a machine keeps its own credential, so one added earlier would outlive that sign-in.
func ConfirmedTx(ctx context.Context, tx *db.Tx, account string) error {
	var waits bool
	var email string
	if err := tx.QueryRow(ctx, `SELECT made_by_company IS NOT NULL,coalesce(primary_email,'') FROM users WHERE id=$1`, account).Scan(&waits, &email); err != nil {
		return err
	}
	if waits {
		link, _ := signInURL.Load().(string)
		return &ConfirmFirstError{Email: email, SignInURL: link}
	}
	return nil
}
