package environment

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

func TestVaultTeamBoundFollowsCentralLimit(t *testing.T) {
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.VaultMembers = 2 })
	s := &Service{}
	if _, err := s.RotateVaultTeam(context.Background(), "account_a", "team_a", VaultTeamRotate{RemoveAccountIDs: []string{}, GrantEnvelopes: make([]string, 3)}); !errors.Is(err, ErrVaultTeamTooLarge) {
		t.Fatalf("3 grants with a vault limit of 2: %v, want ErrVaultTeamTooLarge", err)
	}
}

func TestMaxVariablesFollowsCentralLimit(t *testing.T) {
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.Variables = 2 })
	if MaxVariables() != 2 {
		t.Fatalf("MaxVariables() = %d, want 2", MaxVariables())
	}
}
