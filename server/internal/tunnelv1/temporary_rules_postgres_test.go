package tunnelv1

import (
	"crypto/sha256"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// A temporary tunnel has exactly one route and lives with its lease: everything only a lasting tunnel takes is refused.
func TestTemporaryTunnelKeepsItsOneRouteOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	account, host := f.accounts[0], "mch_trk07_primary_"+f.suffix
	id := "tunnel_temporary_" + f.suffix
	leased := testutil.LeasedTunnel{ID: id, Host: testutil.EndpointLabel(testutil.EndpointID(id)) + ".tunnels.example.test", Account: account, Machine: host, Ready: true}
	leased.Insert(t, f.database.SQL())
	second := trk07RouteInput(f, account, host, id, "route_second_"+f.suffix, "second", "second-"+f.suffix+".example.test")
	same := trk07RouteInput(f, account, host, id, leased.Route(), "renamed", "renamed-"+f.suffix+".example.test")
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
