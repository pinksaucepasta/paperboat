//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	runtimeconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
)

// Turning managed SSH off ends the open sessions at once, on the running worker and on one an update replaced; they ran on
// until the signed network was read again (25 s, or 25 min when that event was lost). Turned on again, SSH works again.
func TestTurningSSHOffEndsOpenSessions(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		t.Run(map[bool]string{false: "running worker", true: "replaced worker"}[replaced], func(t *testing.T) {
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
			root := t.TempDir()
			policyFile := filepath.Join(root, "machine-capabilities.json")
			worker := newMachineCapabilityController(nil)
			worker.Persist(policyFile, 1)
			host, err := NewHost(t.Context(), HostConfig{Runtime: runtimeconfig.Config{StateRoot: root, Version: "test", Limits: runtimeconfig.DefaultLimits, Resources: runtimeconfig.DefaultResources}, ListenAddress: "127.0.0.1:0", WorkspaceRoot: root, MachineID: "machine_test", InboxPath: func() (string, error) { return root, nil }}, HostDependencies{Authorizer: func(string) (server.Authorizer, error) { return hostAuthorizer{}, nil }, SessionLauncherFactory: machineTestLauncherFactory, ManagedSSH: ssh, Capabilities: worker})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = host.Shutdown(context.Background()) })
			worker.SetReconciler(host.reconcileMachineCapabilities)
			applySSHSelection(t, worker, true)
			told := worker // whom the server tells the policy
			if replaced {
				ended := make(chan struct{})
				close(ended)
				observation := &runtimeObservationService{sender: &runtimeObservationSender{capabilitiesController: worker}, timeout: time.Second, cancel: func() {}, done: ended}
				observation.Retire(t.Context())
				t.Cleanup(func() { _ = observation.Shutdown(context.Background()) })
				told = newMachineCapabilityController(nil)
				told.Persist(policyFile, 1)
			}

			peer := &productionNativePeerService{config: productionNativePeerConfig{ssh: ssh}}
			message := []byte("SSH-2.0-paperboat-test\r\n")
			open := func() (net.Conn, bool) {
				client, stream := net.Pipe()
				t.Cleanup(func() { _ = client.Close() })
				go func() {
					defer stream.Close()
					_, _ = peer.serveSSH(t.Context(), streamauth.Header{Consumer: "ssh"}, stream)
				}()
				_ = client.SetDeadline(time.Now().Add(2 * time.Second))
				go func() { _, _ = client.Write(message) }()
				got := make([]byte, len(message))
				_, err := io.ReadFull(client, got)
				return client, err == nil && string(got) == string(message)
			}
			session, ok := open()
			if !ok {
				t.Fatal("no session while SSH is on")
			}
			_ = session.SetDeadline(time.Now().Add(2 * time.Second))
			applySSHSelection(t, told, false)
			if _, err := io.Copy(io.Discard, session); errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatal("the open session outlived SSH by 2 s")
			}
			if _, ok := open(); ok {
				t.Fatal("a new session opened while SSH is off")
			}
			applySSHSelection(t, told, true)
			for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				if _, ok := open(); ok {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("no new session after SSH was turned on again")
				}
			}
		})
	}
}
