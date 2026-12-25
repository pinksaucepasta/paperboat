package tunnelv1

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
)

// A route is only ever at a name its tunnel may have: the tunnel's own address, the one it is moving to, or one under a
// verified domain of its workspace. Nobody writes a route at another account's address or domain, or at a name of ours.
func TestRouteCannotTakeAnotherTunnelsNameOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx := context.Background()
	account, host := f.accounts[0], "mch_trk07_primary_"+f.suffix
	attacker, attackerHost := f.addAccount(t, "attacker")
	theirs := f.createTunnel(t, account, host, "tun_owner_a_"+f.suffix, "owner-a-"+f.suffix)
	mine := f.createTunnel(t, attacker, attackerHost, "tun_owner_b_"+f.suffix, "owner-b-"+f.suffix)
	address := func(result MutationRecord) string {
		return strings.TrimPrefix(result.Tunnel.StableEndpoint, "https://")
	}
	dns := strings.ReplaceAll(f.suffix, "_", "-")
	theirDomain, myDomain := "owner-a-"+dns+".example.test", "owner-b-"+dns+".example.test"
	testutil.VerifiedWorkspaceDomain(t, f.database.SQL(), account, "", theirDomain)
	testutil.VerifiedWorkspaceDomain(t, f.database.SQL(), attacker, "", myDomain)

	route := func(name, matchType, hostname string) RouteRecord {
		record := trk07RouteInput(f, attacker, attackerHost, mine.Tunnel.ID, "rte_owner_"+name+"_"+f.suffix, name, hostname)
		record.MatchType, record.PathPrefix = matchType, nullableString("/"+name)
		if suffix, wildcard := strings.CutPrefix(hostname, "*."); wildcard {
			record.Hostname, record.WildcardSuffix = sql.NullString{}, nullableString(suffix)
		}
		return record
	}
	own, err := f.repository.CreateResourceRoute(ctx, route("own", "managed", ""))
	if err != nil || own.Route.MatchHostname.String != address(mine) {
		t.Fatalf("a managed route is at %q, want the tunnel's own address %q (%v)", own.Route.MatchHostname.String, address(mine), err)
	}
	generation := own.Route.Generation
	patch := func(name, matchType, hostname string) (ResourceMutationRecord, error) {
		record := route("own", matchType, hostname)
		key := "patch_" + name + "_" + f.suffix
		record.OperationID, record.AuditEventID, record.IdempotencyKey, record.RequestHash = "op_"+key, "aud_"+key, key, sha256.Sum256([]byte(key))
		record.MatchTypeSet, record.HostnameSet, record.WildcardSuffixSet, record.ExpectedGeneration = true, true, true, generation
		return f.repository.PatchResourceRoute(ctx, record)
	}
	for name, refused := range map[string]struct {
		matchType, hostname string
		want                error
	}{
		"their-address":         {"managed", address(theirs), ErrForeignHostname},
		"their-address-exact":   {"exact", address(theirs), workspacedomain.ErrNotCovered},
		"their-domain":          {"exact", theirDomain, workspacedomain.ErrNotCovered},
		"their-domain-managed":  {"managed", "app." + theirDomain, ErrForeignHostname},
		"their-domain-wildcard": {"one_label_wildcard", "*." + theirDomain, workspacedomain.ErrNotCovered},
		"our-api":               {"managed", "api.example.test", ErrForeignHostname},
		"our-api-exact":         {"exact", "api.example.test", workspacedomain.ErrNotCovered},
	} {
		if _, err := f.repository.CreateResourceRoute(ctx, route(name, refused.matchType, refused.hostname)); !errors.Is(err, refused.want) {
			t.Errorf("create %s = %v, want %v", name, err, refused.want)
		}
		if _, err := patch(name, refused.matchType, refused.hostname); !errors.Is(err, refused.want) {
			t.Errorf("patch %s = %v, want %v", name, err, refused.want)
		}
	}

	// What it may have: a name under its own domain, its address again, and the address it is moving to.
	for name, allowed := range map[string][2]string{"mine": {"exact", "app." + myDomain}, "mine-wildcard": {"one_label_wildcard", "*." + myDomain}, "again": {"managed", address(mine)}} {
		if _, err := f.repository.CreateResourceRoute(ctx, route(name, allowed[0], allowed[1])); err != nil {
			t.Errorf("create %s = %v", name, err)
		}
	}
	// A create that is sent again answers with its route, whatever happened to the domain since.
	lapse := func(state string) {
		if _, err := f.database.SQL().ExecContext(ctx, `UPDATE paperboat.workspace_domains SET ownership_state=$2 WHERE hostname=$1`, myDomain, state); err != nil {
			t.Fatal(err)
		}
	}
	lapse("failed")
	if again, err := f.repository.CreateResourceRoute(ctx, route("mine", "exact", "app."+myDomain)); err != nil || !again.Replayed {
		t.Errorf("a repeated create = replayed %v, %v", again.Replayed, err)
	}
	lapse("verified")
	moving := "moving-" + dns + ".tunnels.example.test"
	if _, err := patch("early", "managed", moving); !errors.Is(err, ErrForeignHostname) {
		t.Errorf("a name nobody holds = %v, want %v", err, ErrForeignHostname)
	}
	if _, err := f.database.SQL().ExecContext(ctx, `INSERT INTO paperboat.tunnel_address_holds(hostname,tunnel_id,operation_id,kind,until) VALUES($1,$2,'op_move','incoming',now()+interval '1 minute')`, moving, mine.Tunnel.ID); err != nil {
		t.Fatal(err)
	}
	if moved, err := patch("moving", "managed", moving); err != nil || moved.Route.MatchHostname.String != address(mine) {
		t.Errorf("during an address change = %q, %v, want it stored at the tunnel's address %q", moved.Route.MatchHostname.String, err, address(mine))
	}

	// Two routes never tie at one name, path and priority, however either gets the name.
	twin := route("twin", "managed", "")
	twin.PathPrefix = nullableString("/own/")
	if _, err := f.repository.CreateResourceRoute(ctx, twin); !errors.Is(err, ErrRouteConflict) {
		t.Errorf("a second route at the same name and path = %v, want %v", err, ErrRouteConflict)
	}
	exact := route("tie", "exact", myDomain)
	exact.PathPrefix = nullableString("/own")
	if _, err := f.repository.CreateResourceRoute(ctx, exact); err != nil {
		t.Fatal(err)
	}
	key := "domain_tie_" + f.suffix
	if _, err := f.repository.CreateResourceDomain(ctx, DomainRecord{OperationID: "op_" + key, AuditEventID: "aud_" + key, AccountID: attacker, TunnelID: mine.Tunnel.ID,
		DomainID: "dom_" + key, RouteID: own.Route.ID, Hostname: myDomain, MatchType: "exact", ChallengeReference: "dns-challenge://tie", DNSTarget: "target.example.test",
		IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: attacker, AuditActorID: attackerHost, ActorType: "host",
		RequestID: "req_" + key, CorrelationID: "corr_" + key, SourceMachineID: attackerHost, Now: f.now}); !errors.Is(err, ErrRouteConflict) {
		t.Errorf("a domain that puts two routes at the same name and path = %v, want %v", err, ErrRouteConflict)
	}
}
