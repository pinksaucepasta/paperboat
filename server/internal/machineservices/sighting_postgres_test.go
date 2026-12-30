package machineservices_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// What a machine sees by itself: a published device and a subnet's device follow their card to a new address and keep
// their name and client address, the new one is listed, a silent one is marked gone, and nothing is announced when
// nothing changed.
func TestSightingsFollowDevicesOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	const nas, cam, printer = "3c:5a:b4:00:00:01", "3c:5a:b4:00:00:02", "3c:5a:b4:00:00:03"
	seen := func(pairs ...string) (out []wire.Neighbor) {
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, wire.Neighbor{IP: pairs[i], MAC: pairs[i+1], Names: []string{}, Sources: []string{"arp"}, MDNSServices: []wire.MDNSService{}, LastSeen: time.Now().UTC()})
		}
		return out
	}
	report := func(complete bool, pairs ...string) []wire.Moved {
		t.Helper()
		out, e := f.s.RecordSighting(f.ctx, f.machine, wire.Sighting{Items: seen(pairs...), Follow: true, Complete: complete})
		if e != nil {
			t.Fatal(e)
		}
		return out.Moved
	}
	if _, e := f.s.RecordSighting(f.ctx, f.machine, wire.Sighting{}); !errors.Is(e, machineservices.ErrNotRequested) {
		t.Fatalf("a machine that publishes nothing: %v", e)
	}
	device := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "10.0.0.5", Ports: "22", MachineID: f.machine})
	other := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "printer", Target: "10.0.0.7", MachineID: f.machine})
	lab := f.mustPublish(wire.ServicePublish{Kind: wire.KindSubnet, Name: "lab", Target: "10.0.0.0/24", MachineID: f.machine})
	found := func() map[string]wire.SubnetHost {
		t.Helper()
		page, e := f.s.SubnetHosts(f.ctx, f.owner, f.personal, lab.ID, "", 100, 0)
		if e != nil {
			t.Fatal(e)
		}
		out := map[string]wire.SubnetHost{}
		for _, h := range page.Items {
			if h.ServiceID == "" { // the published ones are listed too
				out[h.IP] = h
			}
		}
		return out
	}
	generation := func() (n int64) {
		t.Helper()
		if e := f.store.SQL().QueryRowContext(f.ctx, `SELECT coalesce(sum(generation),0) FROM paperboat.machine_topic_generations WHERE machine_id=$1`, f.machine).Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	if moved := report(false, "10.0.0.5", nas, "10.0.0.7", printer, "10.0.0.20", cam); len(moved) != 0 {
		t.Fatalf("moved %+v", moved)
	}
	camera := found()["10.0.0.20"]
	if camera.Address == "" || f.get(device.ID).MAC != nas {
		t.Fatalf("after the first sighting %+v, %+v", found(), f.get(device.ID))
	}
	before := generation()
	report(true, "10.0.0.5", nas, "10.0.0.7", printer, "10.0.0.20", cam)
	if generation() != before {
		t.Fatal("an unchanged network was announced")
	}
	requests, e := f.s.LANRequests(f.ctx, f.machine)
	if e != nil || len(requests.Watch.Services) != 3 || len(requests.Watch.Devices) != 3 {
		t.Fatalf("watch %+v %v", requests.Watch, e)
	}
	// Both devices get another address. The rules on the service follow it.
	moved := report(true, "10.0.0.51", nas, "10.0.0.7", printer, "10.0.0.60", cam)
	if len(moved) != 2 || moved[0] != (wire.Moved{From: "10.0.0.5", To: "10.0.0.51"}) || moved[1] != (wire.Moved{From: "10.0.0.20", To: "10.0.0.60"}) {
		t.Fatalf("moved %+v", moved)
	}
	after := f.get(device.ID)
	if after.Target != "10.0.0.51" || after.Address != device.Address || after.Ports != "22" || after.Name != "nas" {
		t.Fatalf("the device %+v", after)
	}
	if hosts := found(); len(hosts) != 1 || hosts["10.0.0.60"].Address != camera.Address {
		t.Fatalf("the subnet's device %+v, want it at its address %s", hosts, camera.Address)
	}
	checkFollowed := func() {
		t.Helper()
		rows, e := f.store.SQL().QueryContext(f.ctx, `SELECT actor_type,coalesce(actor_user_id,''),result,resource_type,resource_id,coalesce(changes::text,'[]')
 FROM paperboat.audit_events WHERE event_type='service.followed' AND resource_id=ANY($1::text[])`, []string{device.ID, other.ID, lab.ID})
		if e != nil {
			t.Fatal(e)
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			var actorType, actorID, result, resourceType, resourceID, rawChanges string
			if e = rows.Scan(&actorType, &actorID, &result, &resourceType, &resourceID, &rawChanges); e != nil {
				t.Fatal(e)
			}
			var changes []audit.Change
			if e = json.Unmarshal([]byte(rawChanges), &changes); e != nil {
				t.Fatal(e)
			}
			if actorType != "system" || actorID != "" || result != "success" || resourceType != "machine_service" || resourceID != device.ID || len(changes) != 1 || changes[0] != (audit.Change{Field: "address", Before: "10.0.0.5", After: "10.0.0.51"}) {
				t.Fatalf("service.followed = actor_type=%q actor_user_id=%q result=%q resource_type=%q resource_id=%q changes=%+v", actorType, actorID, result, resourceType, resourceID, changes)
			}
			count++
		}
		if rows.Err() != nil || count != 1 {
			t.Fatalf("service.followed count = %d, want 1 (%v)", count, rows.Err())
		}
	}
	checkFollowed()
	// Refused: the new address is another published device's, and a card that answers at two addresses.
	if moved = report(true, "10.0.0.7", nas, "10.0.0.60", cam); len(moved) != 0 || f.get(device.ID).Target != "10.0.0.51" || f.get(other.ID).Target != "10.0.0.7" {
		t.Fatalf("moved onto another published device: %+v", moved)
	}
	if moved = report(true, "10.0.0.61", cam, "10.0.0.62", cam); len(moved) != 0 {
		t.Fatalf("a card at two addresses was followed: %+v", moved)
	}
	// Outside the published range a subnet's device stays where it was, and is gone.
	if moved = report(true, "10.0.0.7", printer, "10.0.9.9", cam); len(moved) != 0 {
		t.Fatalf("moved out of the range: %+v", moved)
	}
	if gone := found()["10.0.0.60"]; gone.LastSeen == nil || gone.Address != camera.Address {
		t.Fatalf("a device not seen: %+v", gone)
	}
	if f.get(device.ID).LastSeen == nil || f.get(other.ID).LastSeen != nil {
		t.Fatalf("presence of the published devices: %+v %+v", f.get(device.ID), f.get(other.ID))
	}
	report(true, "10.0.0.51", nas, "10.0.0.7", printer, "10.0.0.60", cam)
	if f.get(device.ID).LastSeen != nil || found()["10.0.0.60"].LastSeen != nil {
		t.Fatal("a device that came back still reads as gone")
	}
	checkFollowed()
	if e = f.s.UnpublishService(f.ctx, f.owner, f.personal, lab.ID); e != nil {
		t.Fatal(e)
	}
}

