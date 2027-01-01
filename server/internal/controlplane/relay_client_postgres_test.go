package controlplane

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/relay/derpquic"
	"github.com/pinksaucepasta/paperboat/relay/nodelifecycle"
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
	n := newRelaySubjectsNode(t, "relay_client")
	const credential = "relay-client-node-credential-0123456789"
	n.service.SetNodeCredentials(relayCredential{credential: credential, node: n.id}) // a relay has its node's own credential
	server := httptest.NewTLSServer(n.service.Handler())
	t.Cleanup(server.Close)
	client, err := nodelifecycle.New(nodelifecycle.Config{URL: server.URL, HTTP: server.Client(), Credential: credential,
		NodeID: n.id, ExpectedGeneration: uint64(n.generation), StatePath: filepath.Join(t.TempDir(), "state"),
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
	relay, err := derpquic.NewServer(derpquic.Verifier{Issuer: "test", NodeID: n.id, NodeGeneration: lease.Generation, ProcessEpoch: lease.ProcessEpoch, Keys: map[string]ed25519.PublicKey{"test": public}})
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
