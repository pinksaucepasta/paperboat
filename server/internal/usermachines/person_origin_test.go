package usermachines

import (
	"context"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
)

var byPerson = auth.ByPerson()

// StartEnrollment is an install command that a signed-in person makes for Personal.
func (s *Service) StartEnrollment(ctx context.Context, userID, idempotencyKey string) (EnrollmentStart, error) {
	return s.StartEnrollmentWithOptions(ctx, userID, idempotencyKey, EnrollmentOptions{Origin: byPerson})
}

// Approve is a signed-in person approving a pairing.
func (s *Service) Approve(ctx context.Context, userID, userCode string) (UserMachine, error) {
	return s.approve(ctx, byPerson, userID, userCode)
}
