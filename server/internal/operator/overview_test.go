package operator

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// The first page counts what the lists it links to show, and gives each role only the parts it may read.
func TestOverviewCountsWhatTheListsShowOnPostgres(t *testing.T) {
	customerTest(t, func(ctx context.Context, tx *db.Tx, s *Service, exec func(string, ...any), read func(auth.Role, string, string, string, int) any) {
		before := read("admin", "overview", "", "", 1).(Overview)
		x := fmt.Sprint(time.Now().UnixNano())
		exec(`INSERT INTO users(id,workos_subject,primary_email,status,created_at) SELECT 'usr_'||n||$1::text,'usr_'||n||$1::text,'u'||n||$1::text,CASE WHEN n=4 THEN 'deleted' ELSE 'active' END,now()-n*interval '3 days' FROM generate_series(1,4) n`, x)
		exec(`INSERT INTO billing_workspaces(id,user_id,state,quantity) VALUES('personal:usr_3'||$1::text,'usr_3'||$1::text,'past_due',1),('personal:usr_4'||$1::text,'usr_4'||$1::text,'past_due',1)`, x)
		exec(`INSERT INTO teams(team_id,owner_account,generation,display_name,created_at) VALUES('team_'||$1::text,'usr_1'||$1::text,1,'T',now()-interval '30 days')`, x)
		exec(`INSERT INTO billing_workspaces(id,team_id,state,quantity) VALUES('team:'||$1::text,'team_'||$1::text,'unpaid',1)`, x)
		exec(`INSERT INTO user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,alias,online,last_seen_at,created_at)
 SELECT 'host_'||n||$1::text,'usr_1'||$1::text,'host_'||n||$1::text,'linux','amd64','/w',CASE WHEN n=3 THEN 'offline' ELSE 'online' END,'occupied','m'||n,n<3,now(),now()-n*interval '3 days' FROM generate_series(1,3) n`, x)
		exec(`INSERT INTO selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 SELECT n||'_'||$1::text,n||'_'||$1::text,sha256((n||$1::text)::bytea),sha256((n||$1::text)::bytea),'test',n,'tunnel',scope,'',n||'_'||$1::text,true FROM (VALUES('node','global'),('own','account')) v(n,scope)`, x)
		exec(`INSERT INTO node_capacity_daily(node_id,day,bytes_in,bytes_out) VALUES('node_'||$1::text,(now() AT TIME ZONE 'UTC')::date,30,12),('node_'||$1::text,(now() AT TIME ZONE 'UTC')::date-40,1000,1000),('own_'||$1::text,(now() AT TIME ZONE 'UTC')::date,500,500)`, x)

		after := read("admin", "overview", "", "", 1).(Overview)
		for _, c := range []struct {
			what      string
			got, want int64
		}{
			{"users", after.Users.Total - before.Users.Total, 3}, {"new users", after.Users.NewWeek - before.Users.NewWeek, 2}, {"unpaid users", after.Users.Unpaid - before.Users.Unpaid, 1},
			{"teams", after.Teams.Total - before.Teams.Total, 1}, {"new teams", after.Teams.NewWeek - before.Teams.NewWeek, 0}, {"unpaid teams", after.Teams.Unpaid - before.Teams.Unpaid, 1},
			{"machines", after.Machines.Total - before.Machines.Total, 3}, {"online machines", after.Machines.Online - before.Machines.Online, 2}, {"new machines", after.Machines.NewWeek - before.Machines.NewWeek, 2},
			{"traffic of our own servers this month", *after.TrafficMonthBytes - *before.TrafficMonthBytes, 42},
			{"the users' list of unpaid", read("support", "accounts", "state=unpaid", "", 1).(AccountPage).Total, after.Users.Unpaid},
			{"the teams' list of unpaid", read("support", "teams", "state=unpaid", "", 1).(TeamPage).Total, after.Teams.Unpaid},
			{"the list of online machines", read("support", "machines", "state=online", "", 1).(MachinePage).Total, after.Machines.Online},
		} {
			if c.got != c.want {
				t.Errorf("%s: %d, want %d", c.what, c.got, c.want)
			}
		}
		if v := read("support", "overview", "", "", 1).(Overview); v.Users == nil || v.TrafficMonthBytes != nil || v.Release != nil {
			t.Errorf("support reads %+v", v)
		}
		if v := read("operations", "overview", "", "", 1).(Overview); v.Users != nil || v.Teams != nil || v.TrafficMonthBytes == nil {
			t.Errorf("operations reads %+v", v)
		}
	})
}
