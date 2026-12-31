package tunnelv1

import (
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// A temporary tunnel has exactly one route and lives with its lease: everything only a lasting tunnel takes is refused.
func TestTemporaryTunnelKeepsItsOneRouteOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	account, host := f.accounts[0], "mch_tunnel_primary_"+f.suffix
	id := "tunnel_temporary_" + f.suffix
	leased := testutil.LeasedTunnel{ID: id, Host: testutil.EndpointLabel(testutil.EndpointID(id)) + ".tunnels.example.test", Account: account, Machine: host, Ready: true}
	leased.Insert(t, f.database.SQL())
	second := tunnelRouteInput(f, account, host, id, "route_second_"+f.suffix, "second", "second-"+f.suffix+".example.test")
	same := tunnelRouteInput(f, account, host, id, leased.Route(), "renamed", "renamed-"+f.suffix+".example.test")
	same.ExpectedGeneration = 1
	name := "renamed"
	for what, change := range map[string]func() error{
		"a second route": func() error { _, err := f.repository.CreateResourceRoute(t.Context(), second); return err },
		"another target": func() error { _, err := f.repository.PatchResourceRoute(t.Context(), same); return err },
		"no route":       func() error { _, err := f.repository.DeleteResourceRoute(t.Context(), same); return err },
		"another name": func() error {
			_, err := f.repository.Patch(t.Context(), PatchRecord{OperationID: "op_patch_" + f.suffix, AuditEventID: "aud_patch_" + f.suffix, TunnelID: id, AccountID: account, Name: &name,
				ExpectedGeneration: 1, IdempotencyKey: "patch:" + f.suffix, RequestHash: sha256.Sum256([]byte("patch")), ActorID: account, AuditActorID: account, ActorType: "user",
				RequestID: "req_patch_" + f.suffix, CorrelationID: "corr_patch_" + f.suffix, Now: f.now})
			return err
		},
	} {
		if err := change(); !errors.Is(err, ErrTemporary) {
			t.Errorf("%s: %v, want ErrTemporary", what, err)
		}
	}
	var routes, generation int
	if err := f.database.SQL().QueryRow(`SELECT (SELECT count(*) FROM paperboat.tunnel_routes WHERE tunnel_id=t.id AND deleted_at IS NULL),generation FROM paperboat.tunnels t WHERE id=$1`, id).Scan(&routes, &generation); err != nil || routes != 1 || generation != 1 {
		t.Fatalf("%d routes at generation %d after refused changes, %v", routes, generation, err)
	}
}

// Changing who can open a running temporary tunnel ends every browser sign-in the old mode admitted, leaves its lease to
// the owner machine, and is audited once; setting the same mode does neither.
func TestTemporaryTunnelAccessChangeEndsSignInsOnceOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	account, host := f.accounts[0], "mch_tunnel_primary_"+f.suffix
	id := "tunnel_temporary_access_" + f.suffix
	leased := testutil.LeasedTunnel{ID: id, Host: testutil.EndpointLabel(testutil.EndpointID(id)) + ".tunnels.example.test", Account: account, Machine: host, AccessMode: AccessPrivate, Ready: true}
	leased.Insert(t, f.database.SQL())
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.database.SQL().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,expires_at) VALUES('ts_'||$1::text,$2,'hash_'||$1::text,'csrf_'||$1::text,now()+interval '1 hour')`, id, account)
	exec(`INSERT INTO paperboat.browser_access_sessions(grant_id,token_hash,account_id,hostname,resource_kind,resource_id,resource_generation,owner_fingerprint,owner_account_id,access_mode,trusted_session_id,trusted_session_version,trusted_session_expires_at,issued_at,last_seen_at,absolute_expires_at,expires_at,route_id,viewer_policy_generation)
VALUES('grant_'||$1::text,sha256(convert_to($1::text,'UTF8')),$2,$3,'tunnel',$1,1,'session',$2,'private','ts_'||$1::text,1,now()+interval '1 hour',now(),now(),now()+interval '1 hour',now()+interval '1 hour',$4,1)`, id, account, leased.Host, leased.Route())
	generation := int64(1)
	set := func(mode, key string) {
		t.Helper()
		result, err := f.repository.Patch(t.Context(), PatchRecord{OperationID: "op_" + key + f.suffix, AuditEventID: "aud_" + key + f.suffix, TunnelID: id, AccountID: account, AccessMode: &mode,
			ExpectedGeneration: generation, IdempotencyKey: key + f.suffix, RequestHash: sha256.Sum256([]byte(key)), ActorID: account, AuditActorID: account, ActorType: "user",
			RequestID: "req_" + key + f.suffix, CorrelationID: "corr_" + key + f.suffix, Now: f.now})
		if err != nil || result.Tunnel.AccessMode != mode {
			t.Fatalf("access to %s: %q, %v", mode, result.Tunnel.AccessMode, err)
		}
		generation = result.Tunnel.Generation
	}
	want := func(what string, sessions, audits int) {
		t.Helper()
		var gotSessions, gotAudits, leases int
		if err := f.database.SQL().QueryRow(`SELECT (SELECT count(*) FROM paperboat.browser_access_sessions WHERE resource_id=$1 AND revoked_at IS NULL),
