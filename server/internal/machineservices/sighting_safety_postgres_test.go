package machineservices_test

import (
	"database/sql"
	"testing"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

const cardA, cardB, cardC, cardD = "3c:5a:b4:00:00:0a", "3c:5a:b4:00:00:0b", "3c:5a:b4:00:00:0c", "3c:5a:b4:00:00:0d"

// sight reports pairs of address and card as a sweep that saw everything.
func (f *servicesFixture) sight(pairs ...string) wire.SightingAnswer {
	f.t.Helper()
	seen := wire.Sighting{Follow: true, Complete: true}
	for i := 0; i < len(pairs); i += 2 {
		seen.Items = append(seen.Items, wire.Neighbor{IP: pairs[i], MAC: pairs[i+1], Names: []string{}, Sources: []string{"arp"}, MDNSServices: []wire.MDNSService{}, LastSeen: time.Now().UTC()})
	}
	out, e := f.s.RecordSighting(f.ctx, f.machine, seen)
	if e != nil {
		f.t.Fatal(e)
	}
	return out
}

func (f *servicesFixture) text(query string, args ...any) string {
	f.t.Helper()
	var out sql.NullString
	if e := f.store.SQL().QueryRowContext(f.ctx, query, args...).Scan(&out); e != nil {
		f.t.Fatal(e)
	}
	return out.String
}

// cards are the found devices of a subnet as "address=card;", in address order.
func (f *servicesFixture) cards(subnet string) string {
	return f.text(`SELECT string_agg(host(ip)||'='||coalesce(mac::text,''),';' ORDER BY ip) FROM paperboat.machine_subnet_hosts WHERE service_id=$1`, subnet)
}

// A silent device keeps its card when another answers at its address, until it was gone before; then the other one gets a
// client address of its own.
func TestASilentDeviceKeepsItsCardOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	lab := f.mustPublish(wire.ServicePublish{Kind: wire.KindSubnet, Name: "lab", Target: "10.0.0.0/24", MachineID: f.machine})
	f.sight("10.0.0.20", cardA, "10.0.0.21", cardB)
	address := func() string {
		return f.text(`SELECT host(address) FROM paperboat.machine_subnet_hosts WHERE service_id=$1 AND ip='10.0.0.20'`, lab.ID)
	}
	before := address()
	f.sight("10.0.0.20", cardC, "10.0.0.21", cardB)
	if got := f.cards(lab.ID); got != "10.0.0.20="+cardA+";10.0.0.21="+cardB {
		t.Fatalf("a known card was overwritten at once: %s", got)
	}
	f.sight("10.0.0.20", cardC, "10.0.0.21", cardB)
	if got := f.cards(lab.ID); got != "10.0.0.20="+cardC+";10.0.0.21="+cardB || address() == before {
		t.Fatalf("after it was gone: %s at %s, the old one's address was %s", got, address(), before)
	}
}

// A deny on a device that moved keeps the address it left closed until another card is seen there, and only an admin of the
// rule's workspace gives a denied device another address.
func TestADenyClosesTheAddressADeviceLeftOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	nas := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "10.0.0.5", MachineID: f.machine})
	app := f.mustPublish(wire.ServicePublish{Kind: wire.KindHostPort, Name: "photos", Port: 2283, On: nas.ID, MachineID: f.machine})
	f.mustPublish(wire.ServicePublish{Kind: wire.KindSubnet, Name: "lab", Target: "10.0.0.0/24", MachineID: f.machine})
	f.sight("10.0.0.5", cardA)
	f.exec(`INSERT INTO paperboat.workspace_policies(owner_account,version,source,digest) VALUES($1,1,'{}','sha256:x')`, f.owner)
	for i, id := range []string{nas.ID, app.ID} {
		f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports,service_machine,service_kind,service_target,service_port)
 SELECT p.id,$3,true,'all','','service',n.id,'private_access',CASE WHEN n.port IS NULL THEN int4range(22,23) ELSE int4range(1,65536) END,n.machine_id,n.kind,n.target,n.port FROM paperboat.workspace_policies p,paperboat.machine_port_names n WHERE p.owner_account=$1 AND n.id=$2`, f.owner, id, i)
	}
	denied := func(port int) string {
		return f.text(`SELECT string_agg(DISTINCT target,' ' ORDER BY target) FROM paperboat.service_denies($1,NULL,$2,$3) WHERE kind<>'port'`, f.owner, f.machine, port)
	}
	f.sight("10.0.0.66", cardA) // the card is easy to imitate
	if f.get(nas.ID).Target != "10.0.0.66" || denied(22) != "10.0.0.5 10.0.0.66" || denied(2283) != "10.0.0.5 10.0.0.66" {
		t.Fatalf("denied on 22: %s, on the app's port: %s", denied(22), denied(2283))
	}
	f.sight("10.0.0.5", cardB, "10.0.0.66", cardA)
	if denied(22) != "10.0.0.66" || denied(2283) != "10.0.0.66" {
		t.Fatalf("another device at the old address stays closed: %s, %s", denied(22), denied(2283))
	}
	if _, e := f.s.ChangeService(f.ctx, f.owner, f.personal, nas.ID, wire.ServiceChange{Target: "10.0.0.70"}); e != nil {
		t.Fatalf("the rule's own admin: %v", e)
	}
	f.exec(`UPDATE paperboat.workspace_policies SET owner_account=$2 WHERE owner_account=$1`, f.owner, f.member)
	if _, e := f.s.ChangeService(f.ctx, f.owner, f.personal, nas.ID, wire.ServiceChange{Target: "10.0.0.71"}); e == nil || f.get(nas.ID).Target != "10.0.0.70" {
		t.Fatalf("a manager moved a device away from another workspace's deny: %v", e)
	}
}

// Whoever is connected to a device is cut off when its service gets another address, followed or by hand.
func TestAMovedServiceEndsItsSessionsOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	nas := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "10.0.0.5", MachineID: f.machine})
	other := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "printer", Target: "10.0.0.7", MachineID: f.machine})
	f.sight("10.0.0.5", cardA, "10.0.0.7", cardB)
	f.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$1,$1,'lan','desktop','linux',ARRAY['machines:connect'],'active',now(),now())`, f.owner)
	open := func(service, id string) {
		f.t.Helper()
		f.exec(`INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,expires_at,capabilities,operation_id,machine_service_port,machine_service_source_kind,machine_service_source_id,machine_service_source_generation,machine_service_team_fence)
 VALUES('control_plane_signed',$1,$2,$3,$4,$3,'',now()+interval '1 hour',ARRAY['private_access'],$1,22,'lan_service',$5,1,paperboat.machine_service_team_fence($3,$2,'lan_service',$5,NULL))`, id+f.machine, f.machine, f.owner, f.environment, service)
	}
	state := func(id string) string {
		return f.text(`SELECT state FROM paperboat.user_machine_access_sessions WHERE id=$1`, id+f.machine)
	}
	open(nas.ID, "followed")
	open(other.ID, "stays")
	f.sight("10.0.0.66", cardA, "10.0.0.7", cardB)
	if state("followed") != "revoked" || state("stays") != "active" {
		t.Fatalf("followed: %s, the one that stays: %s", state("followed"), state("stays"))
	}
	open(nas.ID, "byhand")
	if _, e := f.s.ChangeService(f.ctx, f.owner, f.personal, nas.ID, wire.ServiceChange{Target: "10.0.0.70"}); e != nil {
		t.Fatal(e)
	}
	if state("byhand") != "revoked" {
		t.Fatalf("moved by hand: %s", state("byhand"))
	}
}

