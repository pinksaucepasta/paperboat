package tunnelv1

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

// Pausing a tunnel or disabling its route makes room for another one, so coming back meets the plan's limit again.
func TestRawTunnelLimitHoldsWhenPortsComeBackOnPostgres(t *testing.T) {
	p := newPortPools(t)
	t.Cleanup(grantProPlan(t, p.database, p.a))
	limits := config.Default().Billing.Limits
	limits.RawTunnels.Pro = 1
	planlimits.Configure(limits, "")
	t.Cleanup(func() { planlimits.Configure(config.Default().Billing.Limits, "") })
	host := "mch_trk07_primary_" + p.suffix
	p.must(`UPDATE paperboat.user_machines SET online=true WHERE id=$1`, host)
	one, two := "tun_pool_one_"+p.suffix, "tun_pool_two_"+p.suffix
	p.createTunnel(t, p.a, host, one, "one-"+p.suffix)
	p.createTunnel(t, p.a, host, two, "two-"+p.suffix)
	generation := func(table, id string) (n int64) {
		t.Helper()
		if err := p.database.SQL().QueryRowContext(t.Context(), `SELECT generation FROM paperboat.`+table+` WHERE id=$1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	calls := 0
	tunnel := func(id, state string) error {
		t.Helper()
		calls++
		key := fmt.Sprintf("back_%d_%s", calls, p.suffix)
		_, err := p.repository.Transition(t.Context(), StateRecord{OperationID: "op_" + key, AuditEventID: "aud_" + key, TunnelID: id, AccountID: p.a, DesiredState: state,
			ExpectedGeneration: generation("tunnels", id), IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: p.a, AuditActorID: p.a, ActorType: "user", CorrelationID: key})
		return err
	}
	route := func(tunnel, state string) error {
		t.Helper()
		calls++
		key, id := fmt.Sprintf("back_%d_%s", calls, p.suffix), "rte_"+tunnel
		_, err := p.repository.PatchResourceRoute(t.Context(), RouteRecord{OperationID: "op_" + key, AuditEventID: "aud_" + key, TunnelID: tunnel, RouteID: id, AccountID: p.a, DesiredState: state, DesiredStateSet: true,
			ExpectedGeneration: generation("tunnel_routes", id), IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: p.a, AuditActorID: p.a, ActorType: "user", CorrelationID: key, Now: p.now})
		return err
	}
	extend := func(id string) error {
		t.Helper()
		calls++
		key, end := fmt.Sprintf("back_%d_%s", calls, p.suffix), time.Now().UTC().Add(time.Hour)
		_, err := p.repository.Patch(t.Context(), PatchRecord{OperationID: "op_" + key, AuditEventID: "aud_" + key, TunnelID: id, AccountID: p.a, ExpiresAt: &end, ExpirySet: true,
			ExpectedGeneration: generation("tunnels", id), IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: p.a, AuditActorID: p.a, ActorType: "user", CorrelationID: key, Now: p.now})
		return err
	}
	ok := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	refused := func(what string, err error, plan planlimits.Plan, limit int) {
		t.Helper()
		var l *planlimits.LimitError
		if !errors.As(err, &l) || l.Kind != planlimits.RawTunnels || l.Plan != plan || l.Limit != limit {
			t.Fatalf("%s: %v, want the %s limit of %d", what, err, plan, limit)
		}
	}
	ok("the first tunnel's port", p.route("rte_"+one, one, 28701))
	ok("pause it", tunnel(one, DesiredPaused))
	ok("another in its place", p.route("rte_"+two, two, 28702))
	refused("resume the first", tunnel(one, DesiredActive), planlimits.Pro, 1)
	ok("disable the second's route", route(two, "disabled"))
	ok("resume the first in its place", tunnel(one, DesiredActive))
	refused("enable the second's route", route(two, DesiredActive), planlimits.Pro, 1)
	ok("pause the first again", tunnel(one, DesiredPaused))
	ok("enable the second's route in its place", route(two, DesiredActive))
	p.must(`UPDATE paperboat.tunnels SET desired_state='active',created_at=now()-interval '2 hours',expires_at=now()-interval '1 hour' WHERE id=$1`, one)
	refused("extend the expired first", extend(one), planlimits.Pro, 1)
	ok("pause the second", tunnel(two, DesiredPaused))
	ok("extend the first in its place", extend(one))
	ok("disable the paused second's route", route(two, "disabled"))
	ok("enable it: the tunnel stays paused", route(two, DesiredActive))
	refused("resume the second", tunnel(two, DesiredActive), planlimits.Pro, 1)
	ok("pause the first", tunnel(one, DesiredPaused))
	p.must(`DELETE FROM paperboat.billing_workspaces WHERE user_id=$1`, p.a)
	refused("resume on Free", tunnel(one, DesiredActive), planlimits.Free, 0)
	ok("own edges", p.edges("account", p.a, "self-hosted-only", p.teamServer))
	ok("resume on Free on own edges", tunnel(one, DesiredActive))
}
