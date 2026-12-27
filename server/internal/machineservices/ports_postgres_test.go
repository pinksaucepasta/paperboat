package machineservices_test

import (
	"testing"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// Ports are found by themselves: one a person added stays when it is closed, one they removed does not come back, a
// found one leaves after three full checks in a row without it, and a port somebody reached joins at once.
func TestFoundAndHandAddedPortsOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	device := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "10.0.0.5", Ports: "22", MachineID: f.machine})
	ports := func() string { t.Helper(); return f.get(device.ID).Ports }
	check := func(open ...int) {
		t.Helper()
		requests, e := f.s.LANRequests(f.ctx, f.machine)
		if e != nil {
			t.Fatal(e)
		}
		report := wire.ProbeReport{ServiceID: device.ID, Target: "10.0.0.5", Full: true, OpenPorts: open}
		if requests.Check != nil {
			report.RequestedAt = requests.Check.RequestedAt
		}
		if e = f.s.RecordProbe(f.ctx, f.machine, report); e != nil {
			t.Fatal(e)
		}
	}
	if requests, e := f.s.LANRequests(f.ctx, f.machine); e != nil || requests.Check == nil || !requests.Check.Full || requests.Check.Urgent || requests.Check.Target != "10.0.0.5" {
		t.Fatalf("a new device is checked: %+v %v", requests.Check, e)
	}
	check(80, 8123)
	if got := ports(); got != "22,80,8123" {
		t.Fatalf("after the first check %q", got)
	}
	if requests, _ := f.s.LANRequests(f.ctx, f.machine); requests.Check != nil {
		t.Fatalf("checked again at once: %+v", requests.Check)
	}
	if e := f.s.RequestPortCheck(f.ctx, f.owner, f.personal, device.ID, ""); e != nil {
		t.Fatal(e)
	}
	if requests, _ := f.s.LANRequests(f.ctx, f.machine); requests.Check != nil {
		t.Fatalf("opening it a moment later checks again: %+v", requests.Check)
	}
	f.exec(`UPDATE paperboat.machine_port_names SET ports_full_at=now()-interval '1 hour' WHERE id=$1`, device.ID)
	if e := f.s.RequestPortCheck(f.ctx, f.owner, f.personal, device.ID, ""); e != nil {
		t.Fatal(e)
	}
	if requests, _ := f.s.LANRequests(f.ctx, f.machine); requests.Check == nil || !requests.Check.Urgent {
		t.Fatalf("an opened device goes first: %+v", requests.Check)
	}
	if _, e := f.s.ChangeService(f.ctx, f.owner, f.personal, device.ID, wire.ServiceChange{RemovePorts: []string{"8123"}}); e != nil {
		t.Fatal(e)
	}
	check(8123, 9000) // 8123 was removed by hand; 22 and 80 are closed now
	check(9000)
	if got := ports(); got != "22,80,9000" {
		t.Fatalf("closed twice %q", got)
	}
	check(9000)
	if got := ports(); got != "22,9000" {
		t.Fatalf("closed three times %q: the hand-added one stays, the found one leaves", got)
	}
	for _, port := range []int{5555, 8123} {
		if e := f.s.RecordUsed(f.ctx, f.machine, wire.UsedPort{Target: "10.0.0.5", Port: port}); e != nil {
			t.Fatal(e)
		}
	}
	if got := ports(); got != "22,5555,9000" {
		t.Fatalf("reached ports %q: 5555 joins, the removed 8123 does not", got)
	}
	if _, e := f.s.ChangeService(f.ctx, f.owner, f.personal, device.ID, wire.ServiceChange{AddPorts: []string{"8123"}}); e != nil {
		t.Fatal(e)
	}
	if got := ports(); got != "22,5555,8123,9000" {
		t.Fatalf("added again %q", got)
	}
}
