package teams

import (
	"context"
	"fmt"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// The SQL that enforces service reach, exit_node and publish_service and shared/policy Decide that explains them agree.
func TestServicePolicySQLMatchesGo(t *testing.T) {
	f := newPolicyFixture(t)
	nas, lan, app := "pn_nas"+f.team, "pn_lan"+f.team, "pn_app"+f.team
	// admin published a LAN host through db1, member a LAN range through web1 (their personal machine), owner a name for
	// runner's port 3000.
	f.exec(`INSERT INTO paperboat.machine_port_names(id,scope,name,machine_id,created_by,kind,target,ports,port) VALUES
	 ($1,'machine','nas',$4,$7,'host','192.168.1.10','445',NULL),($2,'machine','lan',$5,$8,'subnet','10.1.0.0/24',NULL,NULL),
	 ($3,'machine','app',$6,$9,'port',NULL,NULL,3000)`, nas, lan, app, f.db1, f.web1, f.runner, f.admin, f.member, f.owner)
	m, o, a := "user:"+f.email(f.member), "user:"+f.email(f.other), "user:"+f.email(f.admin)
	web1 := f.email(f.member) + "/web1"
	policies := []string{
		`{"rules": []}`,
		fmt.Sprintf(`{"allow_private_access": true, "groups": {"group:ops": ["%s", "%s"]}, "tags": {"tag:prod": ["machine:db1", "machine:runner"]},
		  "rules": [
		    {"src": ["%s"], "dst": ["service:db1/nas"], "allow": ["private_access"], "ports": [22, 445]},
		    {"src": ["group:ops"], "dst": ["service:*"], "allow": ["private_access"]},
		    {"src": ["%s"], "dst": ["service:db1/*"], "deny": ["private_access"], "ports": [445]},
		    {"src": ["%s"], "dst": ["service:db1/nas"], "deny": ["private_access"], "ports": [22]},
		    {"src": ["role:member"], "dst": ["service:runner/app"], "allow": ["private_access"], "ports": [3000]},
		    {"src": ["role:member"], "dst": ["machine:runner"], "deny": ["publish_service"]},
		    {"src": ["%s"], "dst": ["tag:prod"], "deny": ["publish_service"]},
		    {"src": ["%s"], "dst": ["machine:db1", "machine:%s"], "allow": ["exit_node"]}
		  ]}`, o, a, m, o, a, a, o, web1),
		fmt.Sprintf(`{"allow_private_access": false, "rules": [{"src": ["*"], "dst": ["service:%s/*", "service:db1/nas"], "allow": ["private_access"]},
		  {"src": ["role:admin"], "dst": ["machine:*"], "allow": ["exit_node"]}]}`, web1),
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
		if len(inv.Services) != 3 {
			t.Fatalf("inventory services %+v", inv.Services)
		}
		_, c, errs := policy.Validate([]byte(source), inv, policy.Limits{})
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		for _, actor := range members {
			for _, service := range []string{nas, lan, app} {
				for _, port := range []int{0, 22, 445, 3000, 8080} {
					want := c.Decide(actor, policy.Target{Kind: "service", ID: service}, policy.ActionPrivateAccess, port).Allowed
					var got bool
					if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.service_reach_allowed($1,$2,$3,nullif($4,0))`, actor, f.team, service, port).Scan(&got); err != nil {
						t.Fatal(err)
					}
					if got != want {
						t.Errorf("policy %d: %s reach %s:%d: SQL %v, Go %v", i, actor, service, port, got, want)
					}
				}
			}
			for _, machine := range machines {
				target := policy.Target{Kind: "machine", ID: machine}
				var exit, denied bool
				if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.team_exit_node_allowed($1,$2,$3),paperboat.machine_publish_service_denied($1,$3)`, actor, f.team, machine).Scan(&exit, &denied); err != nil {
					t.Fatal(err)
				}
				if want := c.Decide(actor, target, policy.ActionExitNode, 0).Allowed; exit != want {
					t.Errorf("policy %d: %s exit %s: SQL %v, Go %v", i, actor, machine, exit, want)
				}
				if want := c.Decide(actor, target, policy.ActionPublishService, 0).Allowed; denied == want {
					t.Errorf("policy %d: %s publish %s: SQL denied %v, Go allowed %v", i, actor, machine, denied, want)
				}
			}
		}
	}
	// The exported helpers read the same functions (the last policy has private access off: publishers only).
	for _, x := range []struct {
		actor, service string
		want           bool
	}{{f.member, lan, true}, {f.admin, nas, true}, {f.member, nas, false}, {f.owner, app, false}} {
		got, err := ServiceReachAllowed(f.ctx, f.store.SQL(), x.actor, x.service)
		if err != nil || got != x.want {
			t.Errorf("ServiceReachAllowed(%s, %s) = %v %v, want %v", x.actor, x.service, got, err, x.want)
		}
	}
	if denied, err := PublishServiceDenied(f.ctx, f.store.SQL(), f.owner, f.db1); err != nil || denied {
		t.Fatalf("publish on db1 under the last policy: %v %v", denied, err)
	}
}
