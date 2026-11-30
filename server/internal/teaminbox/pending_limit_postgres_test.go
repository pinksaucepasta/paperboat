package teaminbox

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

func TestPostgresCreateRefusesPastPendingLimit(t *testing.T) {
	f := newStoredFixture(t)
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.PendingInvites = 2 })
	for i := 1; i <= 2; i++ {
		r, err := f.create()
		if err != nil || r.Status != "pending" {
			t.Fatalf("delivery %d of 2: status=%q err=%v", i, r.Status, err)
		}
	}
	if _, err := f.create(); !errors.Is(err, ErrLimit) {
		t.Fatalf("third pending delivery: err=%v, want ErrLimit", err)
	}
	var stored int
	if err := f.db.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.team_inbox_requests WHERE recipient_account=$1`, f.recipient).Scan(&stored); err != nil || stored != 2 {
		t.Fatalf("stored deliveries=%d err=%v, want 2", stored, err)
	}
}
