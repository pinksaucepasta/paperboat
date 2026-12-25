package selfhost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Exercises the packaged production pbh executable and actual pinned TLS against
// an isolated PostgreSQL database. No claim endpoint or authorization is mocked.
func TestPackagedHelperEnrollmentOnPostgres(t *testing.T) {
	dsn, binary := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"), os.Getenv("PBH_TEST_BINARY")
	if dsn != "" && binary == "" && os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal("CI must build pbh and set PBH_TEST_BINARY (tools/ci-job.sh server)")
	}
	if dsn == "" || binary == "" {
		t.Skip("requires isolated PostgreSQL and packaged pbh")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	account, other := "enroll_"+randomIdentity(), "other_"+randomIdentity()
	for _, id := range []string{account, other} {
		if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$2,'active')`, id, id+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	defer store.SQL().ExecContext(ctx, `DELETE FROM paperboat.users WHERE id IN($1,$2)`, account, other)
	service := New(store, "selfhost-test-encryption-key-32-bytes-long")
	service.ControlURL = "https://control.example.test"
	service.TrustDocuments = func(context.Context) ([]byte, []byte, error) {
		return json.RawMessage(`{"keys":[{"kty":"OKP","crv":"Ed25519","kid":"claim-test","x":"dGVzdA"}]}`), json.RawMessage(`{"version":1,"revocations":[]}`), nil
	}
	address, code, helperLog := startPackagedHelper(t, binary, "93.184.216.35", JoinTarget{Region: "own", Name: "Packaged"})
	// The override confines this test's real network connection to its owned
	// ephemeral listener; production still refuses private-address SSRF targets.
	service.DialAddress = func(context.Context, string) (string, error) { return address, nil }
	request := EnrollRequest{Address: address, Code: code, Scope: Scope{Kind: "account", ID: account}}
	if _, err = service.Enroll(ctx, other, request, false); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("cross-account claim authorized: %v", err)
	}
	bad := request
	bad.Code = code[:len(code)-1] + "!"
	if _, err = service.Enroll(ctx, account, bad, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid code accepted: %v", err)
	}
	installs, err := service.Enroll(ctx, account, request, false)
	if err != nil {
		t.Fatalf("real helper claim: %v", err)
	}
	if len(installs) != 2 {
		t.Fatalf("dual-component claim returned %d nodes", len(installs))
	}
	defer func() {
		for _, i := range installs {
			store.SQL().ExecContext(ctx, `DELETE FROM paperboat.control_usage_verification_keys WHERE edge_node_id=$1`, i.NodeID)
			store.SQL().ExecContext(ctx, `DELETE FROM paperboat.selfhost_installations WHERE id=$1`, i.InstallationID)
			store.SQL().ExecContext(ctx, `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, i.NodeID)
		}
	}()
	for _, i := range installs {
		if i.ScopeKind != "account" || i.ScopeID != account {
			t.Fatal("wrong ownership")
		}
		var eligible, outsider bool
		if err = store.SQL().QueryRowContext(ctx, `SELECT paperboat.node_pool_eligible($1,$2,$3),paperboat.node_pool_eligible($1,$4,$3)`, i.NodeID, account, i.Capability, other).Scan(&eligible, &outsider); err != nil {
			t.Fatal(err)
		}
		// A claimed relay serves its owner at once; a claimed edge serves nobody until the workspace pairs its region
		// (SetEdgePair, covered by the edge pair tests): the workspace stays managed-only until then.
		if want := i.Capability == "relay"; eligible != want || outsider {
			t.Fatalf("%s scope eligibility owner=%v outsider=%v", i.Capability, eligible, outsider)
		}
		if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET node_generation=node_generation+1 WHERE id=$1`, i.NodeID); err != nil {
			t.Fatal(err)
		}
	}
	// Receipt retry must retain the original claim generation after runtime registration.
	retry, err := service.Enroll(ctx, account, request, false)
	if err != nil || len(retry) != 2 {
		t.Fatalf("durable same-owner receipt retry: %v", err)
	}
	claimOther := request
	claimOther.Scope = Scope{Kind: "account", ID: other}
	if _, err = service.Enroll(ctx, other, claimOther, false); !errors.Is(err, ErrUsed) {
		t.Fatalf("single-use owner fence: %v", err)
	}
	global := request
	global.Scope = Scope{Kind: "global"}
	if _, err = service.Enroll(ctx, account, global, false); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("customer claimed global node: %v", err)
	}
	if err = service.RemoveScoped(ctx, other, installs[0].InstallationID, false); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("outsider removal: %v", err)
	}
	if err = service.RemoveScoped(ctx, account, installs[0].InstallationID, false); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Enroll(ctx, account, request, false); !errors.Is(err, ErrRevoked) {
		var failure *requestNodeFailure
		if errors.As(err, &failure) {
			out, _ := os.ReadFile(helperLog)
			t.Logf("status %d cause %v; helper output:\n%s", failure.status, failure.cause, out)
		}
		t.Fatalf("removed claim resumed: %v", err)
	}
	// Removing a tunnel node revokes the key that signs its usage reports.
	for _, i := range installs {
		if i.Capability != "tunnel" {
			continue
		}
		if i.InstallationID != installs[0].InstallationID {
			if err = service.RemoveScoped(ctx, account, i.InstallationID, false); err != nil {
				t.Fatal(err)
			}
		}
		var active int
		if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.control_usage_verification_keys WHERE edge_node_id=$1 AND revoked_at IS NULL`, i.NodeID).Scan(&active); err != nil || active != 0 {
			t.Fatalf("removed node keeps %d usage keys: %v", active, err)
		}
	}
	// An operator's claim of a pbh install is Paperboat's own node: global, in the operator region named at install
	// (created on first use), and so one of the managed nodes the serving set, wildcard DNS and drains read.
	region := "gr" + strings.ToLower(randomIdentity()[:8])
	defer store.SQL().ExecContext(ctx, `DELETE FROM paperboat.operator_regions WHERE id=$1`, region)
	// A global edge cannot start without the route domains, which the install line's server names.
	address, code, _ = startPackagedHelper(t, binary, "93.184.216.37", JoinTarget{Region: region, Name: "Packaged", Node: &GlobalNode{TunnelDomain: "tunnel.example.test", RuntimeDomain: "runtime.example.test"}})
	service.DialAddress = func(context.Context, string) (string, error) { return address, nil }
	managed, err := service.Enroll(ctx, account, EnrollRequest{Address: address, Code: code, Scope: Scope{Kind: "global"}}, true)
	if err != nil || len(managed) != 2 {
		t.Fatalf("operator global claim: %v (%d nodes)", err, len(managed))
	}
	defer func() {
		for _, i := range managed {
			store.SQL().ExecContext(ctx, `DELETE FROM paperboat.control_usage_verification_keys WHERE edge_node_id=$1`, i.NodeID)
			store.SQL().ExecContext(ctx, `DELETE FROM paperboat.selfhost_installations WHERE id=$1`, i.InstallationID)
			store.SQL().ExecContext(ctx, `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, i.NodeID)
		}
	}()
	var enabled bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT enabled FROM paperboat.operator_regions WHERE id=$1`, region).Scan(&enabled); err != nil || !enabled {
		t.Fatalf("global claim did not create its enabled operator region: %v", err)
	}
	for _, i := range managed {
		var got string
		if err = store.SQL().QueryRowContext(ctx, `SELECT region_id FROM paperboat.managed_node_authority WHERE node_id=$1 AND retired_at IS NULL`, i.NodeID).Scan(&got); err != nil || got != region {
			t.Fatalf("global node %s is not a managed node of %s: %q %v", i.NodeID, region, got, err)
		}
	}
	for _, i := range installs {
		var n int
		if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.managed_node_authority WHERE node_id=$1`, i.NodeID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("account node counted as managed: %d %v", n, err)
		}
	}
}
