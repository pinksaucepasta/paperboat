package peersessions

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

// The change signal was one sum of topic and relay revocation generations. A removed machine's identity row goes with it,
// so a revocation could add exactly what the removal took away: the signal stayed the same and an instance with a lagging
// listener kept its cached document, revoked peer included.
func TestARemovedIdentityCannotHideARevocationOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	revoke := `UPDATE paperboat.user_machines SET state='disconnected',seat_state='released',online=false,revoked_at=now() WHERE id=$1`
	remove := `DELETE FROM paperboat.user_machines WHERE id=$1` // cascades to its identity
	for _, c := range []struct {
		name    string
		prepare func(*basisFixture)
		// gone is the peer that must disappear from asking's configuration, removed the machine whose identity goes.
		roles  func(*basisFixture) (asking, gone, removed string)
		change func(f *basisFixture, exec func(string, ...any))
	}{
		{"a machine is revoked and removed", func(*basisFixture) {},
			func(f *basisFixture) (string, string, string) { return f.endpoints[3], f.endpoints[1], f.endpoints[1] },
			func(f *basisFixture, exec func(string, ...any)) {
				exec(revoke, f.endpoints[1])
				exec(remove, f.endpoints[1])
			}},
		{"a client signs out while a machine revoked earlier is removed", func(f *basisFixture) { f.exec(revoke, f.endpoints[2]) },
			func(f *basisFixture) (string, string, string) { return f.endpoints[0], f.endpoints[3], f.endpoints[2] },
			func(f *basisFixture, exec func(string, ...any)) {
				exec(`UPDATE paperboat.cli_client_sessions SET state='revoked',revoked_at=now() WHERE id=$1`, f.endpoints[3])
				exec(remove, f.endpoints[2])
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newBasisFixture(t, ctx, 3, 1, 0)
			c.prepare(f)
			asking, gone, removed := c.roles(f)
			// oldSum is the former signal.
			oldSum := func(q interface {
				QueryRowContext(context.Context, string, ...any) *sql.Row
			}) (n int64) {
				t.Helper()
				if err := q.QueryRowContext(ctx, `SELECT
 coalesce((SELECT sum(generation) FROM paperboat.account_topic_generations WHERE account_id=$1 AND topic IN ('peer_network','inventory')),0)::bigint
 + coalesce((SELECT sum(relay_revocation_generation) FROM paperboat.peer_network_identities WHERE user_id=$1),0)::bigint`, f.account).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			// What the change does to the sum, measured and rolled back; the removed identity's generation is then raised by it.
			tx, err := f.store.SQL().BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			before := oldSum(tx)
			c.change(f, func(query string, args ...any) {
				if _, err := tx.ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			})
			delta := oldSum(tx) - before
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			f.exec(`UPDATE paperboat.peer_network_identities SET relay_revocation_generation=relay_revocation_generation+$2,config_generation=config_generation+$2 WHERE endpoint_id=$1`, removed, delta)

			names := func(service *NetworkService, signed *peernetwork.Configuration) bool {
				t.Helper()
				if _, err := service.Configuration(ctx, f.request(asking)); err != nil {
					t.Fatal(err)
				}
				for _, p := range signed.Peers {
					if p.Identity.EndpointID == gone {
						return true
					}
				}
				return false
			}
			instance := func() (*NetworkService, *peernetwork.Configuration) {
				t.Helper()
				signed := &peernetwork.Configuration{}
				service, err := NewNetworkService(f.store, meshTestSigner{claims: signed}, "https://issuer.example.test")
				if err != nil {
					t.Fatal(err)
				}
				return service, signed
			}
			lagging, laggingSigned := instance()
			lagging.cache.reset(true) // attached, and no notification ever arrives
			if !names(lagging, laggingSigned) {
				t.Fatalf("%s is not a peer before the change", gone)
			}
			before = oldSum(f.store.SQL())
			c.change(f, f.exec)
			if after := oldSum(f.store.SQL()); after != before {
				t.Fatalf("the old sum moved from %d to %d: the case under test did not happen", before, after)
			}
			if names(lagging, laggingSigned) {
				t.Error("the lagging instance's cached document still names the revoked peer")
			}
			// Without a cache only the shared mesh stored in the database (built_signal) can be stale; its entries are
			// filtered by the live members (accountBasis), which refused the peer with the old sum too.
			fresh, freshSigned := instance()
			if names(fresh, freshSigned) {
				t.Error("an instance without a cache still names the revoked peer")
			}
		})
	}
}
