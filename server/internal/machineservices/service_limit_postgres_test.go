package machineservices_test

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// A workspace holds MaxWorkspaceServices services; those of a removed machine take no place.
func TestServiceLimitIgnoresRemovedMachinesOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.PortNames = 1 })
	other := f.machine + "-other"
	f.addMachine(other, "attic")
	f.mustPublish(wire.ServicePublish{Kind: wire.KindPort, Name: "app", Port: 8080, MachineID: other})
	next := wire.ServicePublish{Kind: wire.KindPort, Name: "web", Port: 8080, MachineID: f.machine}
	if _, err := f.publish(f.owner, f.personal, next); !errors.Is(err, machineservices.ErrServiceLimit) {
		t.Fatalf("one over the limit: %v", err)
	}
	f.exec(`UPDATE paperboat.user_machines SET deleted_at=now() WHERE id=$1`, other)
	f.mustPublish(next)
}
