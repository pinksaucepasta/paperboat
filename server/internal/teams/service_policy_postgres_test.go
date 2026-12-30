package teams

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// The SQL that enforces service reach, exit_node, publish_service and public_tunnel and shared/policy Decide that explains them agree.
func TestServicePolicySQLMatchesGo(t *testing.T) {
	f := newPolicyFixture(t)
	nas, lan, app, cam, tv := "pn_nas"+f.team, "pn_lan"+f.team, "pn_app"+f.team, "pn_cam"+f.team, "pn_tv"+f.team
	web, plex := "pn_web"+f.team, "pn_plex"+f.team
	// admin published a LAN host through db1, member a LAN range through web1 (their personal machine), owner a name for
	// runner's port 3000. cam is a host in member's range; tv is one on db1 with the team's name (<name>.<domain>).
	f.exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,ports,port,address) VALUES
	 ($1,'machine',$11,'nas',$4,$7,'host','192.168.1.10','445',NULL,'127.100.128.1'),($2,'machine',$11,'lan',$5,$8,'subnet','10.1.0.0/24',NULL,NULL,NULL),
	 ($3,'machine',$11,'app',$6,$9,'port',NULL,NULL,3000,NULL),
	 ($10,'machine',$11,'cam',$5,$8,'host','10.1.0.7',NULL,NULL,'127.100.128.2')`, nas, lan, app, f.db1, f.web1, f.runner, f.admin, f.member, f.owner, cam, f.team)
	f.exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,ports,address) VALUES($1,'top_level',$2,'tv',$3,$4,'host','192.168.1.11','8080','127.100.128.3')`, tv, f.team, f.db1, f.admin)
	// Apps on other devices: web is port 8080 of nas, plex port 3000 of a device in member's range.
	f.exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,port,device_id,network_id) VALUES
	 ($1,'machine',$9,'web',$2,$3,'host_port','192.168.1.10',8080,$4,NULL),($5,'machine',$9,'plex',$6,$7,'host_port','10.1.0.9',3000,NULL,$8)`, web, f.db1, f.admin, nas, plex, f.web1, f.member, lan, f.team)
	// nat is cam's IP once more, as a NAT64 address.
	nat := "pn_nat" + f.team
	f.exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,address) VALUES($1,'machine',$4,'nat',$2,$3,'host','64:ff9b::a01:7','127.100.128.4')`, nat, f.web1, f.member, f.team)
	m, o, a := "user:"+f.email(f.member), "user:"+f.email(f.other), "user:"+f.email(f.admin)
	web1 := f.email(f.member) + "/web1"
	policies := []string{
		`{"rules": []}`,
		fmt.Sprintf(`{"allow_private_access": true, "groups": {"group:ops": ["%s", "%s"]}, "tags": {"tag:prod": ["machine:db1", "machine:runner"]},
		  "rules": [
		    {"src": ["%s"], "dst": ["service:db1/nas"], "allow": ["private_access"], "ports": [22, 445]},
		    {"src": ["role:member"], "dst": ["service:db1/tv"], "allow": ["private_access"], "ports": [8080]},
		    {"src": ["group:ops"], "dst": ["service:*"], "allow": ["private_access"]},
		    {"src": ["%s"], "dst": ["service:db1/*"], "deny": ["private_access"], "ports": [445]},
		    {"src": ["%s"], "dst": ["service:db1/nas"], "deny": ["private_access"], "ports": [22]},
		    {"src": ["role:member"], "dst": ["service:runner/app"], "allow": ["private_access"], "ports": [3000]},
		    {"src": ["role:member"], "dst": ["machine:runner"], "deny": ["publish_service"]},
		    {"src": ["%s"], "dst": ["tag:prod"], "deny": ["publish_service", "public_tunnel"]},
		    {"src": ["group:ops"], "dst": ["machine:db1"], "deny": ["public_tunnel"]},
		    {"src": ["%s"], "dst": ["machine:db1", "machine:%s"], "allow": ["exit_node"]}
		  ]}`, o, a, m, o, a, a, o, web1),
		fmt.Sprintf(`{"allow_private_access": false, "rules": [{"src": ["*"], "dst": ["service:%s/*", "service:db1/nas"], "allow": ["private_access"]},
		  {"src": ["role:admin"], "dst": ["machine:*"], "allow": ["exit_node"]}, {"src": ["role:member"], "dst": ["machine:runner"], "deny": ["public_tunnel"]}]}`, web1),
		fmt.Sprintf(`{"allow_private_access": true, "rules": [{"src": ["*"], "dst": ["service:*"], "allow": ["private_access"]},
		  {"src": ["*"], "dst": ["service:%s/lan"], "deny": ["private_access"], "ports": [22]}]}`, web1),
		// Addresses of a range: other reaches parts of it, admin all but parts, its publisher all but one, owner nothing.
		fmt.Sprintf(`{"allow_private_access": true, "rules": [{"src": ["%[2]s"], "dst": ["service:%[1]s/lan/10.1.0.7"], "allow": ["private_access"], "ports": [22, 445]},
		  {"src": ["%[2]s"], "dst": ["service:%[1]s/lan/10.1.0.8/30"], "allow": ["private_access"], "ports": [8080]},
		  {"src": ["%[3]s"], "dst": ["service:%[1]s/*"], "allow": ["private_access"]},
		  {"src": ["%[3]s"], "dst": ["service:%[1]s/lan/10.1.0.0/28"], "deny": ["private_access"], "ports": [445]},
		  {"src": ["*"], "dst": ["service:%[1]s/lan/10.1.0.9"], "deny": ["private_access"]},
		  {"src": ["%[4]s"], "dst": ["service:%[1]s/lan/10.1.0.7"], "deny": ["private_access"]}]}`, web1, o, a, m),
		// What is allowed is denied again: nothing of the range is reached, or known.
		fmt.Sprintf(`{"allow_private_access": true, "rules": [{"src": ["%[2]s"], "dst": ["service:%[1]s/lan/10.1.0.7"], "allow": ["private_access"]},
		  {"src": ["%[2]s"], "dst": ["service:%[1]s/cam"], "deny": ["private_access"]}]}`, web1, o),
		// An app on a device: a rule on it gives and takes that port alone; one on the device takes the app too.
		fmt.Sprintf(`{"allow_private_access": true, "rules": [{"src": ["%s", "%s"], "dst": ["service:db1/web.nas"], "allow": ["private_access"]},
		  {"src": ["%s"], "dst": ["service:db1/nas", "service:%s/*"], "allow": ["private_access"]}, {"src": ["%s"], "dst": ["service:db1/nas"], "deny": ["private_access"]}]}`, m, o, o, web1, m),
		fmt.Sprintf(`{"allow_private_access": true, "rules": [{"src": ["*"], "dst": ["service:*"], "allow": ["private_access"]},
		  {"src": ["role:member"], "dst": ["service:db1/web.nas"], "deny": ["private_access"]}, {"src": ["%s"], "dst": ["service:%s/plex", "service:%s/cam"], "deny": ["private_access"], "ports": [22, 3000]}]}`, m, web1, web1),
		// The same IP behind NAT64: a deny on either closes both, and the IP in the range.
		fmt.Sprintf(`{"allow_private_access": true, "rules": [{"src": ["*"], "dst": ["service:*"], "allow": ["private_access"]},
		  {"src": ["%[2]s"], "dst": ["service:%[1]s/nat"], "deny": ["private_access"]}, {"src": ["%[3]s"], "dst": ["service:%[1]s/cam"], "deny": ["private_access"]},
		  {"src": ["%[4]s"], "dst": ["service:%[1]s/lan/10.1.0.0/28"], "deny": ["private_access"], "ports": [22]}]}`, web1, o, a, m),
	}
	members := []string{f.owner, f.admin, f.member, f.other}
	machines := []string{f.db1, f.runner, f.web1, f.web1b}
	for i, source := range policies {
		f.save(source)
		var inv policy.Inventory
		if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) (err error) {
			inv, err = policyInventoryTx(ctx, tx, Workspace{TeamID: f.team})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if len(inv.Services) != 8 {
			t.Fatalf("inventory services %+v", inv.Services)
		}
		_, c, errs := policy.Validate([]byte(source), inv, policy.Limits{})
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		for _, actor := range members {
			for _, service := range []string{nas, lan, app, cam, tv, web, plex, nat} {
				addresses := []string{""}
				if service == lan {
					addresses = append(addresses, "10.1.0.7", "10.1.0.8", "10.1.0.9", "10.1.0.15", "10.1.0.200")
				}
				for _, address := range addresses {
					for _, port := range []int{0, 22, 445, 3000, 8080} {
						want := c.Decide(actor, policy.Target{Kind: "service", ID: service, Range: address}, policy.ActionPrivateAccess, port).Allowed
						var got bool
						if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.service_reach_allowed($1,$2,$3,nullif($4,0),nullif($5,''))`, actor, f.team, service, port, address).Scan(&got); err != nil {
							t.Fatal(err)
						}
						if got != want {
							t.Errorf("policy %d: %s reach %s %s:%d: SQL %v, Go %v", i, actor, service, address, port, got, want)
						}
					}
				}
			}
			for _, machine := range machines {
				target := policy.Target{Kind: "machine", ID: machine}
				var exit, denied, public bool
				if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.team_exit_node_allowed($1,$2,$3),paperboat.machine_publish_service_denied($1,$2,$3)`, actor, f.team, machine).Scan(&exit, &denied); err != nil {
					t.Fatal(err)
				}
				if want := c.Decide(actor, target, policy.ActionExitNode, 0).Allowed; exit != want {
					t.Errorf("policy %d: %s exit %s: SQL %v, Go %v", i, actor, machine, exit, want)
				}
				if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.tunnel_public_denied($1,$2,$3)`, actor, f.team, machine).Scan(&public); err != nil {
					t.Fatal(err)
				}
				if got := c.Decide(actor, target, policy.ActionPublicTunnel, 0); public != (got.Reason == "denied_by_rule") {
					t.Errorf("policy %d: %s public tunnel on %s: SQL denied %v, Go %+v", i, actor, machine, public, got)
				}
				if want := c.Decide(actor, target, policy.ActionPublishService, 0).Allowed; denied == want {
					t.Errorf("policy %d: %s publish %s: SQL denied %v, Go allowed %v", i, actor, machine, denied, want)
				}
			}
		}
	}
	// The viewer question reads the same functions (this policy has private access off: publishers only).
	f.save(policies[2])
	for _, x := range []struct {
		actor, service string
		want           bool
	}{{f.member, lan, true}, {f.admin, nas, true}, {f.member, nas, false}, {f.owner, nas, false}, {f.owner, app, false}, {f.admin, tv, true}, {f.owner, tv, false}, {f.other, tv, false}, {f.admin, web, true}, {f.member, plex, true}, {f.other, web, false}} {
		var got bool
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.viewer_reaches_service($1,$2)`, x.actor, x.service).Scan(&got); err != nil || got != x.want {
			t.Errorf("viewer_reaches_service(%s, %s) = %v %v, want %v", x.actor, x.service, got, err, x.want)
		}
	}
}

// A deny on a service outlives it: unpublished, the policy stored again by a departure or another edit, and published
// under another name, the target stays closed until the rule is deleted.
func TestADenyOutlivesItsService(t *testing.T) {
	f := newPolicyFixture(t)
	publish := func(id, name, kind, target string, port int) {
		t.Helper()
		f.exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,port,address) VALUES($1,'machine',$8,$2,$3,$4,$5,nullif($6,''),nullif($7::int,0),CASE WHEN $5='host' THEN '127.100.128.1'::inet END)`, id+f.team, name, f.db1, f.owner, kind, target, port, f.team)
	}
	allowed := func(service string, port int) (ok bool) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.service_reach_allowed($1,$2,$3,$4)`, f.member, f.team, service+f.team, port).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	publish("pn_nas", "nas", "host", "192.168.1.10", 0)
	publish("pn_net", "net", "subnet", "10.9.0.0/24", 0)
	publish("pn_web", "web", "port", "", 3000)
	const allow = `{"src": ["*"], "dst": ["service:*"], "allow": ["private_access"]}`
	f.save(fmt.Sprintf(`{"allow_private_access": true, "rules": [%s, {"src": ["user:%s", "user:%s"], "dst": ["service:db1/nas", "service:db1/net", "service:db1/web"], "deny": ["private_access"]}]}`, allow, f.email(f.member), f.email(f.other)))
	f.exec(`DELETE FROM paperboat.machine_port_names WHERE machine_id=$1`, f.db1)
	if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error { return RemoveMemberTx(ctx, tx, f.team, f.other) }); err != nil {
		t.Fatal(err)
	}
	publish("pn_nas2", "nas2", "host", "192.168.1.10", 0)
	publish("pn_cam", "cam", "host", "10.9.0.4", 0)
	publish("pn_web2", "web2", "port", "", 3000)
	closed := func(when string) {
		t.Helper()
		if allowed("pn_nas2", 445) || allowed("pn_cam", 445) || allowed("pn_web2", 3000) {
			t.Fatalf("%s: nas2 %v, cam %v, web2 %v; want all closed", when, allowed("pn_nas2", 445), allowed("pn_cam", 445), allowed("pn_web2", 3000))
		}
	}
	closed("after a member left")
	view, err := f.service.Policy(f.ctx, f.owner, f.team, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"service:db1/192.168.1.10", "service:db1/10.9.0.0/24", "service:db1/3000"} {
		if !strings.Contains(view.Policy, name) {
			t.Fatalf("the file no longer shows the deny on %s:\n%s", name, view.Policy)
		}
	}
	f.save(strings.Replace(view.Policy, `"rules"`, `"groups": {"group:x": []}, "rules"`, 1))
	closed("after an unrelated edit")
	denying, err := f.service.Policy(f.ctx, f.owner, f.team, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.save(`{"allow_private_access": true, "rules": [` + allow + `]}`)
	if !allowed("pn_nas2", 445) || !allowed("pn_cam", 445) {
		t.Fatal("still closed after the rule was deleted")
	}
	// Restoring the version with the deny would bring it back without it: nothing knows the unpublished services any more.
	var invalid *PolicyInvalidError
	if _, err := f.service.RestorePolicy(f.ctx, f.owner, f.team, PolicyRestoreRequest{Version: denying.Version, ExpectedVersion: denying.Version + 1}); !errors.As(err, &invalid) {
		t.Fatalf("restored a version without its denies: %v", err)
	}
}

