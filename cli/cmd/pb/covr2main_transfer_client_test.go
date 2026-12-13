package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

var errCovR2MainDaemonPaths = errors.New("covr2main daemon paths unavailable")

func covR2MainValidTransferTarget() *resolver.FileTransferTarget {
	return &resolver.FileTransferTarget{
		Endpoint:             "https://machine.example.test/v1/file-transfers",
		SourceMachineID:      "machine_source",
		DestinationMachineID: "machine_dest",
		InitiatingUserID:     "user_1",
		Auth:                 resolver.AuthTarget{Method: "bearer", Token: "transfer-token", ResourceID: "access_1"},
	}
}

func covR2MainValidTransferDestination() api.UserMachine {
	return api.UserMachine{ID: "machine_dest", EnvironmentID: "environment_dest", InstallationGeneration: 1}
}

// The descriptor binding is refused before the daemon is even located: a target that does not name this
// destination, its environment and generation, a bearer grant and an operation is never dialled.
func TestCovR2MainOpenTransferCommandClientRefusesMismatchedDescriptor(t *testing.T) {
	cases := []struct {
		name    string
		breakIt func(target **resolver.FileTransferTarget, destination *api.UserMachine, operationID *string)
	}{
		{"nil target", func(target **resolver.FileTransferTarget, _ *api.UserMachine, _ *string) { *target = nil }},
		{"non-bearer auth", func(target **resolver.FileTransferTarget, _ *api.UserMachine, _ *string) {
			(*target).Auth.Method = "ticket"
		}},
		{"empty resource id", func(target **resolver.FileTransferTarget, _ *api.UserMachine, _ *string) {
			(*target).Auth.ResourceID = ""
		}},
		{"missing environment", func(_ **resolver.FileTransferTarget, destination *api.UserMachine, _ *string) {
			destination.EnvironmentID = ""
		}},
		{"zero generation", func(_ **resolver.FileTransferTarget, destination *api.UserMachine, _ *string) {
			destination.InstallationGeneration = 0
		}},
		{"destination mismatch", func(_ **resolver.FileTransferTarget, destination *api.UserMachine, _ *string) {
			destination.ID = "machine_other"
		}},
		{"empty operation id", func(_ **resolver.FileTransferTarget, _ *api.UserMachine, operationID *string) { *operationID = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := covR2MainValidTransferTarget()
			destination := covR2MainValidTransferDestination()
			operationID := "operation_1"
			tc.breakIt(&target, &destination, &operationID)
			pathsCalled := false
			ctx := withHostDependencies(t.Context(), func(d *hostDependencies) {
				d.daemonPaths = func() (localapi.Paths, error) {
					pathsCalled = true
					return localapi.Paths{}, errCovR2MainDaemonPaths
				}
			})
			client, closer, err := openTransferCommandClient(ctx, target, destination, operationID)
			if client != nil || closer != nil {
				t.Fatalf("client=%v closer=%v, want both nil on refusal", client, closer)
			}
			if err == nil || !strings.Contains(err.Error(), "invalid file transfer descriptor") {
				t.Fatalf("err=%v, want the invalid-descriptor refusal", err)
			}
			if errors.Is(err, errCovR2MainDaemonPaths) || pathsCalled {
				t.Fatalf("the daemon was located before the binding was refused: pathsCalled=%v err=%v", pathsCalled, err)
			}
		})
	}

	// A descriptor that passes every binding check reaches the daemon paths, and surfaces their error.
	t.Run("valid descriptor reaches daemon paths", func(t *testing.T) {
		pathsCalled := false
		ctx := withHostDependencies(t.Context(), func(d *hostDependencies) {
			d.daemonPaths = func() (localapi.Paths, error) {
				pathsCalled = true
				return localapi.Paths{}, errCovR2MainDaemonPaths
			}
		})
		client, closer, err := openTransferCommandClient(ctx, covR2MainValidTransferTarget(), covR2MainValidTransferDestination(), "operation_1")
		if client != nil || closer != nil {
			t.Fatalf("client=%v closer=%v, want both nil when the daemon paths fail", client, closer)
		}
		if !errors.Is(err, errCovR2MainDaemonPaths) {
			t.Fatalf("err=%v, want the daemon paths error to surface", err)
		}
		if !pathsCalled {
			t.Fatal("a valid descriptor never reached the daemon paths")
		}
	})
}
