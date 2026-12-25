package auth

import (
	"context"
	"errors"
	"strings"
)

type FakeSignInVerifier struct{}

func (FakeSignInVerifier) VerifyCallback(_ context.Context, input CallbackInput) (SignInProfile, error) {
	if strings.TrimSpace(input.Code) == "" {
		return SignInProfile{}, errors.New("workos callback code is required")
	}
	parts := strings.Split(input.Code, ":")
	if len(parts) >= 2 {
		return SignInProfile{Subject: strings.TrimSpace(parts[0]), Email: strings.TrimSpace(parts[1]), DisplayName: strings.TrimSpace(strings.Join(parts[2:], ":"))}, nil
	}
	return SignInProfile{Subject: "workos_" + input.Code, Email: input.Code + "@example.invalid", DisplayName: input.Code}, nil
}
