// Here and not beside the handlers: a test that imports another module of ours may only live under server/ee, since the
// core server is built and vetted without the other modules (tools/check_server_core.py).
package ee

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/shared/derpquic"
	"github.com/pinksaucepasta/paperboat/shared/nodelifecycle"
)

type relayCredential struct{ credential, node string }

func (c relayCredential) RuntimeNode(_ context.Context, bearer string) (string, error) {
	if bearer != c.credential {
		return "", nil
	}
	return c.node, nil
}
func (c relayCredential) RuntimeCredential(context.Context, string) (string, error) {
	return c.credential, nil
}
func (c relayCredential) IsSelfHosted(context.Context, string) (bool, error) { return false, nil }

// The relay's own client against the server's own routes: the server refuses a field it does not know, so anything the
// relay starts to send without a receiver fails here.
func TestRelayClientAgainstServerRoutesPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to an isolated *_test database")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	unique := fmt.Sprint(time.Now().UnixNano())
	node, credential := "relay_client_node_"+unique, "relay-client-node-credential-0123456789"
	now := time.Now().UTC()
	if _, err := store.SQL().ExecContext(t.Context(), `INSERT INTO control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,state,ready,last_heartbeat_at,node_generation,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at) VALUES($1,'default','v1',$2,'relay.example.test',443,444,'ready',true,$3,1,'hel','hel-a',ARRAY['relay'],ARRAY['derp_quic'],0,$3,$4)`,
		node, "relay_client_epoch_"+unique, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM control_tunnel_nodes WHERE id=$1`, node)
	})
	_, signing, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := mint.New([]mint.Key{{ID: "k1", PrivateKey: signing}}, "k1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	service := controlplane.NewEdgeService(store, "relay-client-shared-credential-0123456789")
	service.SetSigner(signer)
	service.SetNodeCredentials(relayCredential{credential: credential, node: node}) // a relay has its node's own credential
	server := httptest.NewTLSServer(service.Handler())
	t.Cleanup(server.Close)
	client, err := nodelifecycle.New(nodelifecycle.Config{URL: server.URL, HTTP: server.Client(), Credential: credential,
		NodeID: node, ExpectedGeneration: 1, StatePath: filepath.Join(t.TempDir(), "state"),
		Version: "2027.01.01.1", ServingSPKISHA256: "sha256:" + "0000000000000000000000000000000000000000000000000000000000000000"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	lease, err := client.Start(ctx)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	relay, err := derpquic.NewServer(derpquic.Verifier{Issuer: "test", NodeID: node, NodeGeneration: lease.Generation, ProcessEpoch: lease.ProcessEpoch, Keys: map[string]ed25519.PublicKey{"test": public}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = relay.Close() })
	// The first observation sends the subjects, the next their digest and the accounts' demand, the last a drain.
	for i, draining := range []bool{false, false, true} {
		if err := client.Observe(ctx, relay, draining); err != nil {
			t.Fatalf("observation %d: %v", i+1, err)
		}
	}
}
