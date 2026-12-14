package controlplane

import (
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

var ErrOperationLeaseLost = errors.New("control operation lease lost")

// OperationRunner leases durable operations and runs provider work outside the
// database transaction. Callers classify timeout-after-mutation as uncertain.
type OperationRunner struct {
	store       *db.DB
	maxAttempts int32
	backoff     time.Duration
	lease       time.Duration
	now         func() time.Time
}
