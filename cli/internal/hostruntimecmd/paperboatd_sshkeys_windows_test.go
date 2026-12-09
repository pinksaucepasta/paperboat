//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

type refusingCASets struct{ accepted bool }

func (v *refusingCASets) Verify(context.Context, string) (wire.CASetClaims, error) {
	return wire.CASetClaims{}, wire.ErrBadSignature
}
func (v *refusingCASets) Accepted(uint64) error { v.accepted = true; return nil }

// SYSTEM writes no CA the server did not sign: without a verifier, or with a refused token, nothing is written or
// accepted.
func TestWindowsSSHKeysNeedAVerifiedCASet(t *testing.T) {
	args := adminapi.SSHAuthorizedKeysArgs{Signed: "header.claims.signature"}
	if _, err := (&windowsPlatform{}).ReconcileSSHAuthorizedKeys(t.Context(), args); !errors.Is(err, errNoCASetVerifier) {
		t.Fatalf("no verifier: %v", err)
	}
	verifier := &refusingCASets{}
	if _, err := (&windowsPlatform{caSets: verifier}).ReconcileSSHAuthorizedKeys(t.Context(), args); !errors.Is(err, wire.ErrBadSignature) || verifier.accepted {
		t.Fatalf("refused token: %v accepted=%t", err, verifier.accepted)
	}
}
