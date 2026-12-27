package tunnelv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
)

// A tunnel of a published device: the server fills in the address, only who reaches the device makes one, it follows the
// device to another IP, and it closes when a rule or the end of the service takes the device away.
func TestTunnelOfAServiceOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx := context.Background()
	account, host := f.accounts[0], "mch_trk07_primary_"+f.suffix
	stranger, strangerHost := f.addAccount(t, "stranger")
	t.Cleanup(grantProPlan(t, f.database, account))
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	nas, app := "pn_nas_"+f.suffix, "pn_app_"+f.suffix
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,name,machine_id,created_by,kind,target,ports,address) VALUES($1,'machine','nas',$2,$3,'host','192.168.31.20','22,443','127.100.128.1')`, nas, host, account)
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,name,machine_id,created_by,kind,target,port,device_id) VALUES($1,'machine','films',$2,$3,'host_port','192.168.31.20',8096,$4)`, app, host, account, nas)
	create := func(id, by, on, mode string, service ServiceTarget, scheme string) error {
		request := CreateTunnelRequest{Name: id, AccessMode: mode, Origin: OriginRequest{Scheme: scheme}, Service: &service}
		if err := request.atService(); err != nil {
			return err
		}
		key := id + "_" + f.suffix
		_, err := f.repository.Create(ctx, CreateRecord{OperationID: "op_" + key, TunnelID: key, StableEndpointID: testutil.EndpointID(key), StableEndpoint: "https://" + strings.ToLower(strings.ReplaceAll(key, "_", "-")) + ".tunnels.example.test",
			AccountID: by, Name: id, AccessMode: request.AccessMode, Origin: request.Origin, Service: request.Service,
			IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: by, AuditActorID: on, ActorType: "host", HostID: on,
			RequestID: "req_" + key, CorrelationID: "corr_" + key, SourceMachineID: on, AuditEventID: "aud_" + key,
			NewID: func(prefix string) (string, error) { return prefix + "_" + key, nil }, PublicTCPPortMin: 28200, PublicTCPPortMax: 28260})
		return err
	}
	route := func(id string) (address, mode string, stands bool) {
		t.Helper()
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT r.origin_address,t.access_mode,paperboat.tunnel_service_stands(r.service_id,t.account_id,t.created_by_host_id,r.origin_address)
 FROM paperboat.tunnel_routes r JOIN paperboat.tunnels t ON t.id=r.tunnel_id WHERE t.id=$1`, id+"_"+f.suffix).Scan(&address, &mode, &stands); err != nil {
			t.Fatal(err)
		}
		return address, mode, stands
	}
	health := func(id string) string {
		t.Helper()
		if err := f.repository.RefreshHealth(ctx, account, []string{id + "_" + f.suffix}); err != nil {
			t.Fatal(err)
		}
		row, err := f.repository.Get(ctx, account, id+"_"+f.suffix)
		if err != nil {
			t.Fatal(err)
		}
		return row.SummaryCode
	}

	// It starts private; public TCP and an app of the device work as well.
	for _, c := range []struct{ id, mode, service, scheme, address, access string }{
		{"web", "", nas, "https", "192.168.31.20:443", AccessPrivate}, {"ssh", AccessPublic, nas, "tcp", "192.168.31.20:22", AccessPublic},
		{"dns", AccessPublic, nas, "udp", "192.168.31.20:22", AccessPublic}, {"films", "", app, "http", "192.168.31.20:8096", AccessPrivate},
	} {
		port := map[string]int{"web": 443, "ssh": 22, "dns": 22, "films": 8096}[c.id]
		if err := create(c.id, account, host, c.mode, ServiceTarget{c.service, port}, c.scheme); err != nil {
			t.Fatalf("%s: %v", c.id, err)
		}
		if address, mode, stands := route(c.id); address != c.address || mode != c.access || !stands {
			t.Errorf("%s: %s %s stands=%v", c.id, address, mode, stands)
		}
	}
	for name, err := range map[string]error{
		"another machine's device":    create("no1", stranger, strangerHost, "", ServiceTarget{nas, 443}, "https"),
		"a service that is not there": create("no2", account, host, "", ServiceTarget{"pn_none", 443}, "https"),
		"another port of an app":      create("no3", account, host, "", ServiceTarget{app, 22}, "http"),
	} {
		if !errors.Is(err, tunnelstore.ErrServiceUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := create("no4", account, host, AccessPublic, ServiceTarget{app, 8096}, "udp"); !errors.Is(err, tunnelstore.ErrServiceTCPOnly) {
		t.Errorf("UDP of an app: %v", err)
	}

	// The device gets another address: the tunnel goes on there, in a new configuration of the machine.
	exec(`UPDATE paperboat.machine_port_names SET target='192.168.31.77' WHERE id IN ($1,$2)`, nas, app)
	if code := health("web"); code == serviceUnavailable {
		t.Error("a device that moved counts as gone")
	}
	if err := f.repository.FollowServices(ctx, "follower"); err != nil {
		t.Fatal(err)
	}
	if address, _, stands := route("web"); address != "192.168.31.77:443" || !stands {
		t.Errorf("after the move: %s stands=%v", address, stands)
	}
	var carried bool
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT position('"192.168.31.77:443"' IN convert_from(snapshot,'UTF8'))>0 AND position($2 IN convert_from(snapshot,'UTF8'))>0
 FROM paperboat.tunnel_config_generations WHERE tunnel_id=$1 ORDER BY generation DESC LIMIT 1`, "web_"+f.suffix, nas).Scan(&carried); err != nil || !carried {
		t.Errorf("the machine is not told the new address and the service: %v", err)
	}

	// A rule closes one port of the device, and the tunnel on it alone.
	exec(`INSERT INTO paperboat.workspace_policies(owner_account,version,source,digest) VALUES($1,1,'{"rules":[]}','x')`, account)
	exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,service_machine,service_kind,service_target,action,ports)
 SELECT id,1,true,'account',$1,'service',$2,$3,'host','192.168.31.77','private_access','{[443,444)}'::int4multirange FROM paperboat.workspace_policies WHERE owner_account=$1`, account, nas, host)
	if _, _, stands := route("web"); stands || health("web") != serviceUnavailable {
		t.Errorf("a denied port stands=%v health=%s", stands, health("web"))
	}
	if _, _, stands := route("ssh"); !stands {
		t.Error("the deny closed another port")
	}
	if err := create("no5", account, host, "", ServiceTarget{nas, 443}, "https"); !errors.Is(err, tunnelstore.ErrServiceUnavailable) {
		t.Errorf("a tunnel to a denied port: %v", err)
	}
	exec(`DELETE FROM paperboat.workspace_policies WHERE owner_account=$1`, account)
	if _, _, stands := route("web"); !stands {
		t.Error("the tunnel did not come back with the access")
	}
	// The service is gone, and its app with it: closed for good, saying so.
	exec(`DELETE FROM paperboat.machine_port_names WHERE id=$1`, nas)
	for _, id := range []string{"web", "ssh", "films"} {
		if _, _, stands := route(id); stands || health(id) != serviceUnavailable {
			t.Errorf("%s of a removed device: stands=%v health=%s", id, stands, health(id))
		}
	}
	if err := f.repository.FollowServices(ctx, "follower"); err != nil {
		t.Errorf("following a removed service: %v", err)
	}
}
