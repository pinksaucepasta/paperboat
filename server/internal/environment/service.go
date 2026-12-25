// Package environment owns the opaque control-plane half of environment management
// E2EE. It validates signed public structure and routes ciphertext. It has no
// decrypt API and accepts no plaintext value.
package environment

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

var (
	ErrInvalidScope  = errors.New("environment scope is invalid")
	ErrLimitExceeded = errors.New("environment E2EE document exceeds a bound")
	// ErrVaultTeamTooLarge: the team has more members than one team ENV vault operation carries (MaximumVaultTeamMembers).
	ErrVaultTeamTooLarge             = errors.New("team ENV supports at most 10,000 members")
	ErrVersionConflict               = errors.New("environment scope version conflicts")
	ErrOperationConflict             = errors.New("environment operation conflicts")
	ErrEnvironmentUnconfigured       = errors.New("environment has not been configured")
	ErrPrecondition                  = errors.New("environment precondition failed")
	ErrNotFound                      = errors.New("environment resource not found")
	ErrMachineNotFound               = errors.New("environment machine not found")
	ErrMachineEnvironmentUnavailable = errors.New("environment management is disabled on this machine")
	ErrTeamEntitlementRequired       = errors.New("active team subscription is required for ENV scope use")
	ErrKeyAuthorizationRequired      = errors.New("environment key authorization is required")
	ErrObservationInvalid            = errors.New("environment observation is invalid")
	digestExpression                 = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// EnvironmentUnconfiguredError is returned only when the authenticated host
// account has never published an ENV password vault. It lets a fresh install
// bootstrap an explicit empty ENV state without treating deleted or revoked
// vault data as unconfigured.
type EnvironmentUnconfiguredError struct {
	MachineID              string
	InstallationGeneration uint64
	HostKeyGeneration      uint64
	HostPublic             string
}

func (e *EnvironmentUnconfiguredError) Error() string { return ErrEnvironmentUnconfigured.Error() }
func (e *EnvironmentUnconfiguredError) Is(target error) bool {
	return target == ErrEnvironmentUnconfigured
}
func (e *EnvironmentUnconfiguredError) Unwrap() error { return ErrEnvironmentUnconfigured }

type VersionConflictError struct{ CurrentVersion int64 }

func (e *VersionConflictError) Error() string {
	return fmt.Sprintf("environment scope version is %d", e.CurrentVersion)
}
func (e *VersionConflictError) Is(target error) bool { return target == ErrVersionConflict }
func (e *VersionConflictError) Unwrap() error        { return ErrVersionConflict }

type Service struct {
	db                  *db.DB
	passwordVaultIssuer string
	now                 func() time.Time
}

func NewService(store *db.DB, passwordVaultIssuer ...string) *Service {
	issuer := ""
	if len(passwordVaultIssuer) == 1 {
		issuer = passwordVaultIssuer[0]
	}
	return &Service{db: store, passwordVaultIssuer: issuer, now: func() time.Time { return time.Now().UTC() }}
}
func (s *Service) SetClock(now func() time.Time) {
	if now != nil {
		s.now = now
	}
}

func environmentCapable(capabilities []string) bool {
	return slices.Contains(capabilities, "environment_injection")
}

func lockAccountTx(ctx context.Context, tx *db.Tx, accountID string) error {
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM users WHERE id=$1 FOR UPDATE`, accountID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
