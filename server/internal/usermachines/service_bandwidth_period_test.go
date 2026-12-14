package usermachines

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
)

// An entitlement whose billing period has ended, has not started, or is not active grants no bandwidth; only the
// current period of an active one does (ensureCurrentBandwidthPeriodAt).
func TestReserveBandwidthDeniedOutsideTheEntitlementPeriod(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for name, tc := range map[string]struct {
		state      string
		start, end time.Time
		granted    bool
	}{
		"current":     {state: "active", start: now.Add(-time.Hour), end: now.Add(time.Hour), granted: true},
		"expired":     {state: "active", start: now.Add(-2 * time.Hour), end: now.Add(-time.Hour)},
		"not started": {state: "active", start: now.Add(time.Hour), end: now.Add(2 * time.Hour)},
		"canceled":    {state: "canceled", start: now.Add(-time.Hour), end: now.Add(time.Hour)},
	} {
		t.Run(name, func(t *testing.T) {
			suffix := fmt.Sprintf("%d", time.Now().UnixNano())
			userID, userMachineID := "usr_um_period_"+suffix, "um_period_"+suffix
			if _, err := store.SQL().ExecContext(ctx, `
INSERT INTO paperboat.users (id, workos_subject, primary_email, status)
VALUES ($1, $2, $3, 'active')`, userID, "workos_"+suffix, "cm-period-"+suffix+"@example.test"); err != nil {
				t.Fatal(err)
			}
			if _, err := store.SQL().ExecContext(ctx, `
INSERT INTO paperboat.user_machine_entitlements
  (id, user_id, provider_subscription_id, product_code, state, seat_quantity, allowance_bytes, current_period_start, current_period_end)
VALUES ($1, $2, $3, 'connected-test', $4, 1, 100, $5, $6)`, "ume_"+suffix, userID, "sub_"+suffix, tc.state, tc.start, tc.end); err != nil {
				t.Fatal(err)
			}
			if _, err := store.SQL().ExecContext(ctx, `
INSERT INTO paperboat.user_machines
  (id, user_id, environment_id, platform, architecture, workspace_root, state, seat_state, online, observed_capabilities)
VALUES ($1, $2, $3, 'linux', 'amd64', '/home/example', 'online', 'occupied', true, ARRAY['file_receive'])`, userMachineID, userID, "env_"+suffix); err != nil {
				t.Fatal(err)
			}
			service := New(store, audit.NewWriter(store), Policy{}, nil)
			reservation, err := service.ReserveBandwidth(ctx, userMachineID, 10)
			if tc.granted {
				if err != nil || reservation.GrantedBytes != 10 {
					t.Fatalf("current active period: %+v, %v", reservation, err)
				}
				return
			}
			if !errors.Is(err, ErrBandwidthDenied) {
				t.Fatalf("reservation = %+v, error = %v, want ErrBandwidthDenied", reservation, err)
			}
		})
	}
}
