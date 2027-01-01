package machineservices_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// One laptop publishes the same range at home and at the office: each Network knows its own, and what is seen in one place
// never reaches the other.
func TestTwoNetworksWithTheSameAddressesOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	const home, office = "lan:3c:5a:b4:00:00:01", "lan:3c:5a:b4:00:00:02"
	tell := func(news ...wire.ServiceNetwork) {
		t.Helper()
		if e := f.s.RecordNetworks(f.ctx, f.machine, news); e != nil {
			t.Fatal(e)
		}
	}
	at := f.mustPublish(wire.ServicePublish{Kind: wire.KindSubnet, Name: "home", Target: "192.168.1.0/24", MachineID: f.machine})
	nas := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "192.168.1.20", MachineID: f.machine})
	tell(wire.ServiceNetwork{ServiceID: at.ID, Network: home, Here: true}, wire.ServiceNetwork{ServiceID: nas.ID, Network: home, Here: true})
	app := f.mustPublish(wire.ServicePublish{Kind: wire.KindHostPort, Name: "photos", Port: 2283, On: nas.ID, MachineID: f.machine})
	f.sight("192.168.1.20", cardA, "192.168.1.30", cardB)
	atHome := f.cards(at.ID)

	// At the office: the same range again, the same addresses, other devices.
	tell(wire.ServiceNetwork{ServiceID: at.ID}, wire.ServiceNetwork{ServiceID: nas.ID})
	work := f.mustPublish(wire.ServicePublish{Kind: wire.KindSubnet, Name: "office", Target: "192.168.1.0/24", MachineID: f.machine})
	tell(wire.ServiceNetwork{ServiceID: work.ID, Network: office, Here: true})
	for range 2 {
		if out := f.sight("192.168.1.20", cardC, "192.168.1.30", cardD, "192.168.1.31", cardA); len(out.Moved) != 0 || out.Again {
			t.Fatalf("something at home followed a device of the office: %+v", out)
		}
	}
	if f.cards(at.ID) != atHome || f.cards(work.ID) != "192.168.1.20="+cardC+";192.168.1.30="+cardD+";192.168.1.31="+cardA {
		t.Fatalf("home %s, was %s; office %s", f.cards(at.ID), atHome, f.cards(work.ID))
	}
	if h := f.get(at.ID); !h.Elsewhere || h.LastSeen != nil || !f.get(nas.ID).Elsewhere || !f.get(app.ID).Elsewhere || f.get(nas.ID).LastSeen != nil || f.get(work.ID).Elsewhere {
		t.Fatalf("home %+v, nas %+v", h, f.get(nas.ID))
	}
	page, e := f.s.SubnetHosts(f.ctx, f.owner, f.personal, work.ID, "", 100, 0)
	if e != nil || len(page.Items) != 3 || slices.ContainsFunc(page.Items, func(h wire.SubnetHost) bool { return h.ServiceID != "" }) {
		t.Fatalf("the office lists the NAS of home: %+v %v", page.Items, e)
	}
	requests, e := f.s.LANRequests(f.ctx, f.machine)
	if e != nil || len(requests.Watch.Services) != 3 || slices.ContainsFunc(requests.Probes, func(p wire.ProbeRequest) bool { return p.ServiceID != work.ID }) || requests.Check == nil || requests.Check.ServiceID != work.ID {
		t.Fatalf("asked for work at home: %+v %v", requests, e)
	}
	if e = f.s.WakeService(f.ctx, f.owner, f.personal, nas.ID); !errors.Is(e, machineservices.ErrElsewhere) {
		t.Fatalf("wake: %v", e)
	}
	if item, _ := f.item(f.owner); len(item.LANServices) == 0 || item.LANServices[0].ID != work.ID {
		t.Fatalf("a client takes the first network that holds an address: %+v", item.LANServices)
	}

	// Home again, behind a new router.
	const rebuilt = "lan:3c:5a:b4:00:00:03"
	tell(wire.ServiceNetwork{ServiceID: work.ID})
	if _, e = f.s.ChangeService(f.ctx, f.owner, f.personal, at.ID, wire.ServiceChange{SameNetwork: true}); e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{at.ID, nas.ID, app.ID} {
		if got := f.text(`SELECT coalesce(network,'-')||elsewhere FROM paperboat.machine_port_names WHERE id=$1`, id); got != "-false" {
			t.Fatalf("%s after the person said this is its network: %s", id, got)
		}
	}
	if got := f.text(`SELECT network||elsewhere FROM paperboat.machine_port_names WHERE id=$1`, work.ID); got != office+"true" {
		t.Fatalf("the office %s", got)
	}
	tell(wire.ServiceNetwork{ServiceID: at.ID, Network: rebuilt, Here: true})
	f.sight("192.168.1.20", cardA, "192.168.1.30", cardB)
	if f.cards(at.ID) != atHome || f.get(at.ID).Elsewhere {
		t.Fatalf("home %s, was %s", f.cards(at.ID), atHome)
	}
}
