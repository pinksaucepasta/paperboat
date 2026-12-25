package teams

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// A deny in a machine's personal policy beats its owner (the policy is the one way to turn a service off): one table of
// cases run against shared/policy Decide and the SQL that enforces it (machine_capability_allowed), plus the switch
// column a src ["*"] deny turns off for everyone (machine_policy_denies, refresh_machine_switches).
func TestPersonalPolicyDenySQLMatchesGo(t *testing.T) {
	f := newPolicyFixture(t)
	savePersonal := func(source string) {
		t.Helper()
		cur, err := f.service.Policy(f.ctx, f.member, "personal", 0)
		if err != nil {
			t.Fatal(err)
		}
		req := PolicySaveRequest{Policy: source, ExpectedVersion: cur.Version}
		_, err = f.service.SavePolicy(f.ctx, f.member, "personal", req)
		var unconfirmed *PolicyUnconfirmedError
		if errors.As(err, &unconfirmed) {
			req.Confirm = unconfirmed.Confirm
			_, err = f.service.SavePolicy(f.ctx, f.member, "personal", req)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, source string
		off          []string // machine-wide off: switch names missing from the column
	}{
		{"no rules", `{"rules": []}`, nil},
		{"everyone off", `{"rules": [{"src": ["*"], "dst": ["machine:web1"], "deny": ["terminal", "exec", "files"]}]}`, []string{"terminal_host", "file_receive"}},
		{"owner only", `{"rules": [{"src": ["user:` + f.email(f.member) + `"], "dst": ["machine:web1"], "deny": ["managed_ssh"]}]}`, nil},
		{"partial port deny takes only those ports", `{"rules": [{"src": ["*"], "dst": ["machine:*"], "deny": ["private_access"], "ports": [5432]}]}`, nil},
		{"every port", `{"rules": [{"src": ["*"], "dst": ["machine:*"], "deny": ["private_access", "tunnel_manage"]}]}`, []string{"tunnel_host"}},
		{"tunnels off", `{"rules": [{"src": ["*"], "dst": ["machine:web1"], "deny": ["tunnel_manage"]}]}`, []string{"tunnel_host"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			savePersonal(tc.source)
			var inv policy.Inventory
			if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) (err error) {
				inv, err = policyInventoryTx(ctx, tx, Workspace{Owner: f.member})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			_, c, errs := policy.Validate([]byte(tc.source), inv, policy.Limits{})
			if len(errs) > 0 {
				t.Fatal(errs)
			}
			target := policy.Target{Kind: "machine", ID: f.web1}
			for _, capability := range policy.MachineCapabilities {
				want := c.Decide(f.member, target, capability, 0).Allowed
				var got bool
				if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.machine_capability_allowed($1,$2,$3)`, f.member, f.web1, capability).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Errorf("%s: SQL %v, Go %v", capability, got, want)
				}
			}
			for _, port := range []int{22, 5432} { // a deny on some ports limits the owner on those ports
				want := c.Decide(f.member, target, policy.ActionPrivateAccess, port).Allowed
				var denied bool
				if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.machine_policy_denies_port($1,$2,'private_access',$3)`, f.member, f.web1, port).Scan(&denied); err != nil {
					t.Fatal(err)
				}
				if denied == want {
					t.Errorf("private_access port %d: SQL denied %v, Go allowed %v", port, denied, want)
				}
			}
			var column string
			if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT array_to_string(configured_capabilities, ',') FROM paperboat.user_machines WHERE id=$1`, f.web1).Scan(&column); err != nil {
				t.Fatal(err)
			}
			switches := strings.Split(column, ",")
			for _, name := range []string{"terminal_host", "ssh_host", "file_receive", "tunnel_host"} {
				off := strings.Contains(strings.Join(tc.off, ","), name)
				on := false
				for _, s := range switches {
					on = on || s == name
				}
				if on == off {
					t.Errorf("switch %s on=%v, want off=%v (column %s)", name, on, off, column)
				}
			}
			// The owner manages their tunnel on the machine exactly when tunnel creation is allowed (tunnel_v1 host check).
			var manage, create bool
			if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.tunnel_management_decision($1,'t1',$1,NULL,'public',false,m.user_id,m.owner_team_id,m.configured_capabilities,false,false),
				paperboat.machine_capability_allowed($1,m.id,'tunnel_manage') FROM paperboat.user_machines m WHERE m.id=$2`, f.member, f.web1).Scan(&manage, &create); err != nil {
				t.Fatal(err)
			}
			if manage != create {
				t.Errorf("tunnel manage %v, create %v", manage, create)
			}
		})
	}
}

