package machineservices_test

import (
	"fmt"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// Filtering GET /v1/services by kind finds hosts and subnets even when more than 50 port services sort ahead of them,
// and stays scoped to the selected workspace.
func TestListServicesKindFilterPastFirstPagePostgres(t *testing.T) {
	f := newServicesFixture(t)
	for i := 1; i <= 55; i++ {
		name := fmt.Sprintf("a-port-%02d", i)
		if _, e := f.publish(f.owner, f.personal, wire.ServicePublish{Kind: wire.KindPort, Name: name, Port: 10000 + i, MachineID: f.machine}); e != nil {
			t.Fatalf("publish %s: %v", name, e)
		}
	}
	host, e := f.publish(f.owner, f.personal, wire.ServicePublish{Kind: wire.KindHost, Name: "z-nas", Target: "192.168.10.20", Ports: "22", MachineID: f.machine})
	if e != nil {
		t.Fatal(e)
	}
	subnet, e := f.publish(f.owner, f.personal, wire.ServicePublish{Kind: wire.KindSubnet, Name: "z-office", Target: "192.168.10.0/24", MachineID: f.machine})
	if e != nil {
		t.Fatal(e)
	}
	// Share the machine into the team; a host there must never appear in Personal's kind=host results.
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true)`, f.team, f.machine, f.owner)
	if _, e := f.publish(f.owner, f.teamScope, wire.ServicePublish{Kind: wire.KindHost, Name: "team-nas", Target: "10.0.0.20", Ports: "22", MachineID: f.machine}); e != nil {
		t.Fatal(e)
	}

	all, e := f.s.ListServices(f.ctx, f.owner, f.personal, machineservices.ServiceQuery{Limit: 50})
	if e != nil || all.Total != 57 || !all.More {
		t.Fatalf("unfiltered page 1: total=%d more=%v err=%v", all.Total, all.More, e)
	}
	for _, item := range all.Items {
		if item.ID == host.ID || item.ID == subnet.ID {
			t.Fatalf("expected host and subnet past page 1, found %s", item.ID)
		}
	}

	hosts, e := f.s.ListServices(f.ctx, f.owner, f.personal, machineservices.ServiceQuery{Kind: wire.KindHost, Limit: 50})
	if e != nil || hosts.Total != 1 || len(hosts.Items) != 1 || hosts.Items[0].ID != host.ID {
		t.Fatalf("kind=host: total=%d items=%+v err=%v", hosts.Total, hosts.Items, e)
	}
	subnets, e := f.s.ListServices(f.ctx, f.owner, f.personal, machineservices.ServiceQuery{Kind: wire.KindSubnet, Limit: 50})
	if e != nil || subnets.Total != 1 || len(subnets.Items) != 1 || subnets.Items[0].ID != subnet.ID {
		t.Fatalf("kind=subnet: total=%d items=%+v err=%v", subnets.Total, subnets.Items, e)
	}
}