// A rule on an IP of a network goes with the network's name and outlives it, as one on the whole network does.
func TestAnAddressRuleFollowsItsNetwork(t *testing.T) {
	f := newPolicyFixture(t)
	network := "pn_net" + f.team
	f.exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target) VALUES($1,'machine',$4,'net',$2,$3,'subnet','192.168.31.0/24')`, network, f.db1, f.owner, f.team)
	member := f.email(f.member)
	f.save(fmt.Sprintf(`{"allow_private_access": true, "rules": [{"src": ["user:%[1]s"], "dst": ["service:db1/net/192.168.31.50"], "allow": ["private_access"]},
	 {"src": ["user:%[1]s"], "dst": ["service:db1/net/192.168.31.0/28"], "deny": ["private_access"]}]}`, member))
	allowed := func(service, address string) (ok bool) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.service_reach_allowed($1,$2,$3,22,nullif($4,''))`, f.member, f.team, service, address).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	f.exec(`UPDATE paperboat.machine_port_names SET name='office' WHERE id=$1`, network)
	view, err := f.service.Policy(f.ctx, f.owner, f.team, 0)
	if err != nil || !strings.Contains(view.Policy, "service:db1/office/192.168.31.50") || !strings.Contains(view.Policy, "service:db1/office/192.168.31.0/28") {
		t.Fatalf("renamed: %v\n%s", err, view.Policy)
	}
	if !allowed(network, "192.168.31.50") || allowed(network, "192.168.31.51") || allowed(network, "192.168.31.5") {
		t.Fatal("the rules changed with the name")
	}
	f.exec(`DELETE FROM paperboat.machine_port_names WHERE id=$1`, network)
	f.exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,address) VALUES($1,'machine',$4,'cam',$2,$3,'host','192.168.31.5','127.100.128.1')`, "pn_cam"+f.team, f.db1, f.member, f.team)
	if allowed("pn_cam"+f.team, "") {
		t.Fatal("the denied IP is open again as a device of its own")
	}
	if view, err = f.service.Policy(f.ctx, f.owner, f.team, 0); err != nil || !strings.Contains(view.Policy, "service:db1/192.168.31.0/24/192.168.31.0/28") {
		t.Fatalf("unpublished: %v\n%s", err, view.Policy)
	}
}
