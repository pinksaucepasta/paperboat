//go:build windows

package runtime

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatetunnelproxy"
)

// windowsRegressionAccessSource is intentionally inert. The PAC failure is
// injected before AccessService can bind a listener, so this test exercises
// only hostd lifecycle ownership and never opens a network connection.
type windowsRegressionAccessSource struct{}

func (windowsRegressionAccessSource) Snapshot(context.Context) ([]privatetunnelproxy.AccessRoute, error) {
	return nil, nil
}

func (windowsRegressionAccessSource) Open(context.Context, string) (io.ReadWriteCloser, error) {
	return nil, errors.New("access source must not be opened during PAC startup")
}

type windowsRegressionPAC struct {
	recoverErr error
}

func (p windowsRegressionPAC) Refresh(context.Context, string) error { return nil }
func (p windowsRegressionPAC) Recover(context.Context) error         { return p.recoverErr }
func (windowsRegressionPAC) Install(context.Context, string) error {
	return errors.New("PAC install must not be reached after recovery failure")
}
func (windowsRegressionPAC) Remove(context.Context) error { return nil }

// TestWindowsPACFailureLeavesOwnerSessionLeasesUsable protects the failure
// boundary that was broken on Windows test machine: an interactive-user PAC failure is
// optional in a LocalSystem hostd process and must not tear down the temporary tunnel
// owner-session manager. Shutdown still closes the manager and rejects later
// acquisition.
func TestWindowsPACFailureLeavesOwnerSessionLeasesUsable(t *testing.T) {
	runtimeDone := make(chan struct{})
	owners, err := tunnellease.NewRuntimeOwnerSessionRegistry(tunnellease.RuntimeOwnerSessionRegistryConfig{
		MachineID: "machine_windows_regression", RuntimeDone: runtimeDone,
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerLeases, err := tunnellease.NewOwnerSessionLeaseManager(tunnellease.OwnerSessionLeaseManagerConfig{
		MachineID: "machine_windows_regression", ControlToken: "local-control-token", Registry: owners,
		Random: bytes.NewReader(bytes.Repeat([]byte{0x41}, 64)),
	})
	if err != nil {
		t.Fatal(err)
	}
	privateAccess, err := privatetunnelproxy.NewAccessService(privatetunnelproxy.AccessServiceConfig{
		Proxy:        privatetunnelproxy.AccessProxyConfig{Source: windowsRegressionAccessSource{}},
		Configurator: windowsRegressionPAC{recoverErr: errors.New("interactive user registry unavailable")},
	})
	if err != nil {
		t.Fatal(err)
	}
	assembly := &productionLeaseAssembly{
		privateAccess: privateAccess,
		owners:        owners,
		ownerLeases:   ownerLeases,
		runtimeDone:   runtimeDone,
	}

	if err := assembly.Start(context.Background()); err != nil {
		t.Fatalf("optional Windows PAC failure stopped temporary tunnel assembly: %v", err)
	}
	lease, err := ownerLeases.Acquire(tunnellease.OwnerSessionLeaseRequest{
		Target: tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:8080"},
	}, "tunnel-owner-regression-1")
	if err != nil {
		t.Fatalf("owner-session acquisition after isolated PAC failure: %v", err)
	}
	if lease.ID == "" || lease.OwnerSessionID == "" {
		t.Fatalf("incomplete owner-session lease: %#v", lease)
	}

	if err := assembly.Shutdown(context.Background()); err != nil {
		t.Fatalf("assembly shutdown: %v", err)
	}
	if _, err := ownerLeases.Acquire(tunnellease.OwnerSessionLeaseRequest{
		Target: tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:8080"},
	}, "tunnel-owner-regression-2"); !errors.Is(err, tunnellease.ErrOwnerSessionLeaseLost) {
		t.Fatalf("acquisition after assembly shutdown = %v, want owner-session lease lost", err)
	}
}
