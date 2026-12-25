package selfhost

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// mainMachine is a machine an admin added, as installation.Machines.Join stores it.
func (f *enrollFixture) mainMachine(name, address, region string) string {
	public, _, _ := ed25519.GenerateKey(rand.Reader)
	id := installation.IDOf(public)
	f.exec(`INSERT INTO paperboat.installation_machines(machine_id,name,parts,public_key,address,version,node_region) VALUES($1,$2,'{node}',$3,$4,'1',$5)`, id, name, []byte(public), address, region)
	f.t.Cleanup(func() { f.exec(`DELETE FROM paperboat.installation_machines WHERE machine_id=$1`, id) })
	return id
}

func (f *enrollFixture) claimMachine(id string, node *fakeClaimNode) error {
	f.service.DialAddress = func(context.Context, string) (string, error) { return node.server.Listener.Addr().String(), nil }
	f.t.Cleanup(func() { f.forget(node) })
	return f.service.ClaimMachine(f.t.Context(), id, node.code())
}

func (f *enrollFixture) activeNodes(node *fakeClaimNode) (n int) {
	f.t.Helper()
	key, _ := publicKey(node.installationKey())
	if err := f.store.SQL().QueryRowContext(f.t.Context(), `SELECT count(*) FROM paperboat.selfhost_installations WHERE installation_public_key=$1 AND state='active'`, []byte(key)).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func refusedJoin(err error) bool { return errors.As(err, new(*JoinError)) }

// A main machine gets one node, where and as the server said, and the node goes with the machine.
func TestAMachineHasOneNodeOnPostgres(t *testing.T) {
	f := newEnrollFixture(t)
	operator := f.user("operator") // an account the audit log knows
	const address, region = "93.184.216.35", "machine-region"
	id := f.mainMachine("rack 1", address, region)
	node := newFakeClaimNode(t, "calls itself something", fakeRelay(region), fakeEdge(region))

	elsewhere := newFakeClaimNode(t, "other region", fakeRelay("another-region"), fakeEdge("another-region"))
	renamed := newFakeClaimNode(t, "other name", fakeRelay(region), fakeEdge(region))
	renamed.host = "helsinki-1.nodes.example.test"
	half := newFakeClaimNode(t, "half a node", fakeRelay(region))
	for _, wrong := range []*fakeClaimNode{elsewhere, renamed, half} {
		if err := f.claimMachine(id, wrong); !refusedJoin(err) || wrong.claims.Load() != 0 || f.activeNodes(wrong) != 0 {
			t.Fatalf("%s was claimed: %v", wrong.name, err)
		}
	}

	dialed := ""
	f.t.Cleanup(func() { f.forget(node) })
	f.service.DialAddress = func(_ context.Context, asked string) (string, error) {
		dialed = asked
		return node.server.Listener.Addr().String(), nil
	}
	for range 2 { // the same node may ask again
		if err := f.service.ClaimMachine(t.Context(), id, node.code()); err != nil {
			t.Fatal(err)
		}
	}
	if dialed != address+":7277" || f.activeNodes(node) != 2 {
		t.Fatalf("dialed %s, %d parts", dialed, f.activeNodes(node))
	}
	var name string
	key, _ := publicKey(node.installationKey())
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT min(name) FROM paperboat.selfhost_installations WHERE installation_public_key=$1`, []byte(key)).Scan(&name); err != nil || name != "rack 1" {
		t.Fatalf("the node is called %q: %v", name, err)
	}
	servers := func() (n int) {
		if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM paperboat.selfhost_servers WHERE scope_kind='global' AND name='rack 1' AND region=$1 AND address=$2`, region, address).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if servers() != 1 {
		t.Fatalf("the panel shows it %d times", servers())
	}
	second := newFakeClaimNode(t, "a second node", fakeRelay(region), fakeEdge(region))
	if err := f.claimMachine(id, second); !refusedJoin(err) || f.activeNodes(second) != 0 || f.activeNodes(node) != 2 {
		t.Fatalf("a second node: %v", err)
	}
	f.service.DialAddress = func(context.Context, string) (string, error) {
		t.Error("a machine with a node had another one asked")
		return "", ErrUnreachable
	}
	if err := f.service.ClaimMachine(t.Context(), id, second.code()); !errors.Is(err, errMachineNode) {
		t.Fatalf("a second node: %v", err)
	}
	neighbour := f.mainMachine("rack 1b", address, region)
	if err := f.claimMachine(neighbour, second); !errors.Is(err, errAddressTaken) || f.activeNodes(second) != 0 {
		t.Fatalf("two nodes at one address: %v", err)
	}

	if err := f.service.RemoveMachine(t.Context(), operator, id); err != nil {
		t.Fatal(err)
	}
	if f.activeNodes(node) != 0 || servers() != 0 {
		t.Fatal("the node outlived its machine")
	}
	if err := f.claimMachine(id, second); !errors.Is(err, ErrMachineNotFound) || f.activeNodes(second) != 0 {
		t.Fatalf("a removed machine had a node claimed: %v", err)
	}
	if err := f.service.RemoveMachine(t.Context(), operator, id); !errors.Is(err, ErrMachineNotFound) {
		t.Fatalf("removed twice: %v", err)
	}
}

