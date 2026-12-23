package accountdeletion

import (
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/retention"
)

// A deleted account's usage history goes, packed or not, with that of the team deleted with it, and a late report brings
// nothing back. The charged totals stay, and so does another team's history, without the member.
func TestAccountDeletionErasesUsageHistory(t *testing.T) {
	f := newFixture(t)
	u, other := f.user("usage"), f.user("usage_other")
	machine := f.seedPersonal(u)
	own, shared := f.seedTeam(u, "Solo team"), f.seedTeam(other, "Other team", u.ID)
	personal, ownTeam, otherTeam := "personal:"+u.ID, "team:"+own, "team:"+shared
	workspaces := []string{personal, ownTeam, otherTeam}
	report := func(workspace, name string, end time.Time) {
		t.Helper()
		f.exec(`SELECT record_bandwidth($1,$2,'exec',$3,'laptop','',$3,'laptop','relay','managed','n','node',7,0,$4,$4,$5)`, "native:"+workspace+name, workspace, machine, end, u.ID)
	}
	now := time.Now().UTC()
	for _, workspace := range workspaces {
		report(workspace, "old", now.Add(-5*time.Hour))
		report(workspace, "new", now)
		f.exec(`INSERT INTO native_usage_authorities(access_session_id,machine_id,installation_generation,workspace_id,resource_kind,resource_id,resource_name,machine_name,capabilities,admitted_at,expires_at,retain_until)
			VALUES($1,$2,1,$3,'machine',$2,'laptop','laptop','{exec}',now(),now()+interval '1 hour',now()+interval '8 days')`, "usage_"+workspace, machine, workspace)
	}
	f.exec(`SELECT * FROM pack_bandwidth(10000,now()-interval '2 hours')`)
	f.exec(`INSERT INTO billing_workspace_usage_periods(workspace_id,period_start,period_end,included_bytes,consumed_bytes) VALUES($1,now()-interval '1 day',now()+interval '1 day',100,42)`, "bw_"+u.ID)
	left := func(table, workspace string) int {
		t.Helper()
		if table == "bandwidth_paths" || table == "native_usage_authorities" {
			return f.count(`SELECT count(*) FROM `+table+` WHERE workspace_id=$1`, workspace)
		}
		return f.count(`SELECT count(*) FROM `+table+` WHERE workspace_hash=hashtextextended($1,0)`, workspace)
	}
	tables := []string{"bandwidth_paths", "native_usage_authorities", "bandwidth_events", "bandwidth_packed", "bandwidth_hourly"}
	for _, table := range tables {
		for _, workspace := range workspaces {
			if left(table, workspace) == 0 {
				t.Fatalf("no %s of %s to delete", table, workspace)
			}
		}
	}
	if err := f.svc.Delete(t.Context(), u, time.Now(), u.PrimaryEmail); err != nil {
		t.Fatal(err)
	}
	for _, workspace := range []string{personal, ownTeam} {
		if left("bandwidth_paths", workspace) != 0 || left("native_usage_authorities", workspace) != 0 {
			t.Errorf("the deletion left usage names of %s", workspace)
		}
		report(workspace, "late", now)
		if left("bandwidth_paths", workspace) != 0 {
			t.Errorf("a late report brought %s back", workspace)
		}
	}
	if _, err := retention.Run(t.Context(), f.store, config.Default().Retention); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		for _, workspace := range []string{personal, ownTeam} {
			if n := left(table, workspace); n != 0 {
				t.Errorf("%d rows of %s in %s after deletion", n, workspace, table)
			}
		}
		if left(table, otherTeam) == 0 {
			t.Errorf("the other team lost its %s", table)
		}
	}
	if n := f.count(`SELECT count(*) FROM bandwidth_paths WHERE actor_account_id=$1`, u.ID); n != 0 {
		t.Errorf("%d usage names still name the deleted member", n)
	}
	if n := f.count(`SELECT consumed_bytes::int FROM billing_workspace_usage_periods WHERE workspace_id=$1`, "bw_"+u.ID); n != 42 {
		t.Errorf("charged total = %d, want the 42 the invoice stands on", n)
	}
}