// A found device keeps its name through a scan that does not hear it, gets a better one when it says one, and never the
// name of the device that had its address before.
func TestFoundDevicesKeepTheirNamesOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	const tv, plug = "3c:5a:b4:00:00:01", "3c:5a:b4:00:00:02"
	device := func(ip, mac, vendor string, names ...string) wire.Neighbor {
		return wire.Neighbor{IP: ip, MAC: mac, Vendor: vendor, Names: append([]string{}, names...), Sources: []string{"arp"}, MDNSServices: []wire.MDNSService{}, LastSeen: time.Now().UTC()}
	}
	lab := f.mustPublish(wire.ServicePublish{Kind: wire.KindSubnet, Name: "lab", Target: "10.0.0.0/24", MachineID: f.machine})
	scan := func(items ...wire.Neighbor) []wire.Neighbor {
		t.Helper()
		f.exec(`UPDATE paperboat.machine_lan_discoveries SET state='pending',requested_at=now() WHERE machine_id=$1`, f.machine)
		requests, e := f.s.LANRequests(f.ctx, f.machine)
		if e != nil || requests.Discovery == nil {
			t.Fatalf("requests %+v %v", requests, e)
		}
		if e = f.s.RecordDiscovery(f.ctx, f.machine, wire.DiscoveryReport{RequestedAt: requests.Discovery.RequestedAt, Items: items}); e != nil {
			t.Fatal(e)
		}
		d, e := f.s.Discovered(f.ctx, f.owner, f.personal, f.machine)
		if e != nil {
			t.Fatal(e)
		}
		return d.Items
	}
	sight := func(items ...wire.Neighbor) {
		t.Helper()
		if _, e := f.s.RecordSighting(f.ctx, f.machine, wire.Sighting{Items: items, Follow: true}); e != nil {
			t.Fatal(e)
		}
	}
	listed := func(ip string) string {
		t.Helper()
		page, e := f.s.SubnetHosts(f.ctx, f.owner, f.personal, lab.ID, ip, 10, 0)
		if e != nil || len(page.Items) != 1 {
			t.Fatalf("%s: %+v %v", ip, page, e)
		}
		return page.Items[0].Name
	}
	if got := scan(device("10.0.0.20", tv, "Sony", "Living Room TV"), device("10.0.0.21", plug, "Xiaomi")); got[0].Name != "Living Room TV" || got[1].Name != "Xiaomi device" {
		t.Fatalf("found %+v", got)
	}
	if listed("10.0.0.20") != "Living Room TV" || listed("10.0.0.21") != "Xiaomi device" {
		t.Fatalf("listed %q, %q", listed("10.0.0.20"), listed("10.0.0.21"))
	}
	sight(device("10.0.0.20", tv, "Sony"), device("10.0.0.21", plug, "Xiaomi", "Desk plug"))
	if listed("10.0.0.20") != "Living Room TV" || listed("10.0.0.21") != "Desk plug" {
		t.Fatalf("after a silent look %q, %q", listed("10.0.0.20"), listed("10.0.0.21"))
	}
	// The TV sleeps in the next scan, and a new device has the plug's address.
	const stranger = "3c:5a:b4:00:00:03"
	if got := scan(device("10.0.0.20", tv, "Sony"), device("10.0.0.21", stranger, "Espressif")); got[0].Name != "Living Room TV" || got[1].Name != "Espressif device" {
		t.Fatalf("found %+v", got)
	}
	complete := func(items ...wire.Neighbor) {
		t.Helper()
		if _, e := f.s.RecordSighting(f.ctx, f.machine, wire.Sighting{Items: items, Follow: true, Complete: true}); e != nil {
			t.Fatal(e)
		}
	}
	complete(device("10.0.0.20", tv, "Sony"), device("10.0.0.21", stranger, "Espressif")) // the plug is gone
	complete(device("10.0.0.20", tv, "Sony"), device("10.0.0.21", stranger, "Espressif")) // and its address another device's
	if listed("10.0.0.21") != "Espressif device" {
		t.Fatalf("a new device is called %q", listed("10.0.0.21"))
	}
}
