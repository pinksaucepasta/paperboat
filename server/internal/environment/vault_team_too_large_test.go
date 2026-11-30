package environment

import (
	"context"
	"errors"
	"testing"
)

// A team ENV rotation carries at most MaximumVaultTeamMembers members; a larger team is refused with the typed
// ErrVaultTeamTooLarge (HTTP code vault_team_too_large), before anything is decoded or stored.
func TestRotateVaultTeamRefusesATeamOverTheVaultBound(t *testing.T) {
	s := &Service{}
	over := make([]string, MaximumVaultTeamMembers()+1)
	for _, request := range []VaultTeamRotate{
		{RemoveAccountIDs: []string{}, GrantEnvelopes: over},
		{RemoveAccountIDs: over, GrantEnvelopes: []string{}},
	} {
		if _, err := s.RotateVaultTeam(context.Background(), "account_a", "team_a", request); !errors.Is(err, ErrVaultTeamTooLarge) {
			t.Fatalf("rotate with %d grants, %d removals: %v, want ErrVaultTeamTooLarge", len(request.GrantEnvelopes), len(request.RemoveAccountIDs), err)
		}
	}
}
