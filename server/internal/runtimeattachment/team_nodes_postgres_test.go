package runtimeattachment

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// team makes a paid team of somebody else in which the fixture's account is an admin; the fixture's machine stays personal.
func (f *regionFixture) team(t *testing.T, name string) string {
	t.Helper()
	team, owner := f.prefix+"_"+name, f.prefix+"_owner_"+name
	t.Cleanup(func() {
		for _, step := range [][2]string{
			{`DELETE FROM endpoints WHERE tunnel_id IN (SELECT id FROM tunnels WHERE owner_team_id=$1)`, team},
			{`DELETE FROM tunnels WHERE owner_team_id=$1`, team},
			{`DELETE FROM workspace_edge_sets WHERE scope_id=$1`, team},
			{`DELETE FROM team_resource_bindings WHERE team_id=$1`, team},
			{`DELETE FROM billing_workspaces WHERE team_id=$1`, team},
			{`DELETE FROM team_members WHERE team_id=$1`, team},
			{`DELETE FROM teams WHERE team_id=$1`, team},
			{`DELETE FROM users WHERE id=$1`, owner},
		} {
			if _, err := f.database.SQL().ExecContext(f.ctx, step[0], step[1]); err != nil {
				t.Errorf("%s: %v", step[0], err)
			}
		}
	})
	f.exec(t, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, owner)
	f.exec(t, `INSERT INTO teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	f.exec(t, `INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'admin',true)`, team, owner, f.account)
	f.exec(t, `INSERT INTO billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('bw_'||$1,$1,'active','team-pro',3,now()-interval '1 hour',now()+interval '1 hour')`, team)
	return team
}

// tunnel starts a web tunnel of the machine in the workspace team ("": personal).
func (f *regionFixture) tunnel(t *testing.T, name, team string) string {
	t.Helper()
	id := f.prefix + "_" + name
	f.lease(t, testutil.LeasedTunnel{ID: id, Host: strings.ReplaceAll(id, "_", "-") + ".tunnel.example.test", Team: team, AccessMode: "private"})
	return id
}

// placed attaches the machine, has its carriers ready and its tunnels given to them, and returns its nodes.
func (f *regionFixture) placed(t *testing.T) []string {
	t.Helper()
	nodes, _ := f.attach(t)
	f.exec(t, `UPDATE runtime_carrier_attachments SET ready=true,ever_ready=true WHERE route_id=$1 AND drain_until IS NULL`, f.route)
	if err := f.database.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error { return endpoints.SyncAgentTunnelsTx(ctx, tx, f.machine) }); err != nil {
		t.Fatal(err)
	}
	return sorted(nodes)
}

// serving is the nodes that serve the tunnel.
func (f *regionFixture) serving(t *testing.T, tunnel string) []string {
	t.Helper()
	got := f.text(t, `SELECT coalesce(string_agg(DISTINCT edge_node_id,',' ORDER BY edge_node_id),'') FROM endpoint_edge_assignments WHERE endpoint_id=$1 AND desired='active'`, tunnel)
	if got == "" {
		return nil
	}
	return strings.Split(got, ",")
}

// allowed reports whether node may go on holding the machine's carrier. The check of one and the check of a whole node have to agree.
func (f *regionFixture) allowed(t *testing.T, node string) bool {
	t.Helper()
	one := f.text(t, `SELECT runtime_carrier_valid($1,n.id,n.process_epoch,false)::text FROM control_tunnel_nodes n WHERE n.id=$2`, f.route, node)
	all := f.text(t, `SELECT ($1 IN (SELECT runtime_carriers_valid(n.id,n.process_epoch,false,ARRAY[$3]::text[])))::text FROM control_tunnel_nodes n WHERE n.id=$2`, f.route, node, f.machine)
	every := f.text(t, `SELECT ($1 IN (SELECT runtime_carriers_valid(n.id,n.process_epoch,false,NULL)))::text FROM control_tunnel_nodes n WHERE n.id=$2`, f.route, node)
	if one != all || one != every {
		t.Fatalf("%s: one carrier %s, the machine's of the node %s, all of the node %s", node, one, all, every)
	}
	return one == "true"
}

// teamNodes adds nodes with these names in region and lets them take tunnels.
func (f *regionFixture) teamNodes(t *testing.T, region string, names ...string) (nodes []string) {
	t.Helper()
	for _, name := range names {
		nodes = append(nodes, f.addNode(t, name, region))
	}
	f.exec(t, `UPDATE control_tunnel_nodes SET endpoints_epoch=process_epoch,tunnel_endpoints_epoch=process_epoch WHERE starts_with(id,$1)`, f.prefix)
	return nodes
}

// The workspace a tunnel was made in decides its nodes, not the machine: a personal machine holds connections to a team's nodes, by the same
// two regions of two nodes, while it runs a tunnel of the team. Each tunnel is only ever on nodes of its own workspace.
func TestATeamsTunnelUsesTheTeamsNodes(t *testing.T) {
	f := newRegionFixture(t)
	f.request.Capabilities = movedCapabilities
	red, blue := f.team(t, "red"), f.team(t, "blue")
	near, far, outside := "red_near_"+f.prefix, "red_far_"+f.prefix, "red_out_"+f.prefix
	redNear := f.teamNodes(t, near, "redone", "redtwo", "redthree")
	redFar, redOut := f.teamNodes(t, far, "redfour")[0], f.teamNodes(t, outside, "redfive")[0]
	blueNode := f.teamNodes(t, "blue_"+f.prefix, "blueone")[0]
	f.ownOf(t, "team", red, []string{near, far}, append(slices.Clone(redNear), redFar, redOut)...)
	f.ownOf(t, "team", blue, []string{"blue_" + f.prefix}, blueNode)
	personal := sorted([]string{f.node, f.backupNode})

	// Being in the teams and showing them a personal tunnel changes nothing: it was made in the personal workspace.
	mine := f.tunnel(t, "mine", "")
	f.exec(t, `INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'tunnel',$2,$3,true)`, red, mine, f.account)
	if got := f.placed(t); !slices.Equal(got, personal) {
		t.Fatalf("without a team's tunnel the machine is connected to %v, want %v", got, personal)
	}
	for _, node := range personal {
		if !f.allowed(t, node) {
			t.Errorf("%s may not hold the connection of a machine without a team's tunnel", node)
		}
	}

	redTunnel := f.tunnel(t, "redtunnel", red)
	blueTunnel := f.tunnel(t, "bluetunnel", blue)
	got := f.placed(t)
	var inNear []string
	for _, node := range got {
		if slices.Contains(redNear, node) {
			inNear = append(inNear, node)
		}
	}
	reds := sorted(append(slices.Clone(inNear), redFar))
	if want := sorted(append(append(slices.Clone(personal), reds...), blueNode)); len(inNear) != 2 || !slices.Equal(got, want) {
		t.Fatalf("connected to %v, want the personal two, two of %v, %s and %s", got, redNear, redFar, blueNode)
	}
	told, err := f.service.Tunnels(f.ctx, f.proof, runtimewire.TunnelsRequest{OperationID: f.proof.OperationID})
	if err != nil || len(told) != 3 {
		t.Fatalf("the machine is told of %d tunnels, %v", len(told), err)
	}
	for _, tunnel := range told {
		if want := f.serving(t, tunnel.TunnelID); len(want) == 0 || !slices.Equal(tunnel.EdgeNodeIDs, want) {
			t.Errorf("the machine serves %s on %v, want %v", tunnel.TunnelID, tunnel.EdgeNodeIDs, want)
		}
	}
	for tunnel, want := range map[string][]string{mine: personal, redTunnel: reds, blueTunnel: {blueNode}} {
		if on := f.serving(t, tunnel); !slices.Equal(on, want) {
			t.Errorf("%s is on %v, want %v", tunnel, on, want)
		}
	}
	for _, node := range got {
		if !f.allowed(t, node) {
			t.Errorf("%s may not hold the connection it was given", node)
		}
	}

	// The team's last tunnel ends: its nodes lose the connection at once, everybody else keeps theirs.
	f.endLease(t, redTunnel)
	for _, node := range got {
		if want := !slices.Contains(reds, node); f.allowed(t, node) != want {
			t.Errorf("after red's tunnel ended %s is allowed: %v", node, !want)
		}
	}
	if got, want := f.placed(t), sorted(append(slices.Clone(personal), blueNode)); !slices.Equal(got, want) {
		t.Fatalf("after red's tunnel ended the machine is connected to %v, want %v", got, want)
	}
	if on := f.serving(t, blueTunnel); !slices.Equal(on, []string{blueNode}) {
		t.Fatalf("blue's tunnel is on %v", on)
	}
}

// The personal workspace has nodes of its own as well: each side's node holds the machine's connection, the team's only with its tunnel.
func TestOwnNodesOnBothSidesHoldTheMachine(t *testing.T) {
	f := newRegionFixture(t)
	f.exec(t, `DELETE FROM workspace_edge_sets WHERE scope_id=$1`, f.account)
	f.request.Capabilities = movedCapabilities
	team, region := f.team(t, "red"), "red_"+f.prefix
	node := f.teamNodes(t, region, "redone")[0]
	f.own(t, []string{f.ra}, f.node)
	f.ownOf(t, "team", team, []string{region}, node)
	mine := f.tunnel(t, "mine", "")
	if got := f.placed(t); !slices.Contains(got, f.node) || slices.Contains(got, node) || !f.allowed(t, f.node) {
		t.Fatalf("connected to %v, want %s and not %s", got, f.node, node)
	}
	theirs := f.tunnel(t, "theirs", team)
	if got := f.placed(t); !slices.Contains(got, f.node) || !slices.Contains(got, node) || !f.allowed(t, f.node) || !f.allowed(t, node) {
		t.Fatalf("connected to %v, want %s and %s among them", got, f.node, node)
	}
	if on, team := f.serving(t, mine), f.serving(t, theirs); !slices.Equal(on, []string{f.node}) || !slices.Equal(team, []string{node}) {
		t.Fatalf("the personal tunnel is on %v, the team's on %v", on, team)
	}
}

// carrierNotice listens until the function it returns is called, which waits for the notice that makes edges ask about the machine's
// carriers again.
func (f *regionFixture) carrierNotice(t *testing.T) func() {
	t.Helper()
	conn, err := f.database.Pool().Acquire(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(f.ctx, `LISTEN machine_events; SELECT 1`); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		defer func() { _ = conn.Hijack().Close(context.Background()) }()
		ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
		defer cancel()
		for {
			notice, err := conn.Conn().WaitForNotification(ctx)
			if err != nil {
				t.Fatalf("no notice: %v", err)
			}
			if notice.Payload == "carrier:" || notice.Payload == "carrier:"+f.route {
				return
			}
		}
	}
}

// Whoever loses the team loses its nodes in the same moment, before the machine or anybody else asks for anything.
func TestATeamsNodesAreLeftAtOnce(t *testing.T) {
	for name, change := range map[string]string{
		"left the team":  `UPDATE team_members SET active=false WHERE team_id=$1 AND account_id=$2`,
		"suspended team": `UPDATE teams SET suspended=true,suspended_at=now(),suspended_by=$2 WHERE team_id=$1`,
		"unpaid team":    `UPDATE billing_workspaces SET state='canceled',period_end=now()-interval '1 minute' WHERE team_id=$1 AND $2::text IS NOT NULL`,
		"paused tunnel":  `UPDATE tunnels SET desired_state='paused' WHERE owner_team_id=$1 AND account_id=$2`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newRegionFixture(t)
			f.request.Capabilities = movedCapabilities
			team, region := f.team(t, "red"), "red_"+f.prefix
			node := f.teamNodes(t, region, "redone")[0]
			f.ownOf(t, "team", team, []string{region}, node)
			tunnel := f.tunnel(t, "redtunnel", team)
			if got := f.placed(t); !slices.Contains(got, node) || !f.allowed(t, node) {
				t.Fatalf("connected to %v, want %s among them", got, node)
			}
			noticed := f.carrierNotice(t)
			f.exec(t, change, team, f.account)
			noticed()
			if f.allowed(t, node) || !f.allowed(t, f.node) {
				t.Fatalf("the team's node may hold the connection: %v, the personal one: %v", f.allowed(t, node), f.allowed(t, f.node))
			}
			if got := f.placed(t); slices.Contains(got, node) || len(got) != 2 {
				t.Fatalf("connected to %v afterwards", got)
			}
			if on := f.serving(t, tunnel); len(on) != 0 {
				t.Fatalf("the team's tunnel went to %v", on)
			}
		})
	}
}

// One team more than a machine holds connections for is refused where its tunnel is made. One that gets there anyway is left out and logged.
func TestAMachineRunsTunnelsForSixTeams(t *testing.T) {
	f := newRegionFixture(t)
	var teams []string
	for i := range runtimewire.MaximumTunnelTeams + 1 {
		teams = append(teams, f.team(t, fmt.Sprint("team", i)))
	}
	last := teams[len(teams)-1]
	room := func(team string) error {
		return f.database.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
			return tunnelstore.RequireMachineTeamRoomTx(ctx, tx, team, f.machine)
		})
	}
	for i, team := range teams[:len(teams)-1] {
		if err := room(team); err != nil {
			t.Fatalf("team %d: %v", i, err)
		}
		f.tunnel(t, fmt.Sprint("tunnel", i), team)
	}
	for _, team := range []string{"", teams[0]} {
		if err := room(team); err != nil {
			t.Fatalf("another tunnel of %q: %v", team, err)
		}
	}
	if err := room(last); !errors.Is(err, tunnelstore.ErrMachineTeamLimit) || !strings.Contains(err.Error(), "6 teams") {
		t.Fatalf("one team too many: %v", err)
	}
	f.tunnel(t, "tunnelafter", last)
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(before)
	var served []string
	if err := f.database.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		served, err = tunnelTeams(ctx, tx, f.machine)
		return err
	}); err != nil || !slices.Equal(served, teams[:len(teams)-1]) {
		t.Fatalf("served %v, %v", served, err)
	}
	if line := log.String(); !strings.Contains(line, "machine_tunnel_team_limit") || !strings.Contains(line, "teams=7 served=6") {
		t.Fatalf("log %q", line)
	}
}
