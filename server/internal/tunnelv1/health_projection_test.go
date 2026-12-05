package tunnelv1

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type countingExecutor struct{ calls int }

func (e *countingExecutor) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	e.calls++
	return pgconn.CommandTag{}, nil
}

// An account with no tunnels to project (its operations point at tunnels that are gone) costs no database round trip.
func TestRefreshHealthSkipsAnEmptyTunnelSet(t *testing.T) {
	executor := &countingExecutor{}
	if err := RefreshHealth(context.Background(), executor, "acct_1", nil, time.Now()); err != nil || executor.calls != 0 {
		t.Fatalf("empty set: err=%v calls=%d", err, executor.calls)
	}
	if err := RefreshHealth(context.Background(), executor, "acct_1", []string{"tun_1"}, time.Now()); err != nil || executor.calls == 0 {
		t.Fatalf("one tunnel: err=%v calls=%d", err, executor.calls)
	}
}