// A personal policy that turns the terminal off keeps the owner's live exec sessions: exec is its own service.
func TestPersonalTerminalDenyKeepsExecSessions(t *testing.T) {
	f := newPolicyFixture(t)
	cli, live := "cli_x_"+f.web1, "acc_exec_"+f.web1
	f.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,'client','x','desktop','test',ARRAY['machines:connect'],'active',now(),now())`, cli, f.member)
	for _, s := range [][2]string{{live, "exec"}, {"acc_term_" + f.web1, "terminal"}} {
		f.exec(`INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,helper_terminal_session_id,expires_at,capabilities,operation_id)
			VALUES('control_plane_signed',$1,$2,$3,$2,$4,'https://invalid.test','h_'||$1,now()+interval '1 hour',ARRAY[$5],'op')`, s[0], f.web1, f.member, cli, s[1])
	}
	cur, err := f.service.Policy(f.ctx, f.member, "personal", 0)
	if err != nil {
		t.Fatal(err)
	}
	req := PolicySaveRequest{Policy: `{"rules": [{"src": ["*"], "dst": ["machine:web1"], "deny": ["terminal"]}]}`, ExpectedVersion: cur.Version}
	_, err = f.service.SavePolicy(f.ctx, f.member, "personal", req)
	var unconfirmed *PolicyUnconfirmedError
	if errors.As(err, &unconfirmed) {
		req.Confirm = unconfirmed.Confirm
		_, err = f.service.SavePolicy(f.ctx, f.member, "personal", req)
	}
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{live: "active", "acc_term_" + f.web1: "revoked"} {
		var state string
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT state FROM paperboat.user_machine_access_sessions WHERE id=$1`, id).Scan(&state); err != nil || state != want {
			t.Errorf("%s: state %q err %v, want %s", id, state, err, want)
		}
	}
}

// Turning tunnels off in the policy ends the temporary tunnels already running on the machine, like terminal sessions,
// and gives their domains up; a lasting tunnel stays its owner's.
func TestPersonalTunnelDenyEndsRunningTemporaryTunnels(t *testing.T) {
	f := newPolicyFixture(t)
	running, lasting := "tun_off_"+f.web1, "tun_kept_"+f.web1
	host := strings.ReplaceAll(running, "_", "-")
	testutil.LeasedTunnel{ID: running, Host: host + ".tunnels.example.test", Account: f.member, Machine: f.web1}.Insert(t, f.store.SQL())
	domain := testutil.VerifiedWorkspaceDomain(t, f.store.SQL(), f.member, "", host+".example.test")
	f.exec(`INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,workspace_domain_id)
		VALUES('dom_'||$1,$2,$1,'rte_'||$1||'_default','app.'||$3||'.example.test','exact','c','t',$4)`, running, f.member, host, domain)
	f.exec(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id)
		VALUES($1,$2,$1,$3,$4,$5,$2)`, lasting, f.member, testutil.EndpointID(lasting), "https://kept-"+host+".tunnels.example.test", f.web1)
	cur, err := f.service.Policy(f.ctx, f.member, "personal", 0)
	if err != nil {
		t.Fatal(err)
	}
	req := PolicySaveRequest{Policy: `{"rules": [{"src": ["user:` + f.email(f.member) + `"], "dst": ["machine:web1"], "deny": ["tunnel_manage"]}]}`, ExpectedVersion: cur.Version}
	_, err = f.service.SavePolicy(f.ctx, f.member, "personal", req)
	var unconfirmed *PolicyUnconfirmedError
	if errors.As(err, &unconfirmed) {
		req.Confirm = unconfirmed.Confirm
		_, err = f.service.SavePolicy(f.ctx, f.member, "personal", req)
	}
	if err != nil {
		t.Fatal(err)
	}
	var ended, stays string
	var released bool
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT t.desired_state||'/'||coalesce(l.end_reason,'running'),(SELECT desired_state FROM paperboat.tunnels WHERE id=$2),
		(SELECT deleted_at IS NOT NULL AND quarantine_until>now() FROM paperboat.tunnel_domains WHERE tunnel_id=$1)
		FROM paperboat.tunnels t JOIN paperboat.tunnel_leases l ON l.tunnel_id=t.id WHERE t.id=$1`, running, lasting).Scan(&ended, &stays, &released); err != nil || ended != "deleted/stopped" || stays != "active" || !released {
		t.Fatalf("temporary tunnel %q (domain given up: %v), lasting tunnel %q, err %v; want deleted/stopped, true, active", ended, released, stays, err)
	}
}
