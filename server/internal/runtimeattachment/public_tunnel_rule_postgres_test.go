package runtimeattachment

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/ingressprojection"
)

// A person's own rule against public tunnels stops the one that is already running on their machine.
func TestAPersonalRuleStopsARunningPublicTunnelOnPostgres(t *testing.T) {
	f, _, _, _ := engineTunnelOnBothEdges(t)
	f.controlSession(t)
	expect := func(what string, want bool) {
		t.Helper()
		decisions, err := ingressprojection.SQLIngressSource{DB: f.database, Quota: openQuota{}}.Edge(f.ctx, f.node, f.edge.ProcessEpoch)
		if err != nil {
			t.Fatal(err)
		}
		served := false
		for _, decision := range decisions {
			served = served || decision.Binding.RouteID == "route_"+f.prefix
		}
		if served != want {
			t.Errorf("%s: served=%v, want %v", what, served, want)
		}
	}
	expect("without a rule", true)
	t.Cleanup(func() {
		_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM workspace_policies WHERE owner_account=$1`, f.account)
	})
	f.exec(t, `INSERT INTO workspace_policies(owner_account,version,source,digest) VALUES($1,1,'{}','sha256:x')`, f.account)
	f.exec(t, `INSERT INTO workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,1,true,'all','','all_machines','','public_tunnel',int4range(1,65535,'[]') FROM workspace_policies WHERE owner_account=$1`, f.account)
	expect("under a rule against public tunnels", false)
}
