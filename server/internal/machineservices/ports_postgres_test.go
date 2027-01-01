package machineservices_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// Ports are found by themselves: one a person added stays when it is closed, one they removed does not come back, a
// found one leaves after three full checks in a row without it, and a port somebody reached joins at once.
func TestFoundAndHandAddedPortsOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	device := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "10.0.0.5", Ports: "22", MachineID: f.machine})
	ports := func() string { t.Helper(); return string(f.get(device.ID).Ports) }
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
	if requests, e := f.s.LANRequests(f.ctx, f.machine); e != nil || requests.Check == nil || !requests.Check.Full || !requests.Check.Urgent || requests.Check.Target != "10.0.0.5" {
		t.Fatalf("a new device is checked at once: %+v %v", requests.Check, e)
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

// A manager moves a device: what people know it by stays, what was found at the old address goes.
func TestChangingAPublishedTargetOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	nas := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "10.0.0.5", Ports: "22", MachineID: f.machine})
	f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "printer", Target: "10.0.0.9", MachineID: f.machine})
	f.exec(`UPDATE paperboat.machine_port_names SET ports='22,8123',mac='00:11:22:33:44:55' WHERE id=$1`, nas.ID)
	// Both were checked just now, so only the move can make one due.
	f.exec(`UPDATE paperboat.machine_port_names SET ports_full_at=now() WHERE machine_id=$1`, f.machine)
	move := func(target string) error {
		_, e := f.s.ChangeService(f.ctx, f.owner, f.personal, nas.ID, wire.ServiceChange{Target: target})
		return e
	}
	if e := move("127.0.0.1"); !errors.Is(e, wire.ErrTargetRefused) {
		t.Fatalf("loopback: %v", e)
	}
	var held *machineservices.TargetTakenError
	if e := move("10.0.0.9"); !errors.As(e, &held) || held.Name != "printer" {
		t.Fatalf("another device there: %v", e)
	}
	if e := move("10.0.0.7"); e != nil {
		t.Fatal(e)
	}
	got := f.get(nas.ID)
	if got.Target != "10.0.0.7" || got.Address != nas.Address || got.Name != "nas" || got.Ports != "22" {
		t.Fatalf("moved: %+v", got)
	}
	requests, e := f.s.LANRequests(f.ctx, f.machine)
	if e != nil || requests.Check == nil || requests.Check.Target != "10.0.0.7" {
		t.Fatalf("the new target is checked: %+v %v", requests.Check, e)
	}
	rows, e := f.store.SQL().QueryContext(f.ctx, `SELECT actor_type,coalesce(actor_user_id,''),result,resource_type,coalesce(changes::text,'[]')
 FROM paperboat.audit_events WHERE event_type='service.address_changed' AND resource_id=$1`, nas.ID)
	if e != nil {
		t.Fatal(e)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var actorType, actorID, result, resourceType, rawChanges string
		if e = rows.Scan(&actorType, &actorID, &result, &resourceType, &rawChanges); e != nil {
			t.Fatal(e)
		}
		var changes []audit.Change
		if e = json.Unmarshal([]byte(rawChanges), &changes); e != nil {
			t.Fatal(e)
		}
		if actorType != "user" || actorID != f.owner || result != "success" || resourceType != "machine_service" || len(changes) != 1 || changes[0] != (audit.Change{Field: "address", Before: "10.0.0.5", After: "10.0.0.7"}) {
			t.Fatalf("service.address_changed = actor_type=%q actor_user_id=%q result=%q resource_type=%q changes=%+v", actorType, actorID, result, resourceType, changes)
		}
		count++
	}
	if rows.Err() != nil || count != 1 {
		t.Fatalf("service.address_changed count = %d, want 1 (%v)", count, rows.Err())
	}
}

// A check is asked only of a device that exists. A machine takes so many waiting devices and no more; one that waits
// already takes no second place.
func TestPortCheckQueueOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	subnet := f.mustPublish(wire.ServicePublish{Kind: wire.KindSubnet, Name: "lan", Target: "10.1.0.0/24", MachineID: f.machine})
	for ip, want := range map[string]error{"": wire.ErrInvalid, "nas.example.test": wire.ErrInvalid, "10.1.0.99": machineservices.ErrServiceNotFound} {
		if e := f.s.RequestPortCheck(f.ctx, f.owner, f.personal, subnet.ID, ip); !errors.Is(e, want) {
			t.Errorf("ip %q: %v, want %v", ip, e, want)
		}
	}
	var ids []string
	for i := range machineservices.MaxWaitingChecks + 1 {
		device := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: fmt.Sprintf("d%d", i), Target: fmt.Sprintf("10.0.0.%d", i+10), MachineID: f.machine})
		ids = append(ids, device.ID)
	}
	f.exec(`UPDATE paperboat.machine_port_names SET ports_full_at=now()-interval '1 hour',ports_full_requested_at=NULL WHERE machine_id=$1`, f.machine)
	ask := func(i int) error { return f.s.RequestPortCheck(f.ctx, f.owner, f.personal, ids[i], "") }
	for i := range machineservices.MaxWaitingChecks {
		if e := ask(i); e != nil {
			t.Fatalf("device %d: %v", i, e)
		}
	}
	last := machineservices.MaxWaitingChecks
	if e := ask(last); !errors.Is(e, machineservices.ErrCheckQueueFull) {
		t.Fatalf("one over the queue: %v", e)
	}
	if e := ask(0); e != nil {
		t.Fatalf("a device that waits already: %v", e)
	}
	// One finished: its place is free, and it is not checked again at once.
	if e := f.s.RecordProbe(f.ctx, f.machine, wire.ProbeReport{ServiceID: ids[0], Target: "10.0.0.10", Full: true}); e != nil {
		t.Fatal(e)
	}
	if e := ask(0); e != nil {
		t.Fatal(e)
	}
	if e := ask(last); e != nil {
		t.Fatalf("after a place came free: %v", e)
	}
}
