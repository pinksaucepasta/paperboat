package peersessions

import (
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

// Two server instances on one database. A machine is revoked; the daemon woken by one instance asks the other, whose
// LISTEN session has not delivered the notification (yet, or ever: a connection lost without an error). It answered from
// its cached document, revoked machine included, and the daemon, now "caught up", kept that until its idle renewal.
func TestConfigurationFromAnInstanceWhoseListenerLagsHasNoRevokedPeerOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	f := newBasisFixture(t, ctx, 2, 1, 1)
	var signed peernetwork.Configuration
	lagging, err := NewNetworkService(f.store, meshTestSigner{claims: &signed}, "https://issuer.example.test")
	if err != nil {
		t.Fatal(err)
	}
	lagging.cache.reset(true) // attached, and no notification ever arrives
	machine, cli := f.endpoints[0], f.endpoints[2]
	names := func(asking, wanted string) bool {
		t.Helper()
		if _, err := lagging.Configuration(ctx, f.request(asking)); err != nil {
			t.Fatal(err)
		}
		for _, p := range signed.Peers {
			if p.Identity.EndpointID == wanted {
				return true
			}
		}
		return false
	}
	revoke := `UPDATE paperboat.user_machines SET state='disconnected',seat_state='released',online=false,revoked_at=now() WHERE id=$1`
	for _, peer := range []string{f.endpoints[1], f.hosts[0]} { // the account's own machine, and a team's
		for range 2 { // the second answer comes from the cached policy document
			if !names(cli, peer) {
				t.Fatalf("%s is not a peer before its revocation", peer)
			}
		}
		f.exec(revoke, peer)
		if names(cli, peer) {
			t.Errorf("the lagging instance still names %s after its revocation", peer)
		}
	}
	// A client signed out: the machine must lose that peer too.
	if !names(machine, cli) {
		t.Fatal("the client is not a peer of the machine")
	}
	f.exec(`UPDATE paperboat.cli_client_sessions SET state='revoked',revoked_at=now() WHERE id=$1`, cli)
	if names(machine, cli) {
		t.Error("the lagging instance still names the signed-out client")
	}
	// Nothing changed since: the document is reused.
	hits := lagging.cache.hits
	if names(machine, cli); lagging.cache.hits != hits+1 {
		t.Error("an unchanged account was built again")
	}
}
