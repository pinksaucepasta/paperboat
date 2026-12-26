package selfhost

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"sync"
	"syscall"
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

// A new machine's node takes the next free number in its region (by NodePrefix), concurrent allocations never collide,
// an open panel install line cannot take a number held by an unclaimed machine, gaps are reused, and an existing node
// keeps its old random host.
func TestMachineNodeNumberingOnPostgres(t *testing.T) {
	f := newEnrollFixture(t)
	operator, region := f.operator(), f.globalRegion()
	f.exec(`UPDATE paperboat.operator_regions SET display_name='Main Hub' WHERE id=$1`, region)
	const domain = "nodes.example.test"
	f.service.Names = &NodeNames{DB: f.service.database, Domain: domain, Publisher: &recordedNames{published: map[string][]string{}, reconciled: map[string][]string{}}}
	f.service.PortProbeDial = func(context.Context, string, string) (net.Conn, error) { return nil, syscall.ECONNREFUSED }

	// Existing claimed node with a random suffix keeps its host and does not block -1.
	legacyID := f.mainMachine("old-host", "93.184.216.34", region)
	legacy := newFakeClaimNode(t, "old-host", fakeRelay(region), fakeEdge(region))
	legacyHost := "main-hub-bf34a369." + domain
	legacyKey, _ := publicKey(legacy.installationKey())
	f.exec(`UPDATE paperboat.installation_machines SET node_public_key=$2 WHERE machine_id=$1`, legacyID, []byte(legacyKey))
	legacyNode := "node_" + randomIdentity()
	f.exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,state,ready,region,failure_domain,roles,transports,capacity_observed_at,registry_expires_at)
 VALUES($1,$1,'1.0','epoch',$2,443,444,'registered',false,$3,'rack',ARRAY['relay'],ARRAY['derp_quic','derp_wss'],now(),now())`, legacyNode, legacyHost, region)
	f.exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$1,$2,$2,'\x00','old-host','relay','global','global',$1,true)`, legacyNode, []byte(legacyKey))
	t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.selfhost_installations WHERE id=$1`, legacyNode)
		f.exec(`DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, legacyNode)
	})

	txLegacy, err := f.store.SQL().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := f.service.NextMachineHost(t.Context(), txLegacy, region, legacyID)
	_ = txLegacy.Rollback()
	if err != nil || kept != legacyHost {
		t.Fatalf("existing node host = %q, err = %v; want %q", kept, err, legacyHost)
	}

	// Two new machines allocating concurrently in the same region get distinct numbers -1 and -2.
	firstID := f.mainMachine("anvit", "93.184.216.35", region)
	secondID := f.mainMachine("second", "93.184.216.36", region)
	ids := []string{firstID, secondID}
	hosts := make([]string, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			<-start
			tx, err := f.store.SQL().BeginTx(t.Context(), nil)
			if err != nil {
				errs[i] = err
				return
			}
			host, err := f.service.NextMachineHost(t.Context(), tx, region, id)
			if err != nil {
				_ = tx.Rollback()
				errs[i] = err
				return
			}
			errs[i] = tx.Commit()
			hosts[i] = host
		}(i, id)
	}
	close(start)
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("concurrent NextMachineHost errors: %v", errs)
	}
	byHost := map[string]string{hosts[0]: ids[0], hosts[1]: ids[1]}
	oneID, twoID := byHost["main-hub-1."+domain], byHost["main-hub-2."+domain]
	if oneID == "" || twoID == "" || oneID == twoID {
		t.Fatalf("concurrent hosts = %v; want main-hub-1 and main-hub-2", hosts)
	}

	// A panel install line cannot take the ID held by an unclaimed machine.
	if _, _, err := f.service.CreateJoin(t.Context(), operator, Scope{}, region, "1", "panel", true); !errors.Is(err, ErrServerExists) {
		t.Fatalf("CreateJoin for main-hub-1 succeeded or gave wrong error: %v", err)
	}

	// Claiming the machine assigned -1 stores slug main-hub-1 and keeps its host name as its display name.
	oneNode := newFakeClaimNode(t, "anvit", fakeRelay(region), fakeEdge(region))
	oneNode.host = "main-hub-1." + domain
	if err := f.claimMachine(oneID, oneNode); err != nil {
		t.Fatal(err)
	}
	var slug, name string
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT slug,name FROM paperboat.selfhost_servers WHERE scope_kind='global' AND region=$1 AND slug='main-hub-1'`, region).Scan(&slug, &name); err != nil || slug != "main-hub-1" {
		t.Fatalf("server row = (%q, %q), err = %v; want slug main-hub-1", slug, name, err)
	}
	wantName := "anvit"
	if oneID == secondID {
		wantName = "second"
	}
	if name != wantName {
		t.Fatalf("server name = %q, want %q", name, wantName)
	}

	// Removing the -2 machine leaves a gap when main-hub-3 exists; the next machine takes main-hub-2.
	if err := f.service.RemoveMachine(t.Context(), operator, twoID); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address) VALUES($1,'global','global','main-hub-3','three',$2,'93.184.216.38')`, "srv_"+randomIdentity(), region)
	thirdID := f.mainMachine("third", "93.184.216.37", region)
	txThird, err := f.store.SQL().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	thirdHost, err := f.service.NextMachineHost(t.Context(), txThird, region, thirdID)
	_ = txThird.Rollback()
	if err != nil || thirdHost != "main-hub-2."+domain {
		t.Fatalf("gap fill host = %q, err = %v; want main-hub-2.%s", thirdHost, err, domain)
	}
}
