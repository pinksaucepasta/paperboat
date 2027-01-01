package tunnelv1

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/accessrules"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
)

// Edge abuse plan 3.5: the tunnel's manager sets and reads normalized IP lists, another account cannot
// see or change them, and empty lists remove the row.
func TestTunnelIPRulesOwnerOnlyAndNormalizedOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	ctx := context.Background()
	owner, host := f.addAccount(t, "iprules")
	stranger, _ := f.addAccount(t, "iprules_other")
	tunnel := "tun_iprules_" + f.suffix
	f.createTunnel(t, owner, host, tunnel, "iprules-"+strings.ReplaceAll(f.suffix, "_", "-"))
	store := accessrules.New(f.database)
	got, err := store.Put(ctx, owner, "tunnel", tunnel, accessrules.Rules{Allow: []string{"198.51.100.7/24", "198.51.100.0/24", "2001:db8::1"}, Deny: []string{"::ffff:203.0.113.9"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Allow, ",") != "198.51.100.0/24,2001:db8::1/128" || strings.Join(got.Deny, ",") != "203.0.113.9/32" {
		t.Fatalf("normalized = %+v", got)
	}
	// Putting the same rules again adds no audit row.
	if _, err := store.Put(ctx, owner, "tunnel", tunnel, accessrules.Rules{Allow: got.Allow, Deny: got.Deny}); err != nil {
		t.Fatal(err)
	}
	ipRuleEvents := func() [][]audit.Change {
		t.Helper()
		rows, err := f.database.SQL().QueryContext(ctx, `SELECT actor_type,coalesce(actor_user_id,''),result,resource_type,coalesce(changes::text,'[]')
 FROM paperboat.audit_events WHERE event_type='tunnel.access_changed' AND resource_id=$1 ORDER BY cursor_sequence`, tunnel)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out [][]audit.Change
		for rows.Next() {
			var actorType, actorID, result, resourceType, rawChanges string
			if err := rows.Scan(&actorType, &actorID, &result, &resourceType, &rawChanges); err != nil {
				t.Fatal(err)
			}
			var changes []audit.Change
			if err := json.Unmarshal([]byte(rawChanges), &changes); err != nil {
				t.Fatal(err)
			}
			if actorType != "user" || actorID != owner || result != "success" || resourceType != "tunnel" {
				t.Fatalf("tunnel.access_changed row = actor_type=%q actor_user_id=%q result=%q resource_type=%q", actorType, actorID, result, resourceType)
			}
			out = append(out, changes)
		}
		if rows.Err() != nil {
			t.Fatal(rows.Err())
		}
		return out
	}
	if evs := ipRuleEvents(); len(evs) != 1 || len(evs[0]) != 2 ||
		evs[0][0] != (audit.Change{Field: "allowed_addresses", Before: "", After: "198.51.100.0/24, 2001:db8::1/128"}) ||
		evs[0][1] != (audit.Change{Field: "blocked_addresses", Before: "", After: "203.0.113.9/32"}) {
		t.Fatalf("tunnel.access_changed after put/repeat = %+v", evs)
	}
	if read, err := store.Get(ctx, owner, "tunnel", tunnel); err != nil || strings.Join(read.Allow, ",") != strings.Join(got.Allow, ",") || strings.Join(read.Deny, ",") != "203.0.113.9/32" {
		t.Fatalf("read = %+v %v", read, err)
	}
	if _, err := store.Get(ctx, stranger, "tunnel", tunnel); !errors.Is(err, accessrules.ErrNotFound) {
		t.Fatalf("another account read the rules: %v", err)
	}
	if _, err := store.Put(ctx, stranger, "tunnel", tunnel, accessrules.Rules{}); !errors.Is(err, accessrules.ErrNotFound) {
		t.Fatalf("another account changed the rules: %v", err)
	}
	if _, err := store.Put(ctx, owner, "tunnel", tunnel, accessrules.Rules{Allow: []string{"bad"}}); !errors.Is(err, accessrules.ErrInvalid) {
		t.Fatalf("bad entry: %v", err)
	}
	if _, err := store.Put(ctx, owner, "tunnel", tunnel, accessrules.Rules{}); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.access_ip_rules WHERE resource_kind='tunnel' AND resource_id=$1`, tunnel).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("empty lists kept a row: %d %v", rows, err)
	}
	if evs := ipRuleEvents(); len(evs) != 2 || len(evs[1]) != 2 ||
		evs[1][0] != (audit.Change{Field: "allowed_addresses", Before: "198.51.100.0/24, 2001:db8::1/128", After: ""}) ||
		evs[1][1] != (audit.Change{Field: "blocked_addresses", Before: "203.0.113.9/32", After: ""}) {
		t.Fatalf("tunnel.access_changed after clear = %+v", evs)
	}
}