// A found device takes everything known of it to its new address. A device added by hand and one that is only silent keep
// their address, two devices may swap theirs, and a published device that moves in the same look is not doubled.
func TestAFollowedDeviceTakesOnlyItsOwnPlaceOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	lab := f.mustPublish(wire.ServicePublish{Kind: wire.KindSubnet, Name: "lab", Target: "10.0.0.0/24", MachineID: f.machine})
	f.sight("10.0.0.20", cardA, "10.0.0.21", cardB, "10.0.0.22", cardC)
	f.exec(`UPDATE paperboat.machine_subnet_hosts SET ports='22,8123',ports_full_at='2026-12-01',ports_missed='{"22":1}',ports_more=true WHERE service_id=$1 AND ip='10.0.0.20'`, lab.ID)
	if _, e := f.s.AddSubnetHost(f.ctx, f.owner, f.personal, lab.ID, "10.0.0.30"); e != nil {
		t.Fatal(e)
	}
	kept := func(ip string) string {
		return f.text(`SELECT host(address)||' '||ports||' '||ports_full_at::date||' '||ports_missed||' '||ports_more||' '||first_seen FROM paperboat.machine_subnet_hosts WHERE service_id=$1 AND host(ip)=$2`, lab.ID, ip)
	}
	before := kept("10.0.0.20")
	// Swapped, and the third wants the address somebody typed.
	f.exec(`UPDATE paperboat.machine_subnet_hosts SET mac=NULL WHERE service_id=$1 AND ip='10.0.0.30'`, lab.ID)
	f.sight("10.0.0.21", cardA, "10.0.0.20", cardB, "10.0.0.30", cardC)
	if got := f.text(`SELECT string_agg(host(ip),' ' ORDER BY ip) FROM paperboat.machine_subnet_hosts WHERE service_id=$1`, lab.ID); got != "10.0.0.20 10.0.0.21 10.0.0.22 10.0.0.30" {
		t.Fatalf("listed %s", got)
	}
	if kept("10.0.0.21") != before {
		t.Fatalf("lost on the way: %q, was %q", kept("10.0.0.21"), before)
	}
	// B is silent at .20 while A comes there: A waits, and B is not put at the address A left.
	f.sight("10.0.0.20", cardA)
	if got := f.cards(lab.ID); got[:len("10.0.0.20="+cardB+";10.0.0.21="+cardA)] != "10.0.0.20="+cardB+";10.0.0.21="+cardA {
		t.Fatalf("a silent device was moved: %s", got)
	}
	f.sight("10.0.0.20", cardA) // B is gone now
	if kept("10.0.0.20") != before {
		t.Fatalf("the waiting move: %q, was %q, %s", kept("10.0.0.20"), before, f.cards(lab.ID))
	}
	// A published device and a found one swap places within one look: neither ends up where the other is.
	nas := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "10.0.0.40", MachineID: f.machine})
	f.sight("10.0.0.20", cardA, "10.0.0.40", cardD)
	f.sight("10.0.0.40", cardA, "10.0.0.41", cardD)
	if f.get(nas.ID).Target != "10.0.0.41" || kept("10.0.0.40") != before {
		t.Fatalf("the published one is at %s, the found ones %s", f.get(nas.ID).Target, f.cards(lab.ID))
	}
}