(SELECT count(*) FROM paperboat.audit_events WHERE resource_id=$1 AND event_type='tunnel.access_changed'),
(SELECT count(*) FROM paperboat.tunnel_leases WHERE tunnel_id=$1 AND end_reason IS NULL AND owner_session_id='session')`, id).Scan(&gotSessions, &gotAudits, &leases); err != nil {
			t.Fatal(err)
		}
		if gotSessions != sessions || gotAudits != audits || leases != 1 {
			t.Fatalf("%s: %d open sessions, %d audit events, %d live leases; want %d, %d, 1", what, gotSessions, gotAudits, leases, sessions, audits)
		}
	}
	list := func(want string) {
		t.Helper()
		var got string
		if err := f.database.SQL().QueryRow(`SELECT coalesce((SELECT audience||' '||generation FROM paperboat.browser_viewer_policies WHERE resource_id=$1),'none')`, id).Scan(&got); err != nil || got != want {
			t.Fatalf("list of people = %q, %v; want %q", got, err, want)
		}
	}
	set(AccessPrivate, "same")
	want("the same mode", 1, 0)
	list("none")
	// Choosing the mode it has ends its list of people, and their sign-ins with it.
	exec(`INSERT INTO paperboat.browser_viewer_policies(resource_kind,resource_id,owner_account_id,audience,allowed_emails,generation,updated_by_account) VALUES('tunnel',$1,$2,'specific_emails','{guest@partner.test}',4,$2)`, id, account)
	set(AccessPrivate, "only-me")
	want("the same mode with a list", 0, 1)
	list("owner 5")
	team := "ta-" + strings.ToLower(strings.ReplaceAll(f.suffix, "_", "-")) // team access needs a team
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, account)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'tunnel',$2,$3)`, team, id, account)
	t.Cleanup(func() {
		for _, table := range []string{"team_resource_bindings", "teams"} {
			_, _ = f.database.SQL().Exec(`DELETE FROM paperboat.`+table+` WHERE team_id=$1`, team)
		}
	})
	set(AccessTeam, "team")
	want("a change", 0, 2)
	list("owner 5")
	// The row of an ended list stays on a team tunnel too, which reads none: its generation never starts again.
	exec(`UPDATE paperboat.browser_viewer_policies SET audience='specific_emails',allowed_emails='{guest@partner.test}' WHERE resource_id=$1`, id)
	set(AccessTeam, "team-again")
	want("the team again, with a list", 0, 3)
	list("owner 6")
}

// The certificate its app shows can be pinned on a running temporary tunnel, but nothing else changed along with it.
func TestTemporaryTunnelPinsItsCertificateOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	account, host, id := f.accounts[0], "mch_tunnel_primary_"+f.suffix, "tunnel_temporary_pin_"+f.suffix
	leased := testutil.LeasedTunnel{ID: id, Host: testutil.EndpointLabel(testutil.EndpointID(id)) + ".tunnels.example.test", Account: account, Machine: host, Scheme: "https", Target: "localhost:8443", Ready: true}
	leased.Insert(t, f.database.SQL())
	var preserve bool
	if err := f.database.SQL().QueryRow(`SELECT preserve_host FROM paperboat.tunnel_routes WHERE id=$1`, leased.Route()).Scan(&preserve); err != nil {
		t.Fatal(err)
	}
	pin := "sha256:" + strings.Repeat("a", 64)
	patch := func(address, key string) error {
		input := tunnelRouteInput(f, account, host, id, leased.Route(), "default", "unused.example.test")
		input.OperationID, input.AuditEventID, input.IdempotencyKey, input.ExpectedGeneration = "op_"+key+f.suffix, "aud_"+key+f.suffix, key+f.suffix, 1
		input.OriginSet, input.Origin = true, RouteOriginRequest{Scheme: "https", Address: address, PreserveHost: preserve, TLS: &RouteTLSRequest{Verification: "pinned", Pin: &pin}}
		_, err := f.repository.PatchResourceRoute(t.Context(), input)
		return err
	}
	if err := patch("localhost:9443", "elsewhere"); !errors.Is(err, ErrTemporary) {
		t.Fatalf("a pin with another target: %v, want ErrTemporary", err)
	}
	if err := patch("localhost:8443", "pin"); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := f.database.SQL().QueryRow(`SELECT tls_verification||' '||tls_pin FROM paperboat.tunnel_routes WHERE id=$1`, leased.Route()).Scan(&got); err != nil || got != "pinned "+pin {
		t.Fatalf("stored %q, %v", got, err)
	}
}
