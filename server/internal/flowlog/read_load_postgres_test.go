//go:build load

package flowlog

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// The plan and time of a page for a team of a million flows in 90 days: everything, a member with one machine and few
// flows, and one with none. Tag load; an isolated database only.
func TestLoadOwnFlowsOnPostgres(t *testing.T) {
	f := newReadFixture(t)
	ws, mine := "team:"+f.team, "fl_mine_"+f.suffix
	f.exec(`INSERT INTO user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$1,'linux','amd64','/workspace','online','occupied',true,1)`, mine, f.member)
	add := `INSERT INTO flow_events(flow_key,workspace_id,dst_machine_id,src_account_id,consumer,path_mode,started_at,last_seen,ended_at,outcome,final_sequence,finalized_at)
 SELECT $6||g||'_'||$1,$2,CASE WHEN $4='' THEN 'fl_busy_'||g%200 ELSE $4 END,CASE WHEN $5='' THEN 'fl_person_'||g%50 ELSE $5 END,'ssh','direct',t,t,t,'allowed',g,t FROM (SELECT g,now()-g*interval '89 days'/$3 AS t FROM generate_series(1,$3::int) g) g`
	f.exec(add, f.suffix, ws, 1_000_000, "", "", "busy")
	f.exec(add, f.suffix, ws, 40, mine, "", "mine")
	f.exec(add, f.suffix, ws, 20, "", f.member, "did")
	f.exec(`VACUUM ANALYZE flow_events`)
	r := f.reader()
	for _, c := range []struct {
		name, account string
		flows         int
	}{{"everything", f.owner, 50}, {"a member's own", f.member, 50}, {"a member with nothing", f.billing, 0}} {
		var took []time.Duration
		for range 15 { // past the five plans made for the values
			started := time.Now()
			p, err := r.List(t.Context(), c.account, f.teamScope(), Query{})
			if err != nil || len(p.Flows) != c.flows {
				t.Fatalf("%s: %d flows, %v", c.name, len(p.Flows), err)
			}
			took = append(took, time.Since(started))
		}
		slices.Sort(took)
		t.Logf("%-24s median %v, slowest %v", c.name, took[7], took[14])
	}
	for _, account := range []string{f.member, f.billing} {
		if err := f.store.InTx(t.Context(), func(ctx context.Context, tx *db.Tx) error {
			_, own, err := r.authorizeTx(ctx, tx, account, workspace.Scope{ID: f.team, TeamID: f.team})
			if err != nil {
				return err
			}
			limited, machines, since := limits(own)
			rows, err := tx.Query(ctx, `EXPLAIN (ANALYZE,BUFFERS) `+flowsSQL, ws, (90 * 24 * time.Hour).Seconds(), nil, 0, "", "", "", "", nil, nil, 51, limited, machines, since)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					return err
				}
				t.Log(line)
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
	}
}
