// Package testauth provides FakeSignInVerifier, a test stand-in for the sign-in provider. The
// server never selects it at runtime.
package testauth

import (
	"context"
	"errors"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
)

// FakeSignInVerifier is a test fixture. The server never selects it at runtime.
type FakeSignInVerifier struct{}

func (FakeSignInVerifier) VerifyCallback(_ context.Context, input auth.CallbackInput) (auth.SignInProfile, error) {
	if strings.TrimSpace(input.Code) == "" {
		return auth.SignInProfile{}, errors.New("callback code is required")
	}
	parts := strings.Split(input.Code, ":")
	if len(parts) >= 2 {
		return auth.SignInProfile{
			Subject:     strings.TrimSpace(parts[0]),
			Email:       strings.TrimSpace(parts[1]),
			DisplayName: strings.TrimSpace(strings.Join(parts[2:], ":")),
		}, nil
	}
	return auth.SignInProfile{
		Subject:     "workos_" + input.Code,
		Email:       input.Code + "@example.invalid",
		DisplayName: input.Code,
	}, nil
}
