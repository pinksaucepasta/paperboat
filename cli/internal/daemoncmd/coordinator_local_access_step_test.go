package daemoncmd

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

// pb doctor names the failed local access step and its cause on every OS. A fresh Mac said only "a local access
// step failed (internal, errorString)": the failure had no step and its cause was a bare errors.New.
func TestLocalAccessFailuresNameTheirStepAndCause(t *testing.T) {
	cleanup := coordinatorOperationFailure("route_cleanup", errors.New("close"))
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"unnamed failure":      {localAccessStepped(errors.New("guard said no")), "the reconcile step failed (internal, errorString)"},
		"named keeps its step": {localAccessStepped(coordinatorOperationFailure("native_listener", errors.New("x"))), "the native listener step failed ("},
		"reason beside cleanup": {coordinatorFailure("reconciliation failed",
			localAccessStepped(coordinatorOperationFailure("machine_names", localAccessReason("two machines in the snapshot share one name"))), cleanup),
			"the machine names step failed (two machines in the snapshot share one name)"},
		"unnamed beside cleanup": {coordinatorFailure("reconciliation failed", localAccessStepped(errors.New("x")), cleanup), "the reconcile step failed ("},
	} {
		t.Run(name, func(t *testing.T) {
			if got := localdaemon.LocalAccessCause(c.err); !strings.HasPrefix(got, c.want) {
				t.Fatalf("cause = %q, want prefix %q", got, c.want)
			}
		})
	}
}

// A real reconcile failure the coordinator detects itself reaches pb doctor with its step and fixed reason.
func TestCoordinatorAmbiguousMachineNameNamesItsStep(t *testing.T) {
	names := &coordinatorNameClient{}
	c, err := NewCoordinator(CoordinatorConfig{
		ConnectNameClient: func(context.Context) (guardedNameClient, error) { return names, nil },
		DialMachine:       func(context.Context, string, int) (net.Conn, error) { return nil, net.ErrClosed },
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ctx, c.cancel = context.WithCancel(t.Context())
	defer c.Stop()
	peers := []*daemonrpc.PeerUpdate{
		{PeerId: "machine_a", Alias: "studio", AssignedIp: "127.100.1.7", Approved: true, Online: true, ExportedPorts: []int32{8080}},
		{PeerId: "machine_b", Alias: "studio", AssignedIp: "127.100.1.8", Approved: true, Online: true, ExportedPorts: []int32{8081}},
	}
	err = c.reconcileSnapshot(t.Context(), peers, 1)
	want := "the machine names step failed (two machines in the snapshot share one name)"
	if got := localdaemon.LocalAccessCause(localAccessStepped(err)); got != want {
		t.Fatalf("cause = %q (err %v), want %q", got, err, want)
	}
}

// A fresh Mac paired against a server that still leased 127.100.0.x (before migration 565): the machine left out of
// local access is named, with the reason, instead of "a local access step failed (internal, errorString)".
func TestCoordinatorAddressOutsideTheMachineBlockNamesItsStep(t *testing.T) {
	names := &coordinatorNameClient{}
	c, err := NewCoordinator(CoordinatorConfig{
		ConnectNameClient: func(context.Context) (guardedNameClient, error) { return names, nil },
		DialMachine:       func(context.Context, string, int) (net.Conn, error) { return nil, net.ErrClosed },
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ctx, c.cancel = context.WithCancel(t.Context())
	defer c.Stop()
	peers := []*daemonrpc.PeerUpdate{{PeerId: "machine_a", Alias: "studio", AssignedIp: "127.100.0.37", Approved: true, Online: true}}
	err = c.reconcileSnapshot(t.Context(), peers, 1)
	want := "the machine snapshot step failed (a machine's address is outside the machine block 127.100.1.1 - 127.100.127.254)"
	if got := localdaemon.LocalAccessCause(localAccessStepped(err)); got != want {
		t.Fatalf("cause = %q (err %v), want %q", got, err, want)
	}
}
