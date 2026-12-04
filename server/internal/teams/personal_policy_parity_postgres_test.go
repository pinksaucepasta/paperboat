package teams

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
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
		{"every port", `{"rules": [{"src": ["*"], "dst": ["machine:*"], "deny": ["private_access", "preview_manage"]}]}`, []string{"preview_launch"}},
		{"previews off keeps tunnels", `{"rules": [{"src": ["*"], "dst": ["machine:web1"], "deny": ["preview_manage"]}]}`, []string{"preview_launch"}},
		{"tunnels off keeps previews", `{"rules": [{"src": ["*"], "dst": ["machine:web1"], "deny": ["tunnel_manage"]}]}`, []string{"tunnel_host"}},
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
			for _, name := range []string{"terminal_host", "ssh_host", "file_receive", "preview_launch", "tunnel_host"} {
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

// Turning previews off in the policy stops the previews already running on the machine, like terminal sessions.
func TestPersonalPreviewDenyStopsRunningPreviews(t *testing.T) {
	f := newPolicyFixture(t)
	preview := "pv_off_" + f.web1
	f.exec(`INSERT INTO paperboat.preview_leases(owner_session_kind,id,endpoint,account_id,actor_id,owner_machine_id,owner_session_id,target_scheme,target_address,access_mode,lease_deadline)
		VALUES('foreground',$1,'https://pv-off-'||md5($1)||'.preview.example.test',$2,$2,$3,'s_'||$1,'http','127.0.0.1:3000','private',now()+interval '1 hour')`, preview, f.member, f.web1)
	cur, err := f.service.Policy(f.ctx, f.member, "personal", 0)
	if err != nil {
		t.Fatal(err)
	}
	req := PolicySaveRequest{Policy: `{"rules": [{"src": ["user:` + f.email(f.member) + `"], "dst": ["machine:web1"], "deny": ["preview_manage"]}]}`, ExpectedVersion: cur.Version}
	_, err = f.service.SavePolicy(f.ctx, f.member, "personal", req)
	var unconfirmed *PolicyUnconfirmedError
	if errors.As(err, &unconfirmed) {
		req.Confirm = unconfirmed.Confirm
		_, err = f.service.SavePolicy(f.ctx, f.member, "personal", req)
	}
	if err != nil {
		t.Fatal(err)
	}
	var state string
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT terminal_state FROM paperboat.preview_leases WHERE id=$1`, preview).Scan(&state); err != nil || state != "stopped" {
		t.Fatalf("preview state %q err %v, want stopped by an owner-only preview deny", state, err)
	}
}
