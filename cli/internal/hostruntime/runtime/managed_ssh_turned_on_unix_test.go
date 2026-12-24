//go:build darwin || linux

package runtime

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	runtimeconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
)

// heldCASetClient answers the scripted CA sets, each once the test lets it go.
type heldCASetClient struct {
	scriptedCASetClient
	asked, release chan struct{}
}

func (c *heldCASetClient) ManagedSSHUserCAs(ctx context.Context, machine, credential string, generation uint64, proof []byte) (clientapi.ManagedSSHUserCAs, error) {
	c.asked <- struct{}{}
	<-c.release
	return c.scriptedCASetClient.ManagedSSHUserCAs(ctx, machine, credential, generation, proof)
}

// A pb ssh right after SSH was turned on again works: the machine asks for the revoked list and the keys at once, not at
// its next tick (an hour here), and the stream waits for them. Nobody is admitted on the list from before.
func TestSSHTurnedOnAgainWaitsForTheCurrentKeys(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { defer connection.Close(); _, _ = io.Copy(connection, connection) }()
		}
	}()
	ssh, err := managedssh.NewHost(managedssh.HostConfig{ProbeTimeout: time.Second, DialTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ssh.ReconcileTarget(t.Context(), 1, uint16(listener.Addr().(*net.TCPAddr).Port)); err != nil {
		t.Fatal(err)
	}
	home, ca := managedSSHRuntimeTestHome(t), managedSSHTestPublicKey(t)
	client := &heldCASetClient{asked: make(chan struct{}, 2), release: make(chan struct{}, 2), scriptedCASetClient: scriptedCASetClient{tokens: []string{
		signTestCASet([]string{ca}, []string{"paperboat:user_a:back:machine_1"}, 2),
		signTestCASet([]string{ca}, []string{"paperboat:user_a:gone:machine_1"}, 3),
	}}}
	caSets := testManagedSSHCASets(t)
	gate := newMachineCapabilityController(nil)
	service := &managedSSHService{host: ssh, gate: gate, interval: time.Hour, timeout: 10 * time.Second,
		cleanup: func(context.Context) error {
			_, err := reconcilePlatformAuthorizedKeys(home, uint32(os.Getuid()), nil)
			return err
		},
		initialize: func(context.Context) (Service, error) {
			return &managedSSHKeyReconciler{host: ssh, caSets: caSets, client: client, identity: &refreshingManagedSSHIdentity{}, registration: testCASetRegistration, workerGeneration: 9, publicKeys: []string{"ssh-ed25519 AAAA host"}, home: home, ownerUID: uint32(os.Getuid()), interval: time.Hour, timeout: 10 * time.Second}, nil
		}}
	root := t.TempDir()
	host, err := NewHost(t.Context(), HostConfig{Runtime: runtimeconfig.Config{StateRoot: root, Version: "test", Limits: runtimeconfig.DefaultLimits, Resources: runtimeconfig.DefaultResources}, ListenAddress: "127.0.0.1:0", WorkspaceRoot: root, MachineID: "machine_test", InboxPath: func() (string, error) { return root, nil }}, HostDependencies{Authorizer: func(string) (server.Authorizer, error) { return hostAuthorizer{}, nil }, SessionLauncherFactory: machineTestLauncherFactory, ManagedSSH: ssh, ManagedSSHService: service, Capabilities: gate})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Shutdown(context.Background()) })
	gate.SetReconciler(host.reconcileMachineCapabilities)
	applySSHSelection(t, gate, true)
	client.release <- struct{}{}
	if err := host.StartStable(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-client.asked
	waitSSHHealth(t, service, health.Ready, "")

	peer := &productionNativePeerService{config: productionNativePeerConfig{ssh: ssh}}
	// open reports the first bytes a session of this CLI login gets: its own echo, or the refusal.
	open := func(session string) <-chan error {
		local, stream := net.Pipe()
		t.Cleanup(func() { _ = local.Close() })
		go func() {
			defer stream.Close()
			ctx := managedssh.WithPeer(t.Context(), managedssh.Peer{AccountID: "user_a", EndpointID: session})
			_, _ = peer.serveSSH(ctx, streamauth.Header{Consumer: "ssh"}, stream)
		}()
		go func() { _, _ = io.WriteString(local, "SSH-2.0-paperboat-test\r\n") }()
		answered := make(chan error, 1)
		go func() { answered <- managedssh.ReadServerStart(bufio.NewReader(local)) }()
		return answered
	}
	answer := func(what string, answered <-chan error) error {
		t.Helper()
		select {
		case err := <-answered:
			return err
		case <-time.After(8 * time.Second):
			t.Fatalf("%s: no answer", what)
			return nil
		}
	}
	noAccess := func(err error) bool {
		var refused *managedssh.RefusedError
		return errors.As(err, &refused) && refused.Reason == managedssh.RefusedNoAccess
	}
	if err := answer("before", open("gone")); err != nil {
		t.Fatalf("a session before SSH was turned off: %v", err)
	}
	if err := answer("before", open("back")); !noAccess(err) {
		t.Fatalf("a revoked session before SSH was turned off: %v", err)
	}

	applySSHSelection(t, gate, false)
	applySSHSelection(t, gate, true)
	back, gone := open("back"), open("gone")
	select {
	case <-client.asked:
	case <-time.After(5 * time.Second):
		t.Fatal("SSH was turned on and the machine did not ask for its keys")
	}
	select {
	case err := <-back:
		t.Fatalf("answered before the current list arrived: %v", err)
	case err := <-gone:
		t.Fatalf("answered before the current list arrived: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	client.release <- struct{}{}
	if err := answer("back", back); err != nil {
		t.Fatalf("the session whose access came back: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(home, ".ssh", "authorized_keys")); err != nil || !bytes.Contains(raw, []byte(ca)) {
		t.Fatalf("admitted without the keys sshd needs: %v", err)
	}
	if err := answer("gone", gone); !noAccess(err) {
		t.Fatalf("the session whose access is gone: %v", err)
	}
}

// All workers of a machine share one key file: neither the late cleanup of a retired one nor a set older than the newest
// worker's changes it.
func TestALateWorkerLeavesTheNewestKeys(t *testing.T) {
	policy := filepath.Join(t.TempDir(), "machine-capabilities.json")
	retired, newest := newMachineCapabilityController(nil), newMachineCapabilityController(nil)
	retired.Persist(policy, 1)
	applySSHSelection(t, retired, true)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	retired.follow(ended, time.Hour)
	newest.Persist(policy, 1)
	caSets := testManagedSSHCASets(t)
	caSets.policyOn = retired.managedSSHOn
	removed := func() (gone bool) {
		if err := caSets.removeWhileOff(t.Context(), func() error { gone = true; return nil }); err != nil {
			t.Fatal(err)
		}
		return gone
	}
	applySSHSelection(t, newest, false)
	if !removed() {
		t.Fatal("the keys stay although SSH is off")
	}
	set := func(version uint64) *managedSSHCASet {
		return &managedSSHCASet{CASetClaims: testCASetClaims(nil, nil, version)}
	}
	if err := caSets.replace(t.Context(), set(2), func() error { t.Fatal("wrote keys while SSH is off"); return nil }); !errors.Is(err, errManagedSSHTurnedOff) {
		t.Fatalf("keys while SSH is off: %v", err)
	}
	applySSHSelection(t, newest, true)
	if removed() {
		t.Fatal("a late cleanup deleted the keys although SSH is on again")
	}
	if _, err := caSets.accept(t.Context(), signTestCASet([]string{managedSSHTestPublicKey(t)}, nil, 2), testCASetRegistration); err != nil {
		t.Fatal(err)
	}
	if err := caSets.replace(t.Context(), set(1), func() error { t.Fatal("wrote an older set"); return nil }); err == nil {
		t.Fatal("an older set was accepted")
	}
	written := false
	if err := caSets.replace(t.Context(), set(2), func() error { written = true; return nil }); err != nil || !written {
		t.Fatalf("the newest set: written=%t, %v", written, err)
	}
}