// A machine removed while its node is being claimed leaves no node behind, and a try that failed does not block the next one.
func TestRemovingAMachineEndsItsClaimOnPostgres(t *testing.T) {
	f := newEnrollFixture(t)
	operator := f.user("operator")
	const region = "machine-region"
	id := f.mainMachine("rack 2", "93.184.216.35", region)
	failed := newFakeClaimNode(t, "failed", fakeRelay(region), fakeEdge(region))
	documents := f.service.TrustDocuments
	f.service.TrustDocuments = func(context.Context) ([]byte, []byte, error) { return nil, nil, errors.New("no documents") }
	if err := f.claimMachine(id, failed); err == nil {
		t.Fatal("claimed without documents")
	}
	f.service.TrustDocuments = documents
	other, neighbour := newFakeClaimNode(t, "other", fakeRelay(region), fakeEdge(region)), f.mainMachine("rack 3", "93.184.216.35", region)
	if err := f.claimMachine(neighbour, other); err != nil || f.activeNodes(failed) != 2 {
		t.Fatalf("another machine's claim: %v, %d parts of the unfinished node", err, f.activeNodes(failed))
	}
	if err := f.service.RemoveMachine(t.Context(), operator, neighbour); err != nil {
		t.Fatal(err)
	}
	next := newFakeClaimNode(t, "next", fakeRelay(region), fakeEdge(region))
	f.service.TrustDocuments = func(ctx context.Context) ([]byte, []byte, error) { // after the node is stored, before it is claimed
		if err := f.service.RemoveMachine(ctx, operator, id); err != nil {
			t.Error(err)
		}
		return documents(ctx)
	}
	if err := f.claimMachine(id, next); err == nil {
		t.Fatal("the claim of a removed machine succeeded")
	}
	if f.activeNodes(failed) != 0 || f.activeNodes(next) != 0 {
		t.Fatalf("left behind: %d and %d", f.activeNodes(failed), f.activeNodes(next))
	}
}

// A machine that says another address while its node is claimed does not get that node.
func TestAMovedMachineEndsItsClaimOnPostgres(t *testing.T) {
	f := newEnrollFixture(t)
	const region = "machine-region"
	id := f.mainMachine("rack 4", "93.184.216.35", region)
	node := newFakeClaimNode(t, "moved", fakeRelay(region), fakeEdge(region))
	documents := f.service.TrustDocuments
	f.service.TrustDocuments = func(ctx context.Context) ([]byte, []byte, error) {
		f.exec(`UPDATE paperboat.installation_machines SET address='93.184.216.36' WHERE machine_id=$1`, id)
		return documents(ctx)
	}
	if err := f.claimMachine(id, node); !errors.Is(err, errMachineSetup) {
		t.Fatalf("claimed at the old address: %v", err)
	}
}

func TestOneAddressHasManySpellings(t *testing.T) {
	for _, pair := range [][2]string{{"2001:db8::1", "2001:0db8:0:0::1"}, {"10.0.0.7", "::ffff:10.0.0.7"}, {"Node.example.test", "node.example.test"}} {
		if !sameHost(pair[0], pair[1]) {
			t.Errorf("%s is not %s", pair[0], pair[1])
		}
	}
	if sameHost("10.0.0.7", "10.0.0.8") || sameHost("a.example.test", "b.example.test") {
		t.Error("two hosts are one")
	}
}
