package flowlog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
)

type fixture struct {
	t                     *testing.T
	store                 *db.DB
	s                     string
	owner, member, free   string
	stranger, team        string
	machine, freeMachine  string
	srcMachine, session   string
	ownerEndpoint, client string
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.store.SQL().ExecContext(context.Background(), q, args...); err != nil {
		f.t.Fatal(err)
	}
}

func openFixture(t *testing.T) *fixture {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	s := fmt.Sprint(time.Now().UnixNano())
	f := &fixture{t: t, store: store, s: s, owner: "fl_owner_" + s, member: "fl_member_" + s, free: "fl_free_" + s, stranger: "fl_stranger_" + s,
		team: "fl-team-" + s, machine: "fl_m_" + s, freeMachine: "fl_fm_" + s, srcMachine: "fl_src_" + s, session: "fl_session_" + s,
		ownerEndpoint: "fl_cli_" + s, client: "fl_client_" + s}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM paperboat.flow_events WHERE dst_machine_id LIKE 'fl\_%'||$1`,
			`DELETE FROM paperboat.flow_ingest_hours WHERE machine_id LIKE 'fl\_%'||$1`,
			`DELETE FROM paperboat.native_usage_authorities WHERE machine_id LIKE 'fl\_%'||$1`,
			`DELETE FROM paperboat.user_machine_access_sessions WHERE id LIKE 'fl\_%'||$1`,
			`DELETE FROM paperboat.cli_client_sessions WHERE id LIKE 'fl\_%'||$1`,
			`DELETE FROM paperboat.peer_network_identities WHERE user_id LIKE 'fl\_%'||$1`,
			`DELETE FROM paperboat.peer_endpoint_certificates WHERE user_id LIKE 'fl\_%'||$1`,
			`DELETE FROM paperboat.user_machines WHERE id LIKE 'fl\_%'||$1`,
			`DELETE FROM paperboat.billing_workspaces WHERE user_id LIKE 'fl\_%'||$1`,
			`DELETE FROM paperboat.billing_workspaces WHERE team_id LIKE 'fl-team-'||$1`,
			`DELETE FROM paperboat.team_resource_bindings WHERE team_id LIKE 'fl-team-'||$1`,
			`DELETE FROM paperboat.team_members WHERE team_id LIKE 'fl-team-'||$1`,
			`DELETE FROM paperboat.control_tunnel_nodes WHERE id LIKE 'fl\_%'||$1`,
			`DELETE FROM paperboat.teams WHERE team_id LIKE 'fl-team-'||$1`,
		} {
			if _, err := store.SQL().ExecContext(context.Background(), q, s); err != nil {
				t.Error(err)
			}
		}
	})
	for _, u := range []string{f.owner, f.member, f.free, f.stranger} {
		f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, u)
	}
	// owner is on Pro (paid personal workspace); free is not.
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,user_id,state,quantity,period_start,period_end) VALUES('personal:'||$1,$1,'active',1,now()-interval '1 day',now()+interval '29 days')`, f.owner)
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, f.team, f.owner)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.team, f.member)
	// A paid team: its members' access to the shared machine is decided there.
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active',2,now()-interval '1 day',now()+interval '30 days')`, f.team)
	for _, m := range [][2]string{{f.machine, f.owner}, {f.freeMachine, f.free}, {f.srcMachine, f.member}} {
		f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation,alias) VALUES($1,$2,$1,'linux','amd64','/workspace','online','occupied',true,1,translate($1,'_','-'))`, m[0], m[1])
	}
	// owner's machine is shared into the team.
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, f.team, f.machine, f.owner)
	// member's source machine endpoint and owner's CLI endpoint.
	for _, e := range []struct{ user, endpoint, role string }{{f.member, f.srcMachine, "machine"}, {f.owner, f.ownerEndpoint, "cli"}} {
		f.exec(`INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,issued_at,expires_at,key_id,signer_public_key)
VALUES(sha256(convert_to('q'||$2,'UTF8')),$1,$2,$3,1,1,decode(repeat('00',200),'hex'),sha256(convert_to('k'||$2,'UTF8')),now()-interval '1 minute',now()+interval '1 day','key',sha256(convert_to('k'||$2,'UTF8')))`, e.user, e.endpoint, e.role)
		f.exec(`INSERT INTO paperboat.peer_network_identities(user_id,endpoint_id,role,machine_id,endpoint_generation,machine_generation,key_generation,wireguard_public_key,quic_certificate_fingerprint,virtual_address,created_at,updated_at)
VALUES($1,$2,$3,CASE WHEN $3='machine' THEN $2 END,1,CASE WHEN $3='machine' THEN 1 ELSE 0 END,1,sha256(convert_to('wg'||$2,'UTF8')),sha256(convert_to('q'||$2,'UTF8')),('100.74.'||(abs(hashtext($2))%200)||'.'||(1+abs(hashtext($2||'x'))%200))::inet,now(),now())`, e.user, e.endpoint, e.role)
	}
	// member's terminal access to owner's personal machine, decided in the team (a machine shared into a team).
	f.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,$1,'Flows','desktop','linux',ARRAY['account:read'],'active',now(),now())`, f.client, f.member)
	f.exec(`INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,helper_terminal_session_id,expires_at,created_at,capabilities,team_id) VALUES('control_plane_signed',$1,$2,$3,$2,$4,'','fixture',now()+interval '1 hour',now()-interval '1 hour',ARRAY['terminal']::text[],$5)`, f.session, f.machine, f.member, f.client, f.team)
	return f
}

func (f *fixture) service(edit func(*config.Business)) *Service {
	cfg := config.Default().Business
	if edit != nil {
		edit(&cfg)
	}
	return New(f.store, cfg)
}

var idCounter int

func newID() string {
	idCounter++
	return fmt.Sprintf("%032x", idCounter+int(time.Now().UnixNano()%1e9)*1000)
}

func openFlow(now time.Time) nativeflow.Flow {
	return nativeflow.Flow{ID: newID(), Outcome: "allowed", Consumer: "terminal", Mode: "direct", StartedAt: now.Add(-time.Minute), LastSeen: now, Count: 1}
}

// deniedFlow is a host refusal as the host sends it: final, ended at its last sighting.
func deniedFlow(now time.Time, reason string) nativeflow.Flow {
	fl := openFlow(now)
	fl.Outcome, fl.Reason, fl.EndedAt, fl.CloseReason = "denied", reason, &fl.LastSeen, "closed"
	return fl
}

type stored struct {
	workspace                                 string
	srcAccount, srcEmail, srcMachine, session sql.NullString
	up, down                                  int64
	final                                     sql.NullInt64
	ended                                     sql.NullTime
	path                                      string
	node                                      sql.NullString
}

func (f *fixture) row(machine, id string) (stored, bool) {
	f.t.Helper()
	var r stored
	err := f.store.SQL().QueryRowContext(context.Background(), `SELECT workspace_id,src_account_id,src_email,src_machine_id,access_session_id,bytes_up,bytes_down,final_sequence,ended_at,path_mode,node_id FROM paperboat.flow_events WHERE flow_key=$1`, "h:"+machine+":"+id).
		Scan(&r.workspace, &r.srcAccount, &r.srcEmail, &r.srcMachine, &r.session, &r.up, &r.down, &r.final, &r.ended, &r.path, &r.node)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return r, true
}

func ingest(t *testing.T, s *Service, machine string, batch nativeflow.Batch) nativeflow.Receipt {
	t.Helper()
	receipt, err := s.Ingest(context.Background(), machine, 1, batch)
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func TestFlowIngestOnPostgres(t *testing.T) {
	f := openFixture(t)
	now := time.Now().UTC()

	t.Run("validation rejects by index", func(t *testing.T) {
		s := f.service(nil)
		bad := func(edit func(*nativeflow.Flow)) nativeflow.Flow {
			fl := deniedFlow(now, "scope")
			edit(&fl)
			return fl
		}
		ended := now.Add(-2 * time.Minute)
		batch := nativeflow.Batch{Flows: []nativeflow.Flow{
			bad(func(*nativeflow.Flow) {}), // 0 valid
			bad(func(fl *nativeflow.Flow) { fl.ID = "A" + fl.ID[1:] }),
			bad(func(fl *nativeflow.Flow) { fl.Outcome = "maybe" }),
			bad(func(fl *nativeflow.Flow) { fl.Outcome = "allowed" }), // allowed with a reason
			bad(func(fl *nativeflow.Flow) { fl.Reason = "policy" }),   // a server reason from a host
			bad(func(fl *nativeflow.Flow) { fl.Consumer = "health_probe" }),
			bad(func(fl *nativeflow.Flow) { fl.Target = "a\x00b" }),
			bad(func(fl *nativeflow.Flow) { fl.Target = strings.Repeat("x", nativeflow.MaxTarget+1) }),
			bad(func(fl *nativeflow.Flow) { fl.NodeID = "node" }), // direct with a node
			bad(func(fl *nativeflow.Flow) { fl.LastSeen = now.Add(time.Hour) }),
			bad(func(fl *nativeflow.Flow) { fl.LastSeen = now.Add(-8 * 24 * time.Hour); fl.StartedAt = fl.LastSeen }),
			bad(func(fl *nativeflow.Flow) { fl.EndedAt = &ended; fl.CloseReason = "closed" }), // ended before start
			bad(func(fl *nativeflow.Flow) { fl.EndedAt = nil }),                               // reason without end
			bad(func(fl *nativeflow.Flow) { fl.EndedAt, fl.CloseReason = nil, "" }),           // a refusal that never ended
			bad(func(fl *nativeflow.Flow) { fl.Count = 0 }),
			bad(func(fl *nativeflow.Flow) { fl.UploadBytes = -1 }),
			bad(func(fl *nativeflow.Flow) { fl.PeerAccountID = "bad id" }),
			bad(func(fl *nativeflow.Flow) { // open coalesced row
				fl.Outcome, fl.Reason, fl.Count, fl.EndedAt, fl.CloseReason = "allowed", "", 2, nil, ""
			}),
		}}
		receipt := ingest(t, s, f.machine, batch)
		if len(receipt.Rejected) != len(batch.Flows)-1 || receipt.Rejected[0] != 1 {
			t.Fatalf("rejected %v of %d", receipt.Rejected, len(batch.Flows))
		}
		if _, ok := f.row(f.machine, batch.Flows[0].ID); !ok {
			t.Fatal("the valid flow was not stored")
		}
		if _, err := s.Ingest(context.Background(), f.machine, 1, nativeflow.Batch{Flows: make([]nativeflow.Flow, nativeflow.MaxFlows+1)}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("oversized batch: %v", err)
		}
		for _, dropped := range []int64{-1, nativeflow.MaxDropped + 1} {
			if _, err := s.Ingest(context.Background(), f.machine, 1, nativeflow.Batch{Dropped: dropped}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("dropped %d: %v", dropped, err)
			}
		}
		// A machine of another generation (replaced) owns no flows.
		if r := ingest(t, s, f.machine+"x", nativeflow.Batch{Flows: []nativeflow.Flow{openFlow(now)}}); len(r.Rejected) != 1 {
			t.Fatalf("unknown machine: %v", r.Rejected)
		}
	})

	t.Run("allowed flow needs an authority; workspace and source come from it", func(t *testing.T) {
		s := f.service(nil)
		none := openFlow(now)
		none.AccessSessionID = "fl_nosuch_" + f.s
		body := openFlow(now)
		body.AccessSessionID, body.PeerEndpointID, body.PeerAccountID = f.session, f.srcMachine, f.stranger
		foreign := openFlow(now)
		foreign.AccessSessionID, foreign.PeerEndpointID = f.session, f.ownerEndpoint
		wrongConsumer := openFlow(now)
		wrongConsumer.AccessSessionID, wrongConsumer.Consumer = f.session, "exec"
		receipt := ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{none, body, foreign, wrongConsumer}})
		if fmt.Sprint(receipt.Rejected) != "[0 3]" {
			t.Fatalf("rejected = %v, want [0 3]", receipt.Rejected)
		}
		if _, ok := f.row(f.machine, none.ID); ok {
			t.Fatal("a flow without authority was stored")
		}
		got, _ := f.row(f.machine, body.ID)
		// Shared machine: the owner's personal machine, decided in the team; the body's peer account is ignored.
		if got.workspace != "team:"+f.team || got.srcAccount.String != f.member || got.srcEmail.String != f.member+"@example.test" || got.srcMachine.String != f.srcMachine || got.session.String != f.session {
			t.Fatalf("allowed row = %+v", got)
		}
		got, _ = f.row(f.machine, foreign.ID)
		if got.srcAccount.String != f.member || got.srcMachine.Valid {
			t.Fatalf("an endpoint of another account named the source machine: %+v", got)
		}
	})

	t.Run("host-rules flow is decided like its usage", func(t *testing.T) {
		s := f.service(nil)
		own := openFlow(now)
		own.AccessSessionID, own.PeerAccountID, own.PeerEndpointID = f.machine, f.owner, f.ownerEndpoint
		stranger := own
		stranger.ID, stranger.PeerAccountID = newID(), f.stranger
		edge := own
		edge.ID, edge.Mode, edge.NodeID = newID(), "edge", "node"
		receipt := ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{own, stranger, edge}})
		if fmt.Sprint(receipt.Rejected) != "[2]" {
			t.Fatalf("rejected = %v, want [2]", receipt.Rejected)
		}
		// A peer who has lost access since: the machine's own workspace, without a name.
		got, _ := f.row(f.machine, stranger.ID)
		if got.workspace != "personal:"+f.owner || got.srcAccount.String != "" {
			t.Fatalf("the row of a peer who lost access = %+v", got)
		}
		got, _ = f.row(f.machine, own.ID)
		if got.workspace != "personal:"+f.owner || got.srcAccount.String != f.owner || got.session.Valid {
			t.Fatalf("host-rules row = %+v", got)
		}
	})

	t.Run("denied flow source only when the endpoint is the account's", func(t *testing.T) {
		s := f.service(nil)
		deny := func(peer, endpoint string) nativeflow.Flow {
			fl := deniedFlow(now, "scope")
			fl.PeerAccountID, fl.PeerEndpointID = peer, endpoint
			return fl
		}
		own := deny(f.owner, f.ownerEndpoint)         // the machine's owner, from their CLI
		claimed := deny(f.owner, f.srcMachine)        // a host naming the owner with member's endpoint
		stranger := deny(f.stranger, f.ownerEndpoint) // not a member: the machine's own workspace, no source
		anonymous := deny("", "")
		member := deny(f.member, f.srcMachine)  // a team member from their own machine: the team's row
		made := deny(f.member, f.ownerEndpoint) // a host naming the member with another's endpoint: not the team's
		edge := deny("", "")
		edge.Mode, edge.NodeID = "edge", "made-up-node" // an edge node the host names is never stored
		receipt := ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{own, claimed, stranger, anonymous, member, made, edge}})
		if len(receipt.Rejected) != 0 {
			t.Fatalf("rejected %v", receipt.Rejected)
		}
		for _, c := range []struct {
			fl                nativeflow.Flow
			workspace, source string
		}{{own, "personal:" + f.owner, f.owner}, {claimed, "personal:" + f.owner, ""}, {stranger, "personal:" + f.owner, ""},
			{anonymous, "personal:" + f.owner, ""}, {member, "team:" + f.team, f.member}, {made, "personal:" + f.owner, ""}, {edge, "personal:" + f.owner, ""}} {
			got, _ := f.row(f.machine, c.fl.ID)
			if got.workspace != c.workspace || got.srcAccount.String != c.source || (c.source == "" && got.srcEmail.Valid) || !got.final.Valid || got.session.Valid || !got.ended.Valid || got.node.Valid {
				t.Errorf("denied %s/%s = %+v", c.fl.PeerAccountID, c.fl.PeerEndpointID, got)
			}
		}
	})

	t.Run("upsert grows only and final rows never change", func(t *testing.T) {
		s := f.service(nil)
		fl := openFlow(now.Add(-time.Minute))
		fl.AccessSessionID, fl.UploadBytes, fl.DownloadBytes = f.session, 10, 20
		ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{fl}})
		fl.UploadBytes, fl.DownloadBytes, fl.LastSeen, fl.Mode, fl.NodeID = 5, 30, now, "relay", "node-a"
		ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{fl}})
		got, _ := f.row(f.machine, fl.ID)
		if got.up != 10 || got.down != 30 || got.final.Valid || got.ended.Valid || got.path != "relay" || got.node.Valid {
			t.Fatalf("open row = %+v (a relay node the server does not know is stored as none)", got)
		}
		node := "fl_node_" + f.s
		f.exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch) VALUES($1,'default','1.0',$1)`, node)
		fl.NodeID, fl.LastSeen = node, now.Add(time.Second)
		ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{fl}})
		if got, _ = f.row(f.machine, fl.ID); got.node.String != node {
			t.Fatalf("known relay node = %+v", got)
		}
		end := fl.LastSeen
		fl.EndedAt, fl.CloseReason, fl.UploadBytes = &end, "closed", 11
		ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{fl}})
		final, _ := f.row(f.machine, fl.ID)
		if !final.final.Valid || !final.ended.Valid || final.up != 11 {
			t.Fatalf("ended row = %+v", final)
		}
		fl.UploadBytes, fl.DownloadBytes = 99, 99
		ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{fl}})
		again, _ := f.row(f.machine, fl.ID)
		if again.final != final.final || again.up != 11 || again.down != 30 {
			t.Fatalf("a final row changed: %+v -> %+v", final, again)
		}
	})

	t.Run("an open allowed row the host refuses becomes that denied row", func(t *testing.T) {
		s := f.service(nil)
		fl := openFlow(now)
		fl.AccessSessionID, fl.PeerEndpointID = f.session, f.srcMachine
		ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{fl}})
		fl.Outcome, fl.Reason, fl.EndedAt, fl.CloseReason = "denied", "revoked", &fl.LastSeen, "closed"
		if r := ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{fl}}); len(r.Rejected) != 0 {
			t.Fatalf("rejected %v", r.Rejected)
		}
		got, _ := f.row(f.machine, fl.ID)
		var outcome, reason sql.NullString
		if err := f.store.SQL().QueryRow(`SELECT outcome,reason FROM paperboat.flow_events WHERE flow_key=$1`, "h:"+f.machine+":"+fl.ID).Scan(&outcome, &reason); err != nil {
			t.Fatal(err)
		}
		if outcome.String != "denied" || reason.String != "revoked" || !got.final.Valid || !got.ended.Valid || got.workspace != "team:"+f.team || got.srcAccount.String != f.member {
			t.Fatalf("refused row = %s/%s %+v", outcome.String, reason.String, got)
		}
	})

	t.Run("a refused row stays in its workspace, even where the machine's own keeps no flows", func(t *testing.T) {
		s := f.service(func(b *config.Business) { b.FlowRetentionPro = 0 }) // the owner's personal workspace logs nothing
		fl := openFlow(now)
		fl.AccessSessionID = f.session
		ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{fl}})
		fl.Outcome, fl.Reason, fl.EndedAt, fl.CloseReason = "denied", "scope", &fl.LastSeen, "closed" // no peer named
		ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{fl}})
		if got, _ := f.row(f.machine, fl.ID); got.workspace != "team:"+f.team || !got.final.Valid {
			t.Fatalf("refused team row = %+v", got)
		}
	})

	t.Run("dropped rows count in the workspace they belong to", func(t *testing.T) {
		s := f.service(func(b *config.Business) { b.FlowRowsPerMachineHour = 0 })
		team := openFlow(now)
		team.AccessSessionID = f.session
		ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{team}, Dropped: 3})
		got := map[string]int64{}
		rows, err := f.store.SQL().Query(`SELECT workspace_id,dropped FROM paperboat.flow_ingest_hours WHERE machine_id=$1`, f.machine)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var ws string
			var n int64
			if err := rows.Scan(&ws, &n); err != nil {
				t.Fatal(err)
			}
			got[ws] = n
		}
		// The team's flow on the owner's personal machine is the team's; the host's own drops are the machine's.
		if got["team:"+f.team] != 1 || got["personal:"+f.owner] != 3 {
			t.Fatalf("dropped by workspace = %v", got)
		}
		f.exec(`DELETE FROM paperboat.flow_ingest_hours WHERE machine_id=$1`, f.machine)
	})

	t.Run("hourly cap counts the rows not logged", func(t *testing.T) {
		// srcMachine is member's, a Free personal workspace: turn Free flow logs on for this case.
		s := f.service(func(b *config.Business) { b.FlowRowsPerMachineHour, b.FlowRetentionFree = 2, 24*time.Hour })
		var flows []nativeflow.Flow
		for range 3 {
			flows = append(flows, deniedFlow(now, "credential"))
		}
		// srcMachine has no rows yet this hour.
		receipt := ingest(t, s, f.srcMachine, nativeflow.Batch{Flows: flows, Dropped: 5})
		if len(receipt.Rejected) != 0 {
			t.Fatalf("rejected %v", receipt.Rejected)
		}
		var rows int
		var dropped int64
		if err := f.store.SQL().QueryRow(`SELECT rows,dropped FROM paperboat.flow_ingest_hours WHERE machine_id=$1`, f.srcMachine).Scan(&rows, &dropped); err != nil {
			t.Fatal(err)
		}
		if _, ok := f.row(f.srcMachine, flows[2].ID); ok || rows != 2 || dropped != 6 {
			t.Fatalf("rows=%d dropped=%d third stored=%v", rows, dropped, ok)
		}
		// An update of a stored row is not a new row.
		ingest(t, s, f.srcMachine, nativeflow.Batch{Flows: flows[:1]})
		if err := f.store.SQL().QueryRow(`SELECT rows,dropped FROM paperboat.flow_ingest_hours WHERE machine_id=$1`, f.srcMachine).Scan(&rows, &dropped); err != nil || rows != 2 || dropped != 6 {
			t.Fatalf("after replay rows=%d dropped=%d %v", rows, dropped, err)
		}
	})

	t.Run("plan with flow logs off stores nothing", func(t *testing.T) {
		s := f.service(func(b *config.Business) { b.FlowRetentionFree = 0 })
		freeFlow, proFlow := deniedFlow(now, "scope"), deniedFlow(now, "scope")
		if r := ingest(t, s, f.freeMachine, nativeflow.Batch{Flows: []nativeflow.Flow{freeFlow}}); len(r.Rejected) != 0 {
			t.Fatalf("a flow of a plan without flow logs was rejected: %v", r.Rejected)
		}
		if _, ok := f.row(f.freeMachine, freeFlow.ID); ok {
			t.Fatal("a Free flow was stored with Free retention 0")
		}
		ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{proFlow}})
		if _, ok := f.row(f.machine, proFlow.ID); !ok {
			t.Fatal("a Pro flow was not stored")
		}
		// Server refusals follow the same switch.
		if err := s.RecordDenied(context.Background(), Refusal{Machine: f.freeMachine, Actor: f.stranger, Capability: "terminal", Reason: "machine_not_in_workspace", Workspace: "personal:" + f.stranger}); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := f.store.SQL().QueryRow(`SELECT count(*) FROM paperboat.flow_events WHERE dst_machine_id=$1`, f.freeMachine).Scan(&n); err != nil || n != 0 {
			t.Fatalf("free server refusals stored: %d %v", n, err)
		}
	})

	t.Run("identical server refusals stay open until Prune after their hour", func(t *testing.T) {
		s := f.service(nil)
		clock := now
		s.Now = func() time.Time { return clock }
		refuse := func(actor, capability, reason, workspace string) {
			t.Helper()
			if err := s.RecordDenied(context.Background(), Refusal{Machine: f.machine, Actor: actor, Capability: capability, Reason: reason, Workspace: workspace}); err != nil {
				t.Fatal(err)
			}
		}
		for range 3 {
			refuse(f.member, "managed_ssh", "policy", "team:"+f.team)
		}
		// A decided workspace the machine is not in is not trusted: the machine's own workspace instead.
		refuse(f.member, "exec", "team_sso_required", "team:fl-team-other-"+f.s)
		// Not a refusal of access: no flow.
		refuse(f.member, "terminal", "rate_limited", "team:"+f.team)
		// An outsider's refusal is in the machine's own workspace.
		refuse(f.stranger, "files", "machine_not_in_workspace", "personal:"+f.stranger)
		readServer := func() []string {
			t.Helper()
			rows, err := f.store.SQL().Query(`SELECT workspace_id,src_account_id,consumer,path_mode,reason,final_sequence IS NOT NULL,count FROM paperboat.flow_events WHERE dst_machine_id=$1 AND path_mode='server' ORDER BY id`, f.machine)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var got []string
			for rows.Next() {
				var ws, src, consumer, path, reason string
				var final bool
				var count int
				if err := rows.Scan(&ws, &src, &consumer, &path, &reason, &final, &count); err != nil {
					t.Fatal(err)
				}
				got = append(got, fmt.Sprintf("%v %v %v %s %s %v %d", ws == "team:"+f.team, ws == "personal:"+f.owner, src == f.member, consumer, reason, final, count))
			}
			return got
		}
		openWant := []string{"true false true ssh policy false 3", "false true true exec team_sso_required false 1", "false true false file_transfer machine_not_in_workspace false 1"}
		if got := readServer(); fmt.Sprint(got) != fmt.Sprint(openWant) {
			t.Fatalf("server rows before Prune = %v, want %v", got, openWant)
		}
		if _, err := s.Prune(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := readServer(); fmt.Sprint(got) != fmt.Sprint(openWant) {
			t.Fatalf("server rows after Prune in the same hour = %v, want %v", got, openWant)
		}
		clock = now.Add(2 * time.Hour)
		if n, err := s.Prune(context.Background()); err != nil || n < 3 {
			t.Fatalf("Prune after the hour closed %d rows: %v", n, err)
		}
		finalWant := []string{"true false true ssh policy true 3", "false true true exec team_sso_required true 1", "false true false file_transfer machine_not_in_workspace true 1"}
		if got := readServer(); fmt.Sprint(got) != fmt.Sprint(finalWant) {
			t.Fatalf("server rows after Prune past the hour = %v, want %v", got, finalWant)
		}
	})

	t.Run("closed server refusal never changes and uses Service.Now at hour edge", func(t *testing.T) {
		s := f.service(nil)
		clock := time.Date(2030, 6, 1, 10, 59, 30, 0, time.UTC)
		s.Now = func() time.Time { return clock }
		ctx := context.Background()
		addUser := func(id string) {
			t.Helper()
			t.Cleanup(func() {
				if _, err := f.store.SQL().ExecContext(ctx, `DELETE FROM paperboat.flow_events WHERE dst_machine_id=$1 AND src_account_id=$2`, f.machine, id); err != nil {
					t.Error(err)
				}
				if _, err := f.store.SQL().ExecContext(ctx, `DELETE FROM paperboat.users WHERE id=$1`, id); err != nil {
					t.Error(err)
				}
			})
			f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, id)
		}
		type serverRow struct {
			key           string
			started, last time.Time
			ended         sql.NullTime
			count         int
			final         sql.NullInt64
		}
		rowsFor := func(actor, target string) []serverRow {
			t.Helper()
			rows, err := f.store.SQL().QueryContext(ctx, `SELECT flow_key,started_at,last_seen,ended_at,count,final_sequence FROM paperboat.flow_events WHERE dst_machine_id=$1 AND src_account_id=$2 AND path_mode='server' AND coalesce(target,'')=$3 ORDER BY started_at,flow_key`, f.machine, actor, target)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var out []serverRow
			for rows.Next() {
				var r serverRow
				if err := rows.Scan(&r.key, &r.started, &r.last, &r.ended, &r.count, &r.final); err != nil {
					t.Fatal(err)
				}
				out = append(out, r)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			return out
		}
		refuse := func(actor, target string) error {
			return s.RecordDenied(ctx, Refusal{Machine: f.machine, Actor: actor, Consumer: "private_tcp", Reason: "machine_not_in_workspace", Workspace: "personal:" + actor, Target: target})
		}

		// A closed row is never changed; a refusal meeting it in the same hour starts the next row.
		closedActor := "fl_closed_" + f.s
		addUser(closedActor)
		if err := refuse(closedActor, "closed-target"); err != nil {
			t.Fatal(err)
		}
		first := rowsFor(closedActor, "closed-target")
		if len(first) != 1 || !first[0].started.Equal(clock) || first[0].count != 1 || first[0].final.Valid {
			t.Fatalf("initial row = %+v, want 1 open row at %s", first, clock)
		}
		f.exec(`UPDATE paperboat.flow_events SET final_sequence=nextval('flow_events_final_sequence'),finalized_at=clock_timestamp() WHERE flow_key=$1`, first[0].key)
		orig := rowsFor(closedActor, "closed-target")[0]

		clock = time.Date(2030, 6, 1, 10, 59, 45, 0, time.UTC)
		if err := refuse(closedActor, "closed-target"); err != nil {
			t.Fatal(err)
		}
		second := rowsFor(closedActor, "closed-target")
		if len(second) != 2 || second[0] != orig || second[1].key != orig.key+"+" || second[1].final.Valid || second[1].count != 1 || !second[1].started.Equal(clock) {
			t.Fatalf("after meeting closed row = %+v (orig %+v)", second, orig)
		}
		clock = time.Date(2030, 6, 1, 10, 59, 50, 0, time.UTC)
		if err := refuse(closedActor, "closed-target"); err != nil {
			t.Fatal(err)
		}
		third := rowsFor(closedActor, "closed-target")
		if len(third) != 2 || third[0] != orig || third[1].count != 2 || !third[1].last.Equal(clock) || !third[1].ended.Time.Equal(clock) {
			t.Fatalf("second try after closed row = %+v", third)
		}
		// Closing every allowed row in the hour fails without altering any of them.
		for i := 1; i < maxClosedRows; i++ {
			f.exec(`UPDATE paperboat.flow_events SET final_sequence=nextval('flow_events_final_sequence'),finalized_at=clock_timestamp() WHERE flow_key=$1`, third[len(third)-1].key)
			if i < maxClosedRows-1 {
				if err := refuse(closedActor, "closed-target"); err != nil {
					t.Fatal(err)
				}
				third = rowsFor(closedActor, "closed-target")
			}
		}
		if err := refuse(closedActor, "closed-target"); err == nil {
			t.Fatal("expected error once all closed rows of the hour are taken")
		}
		if after := rowsFor(closedActor, "closed-target"); len(after) != maxClosedRows {
			t.Fatalf("rows after maxClosedRows = %d, want %d", len(after), maxClosedRows)
		}

		// flow_key hour, started_at and Prune use Service.Now at the hour boundary (far from DB now()).
		hourActor := "fl_hour_" + f.s
		addUser(hourActor)
		tBefore := time.Date(2030, 6, 1, 10, 59, 59, 0, time.UTC)
		tAfter := time.Date(2030, 6, 1, 11, 0, 0, 0, time.UTC)
		clock = tBefore
		if err := refuse(hourActor, "edge"); err != nil {
			t.Fatal(err)
		}
		clock = tAfter
		if err := refuse(hourActor, "edge"); err != nil {
			t.Fatal(err)
		}
		edgeRows := rowsFor(hourActor, "edge")
		if len(edgeRows) != 2 {
			t.Fatalf("hour-edge rows = %+v, want 2 distinct rows", edgeRows)
		}
		starts := map[time.Time]bool{edgeRows[0].started.UTC(): true, edgeRows[1].started.UTC(): true}
		if !starts[tBefore] || !starts[tAfter] {
			t.Fatalf("hour-edge started_at = %+v, want %s and %s", edgeRows, tBefore, tAfter)
		}
		clock = time.Date(2030, 6, 1, 11, 0, 59, 0, time.UTC)
		if _, err := s.Prune(ctx); err != nil {
			t.Fatal(err)
		}
		for _, r := range rowsFor(hourActor, "edge") {
			if r.final.Valid {
				t.Fatalf("Prune at 11:00:59 closed row %+v inside grace minute", r)
			}
		}
		clock = time.Date(2030, 6, 1, 11, 1, 0, 0, time.UTC)
		if _, err := s.Prune(ctx); err != nil {
			t.Fatal(err)
		}
		for _, r := range rowsFor(hourActor, "edge") {
			wantClosed := r.started.UTC().Equal(tBefore)
			if r.final.Valid != wantClosed {
				t.Fatalf("Prune at 11:01:00 row %+v final=%v, want %v", r, r.final.Valid, wantClosed)
			}
		}

		// The hourly cap window uses Service.Now, and a refusal meeting a closed row cannot bypass the cap.
		capActor := "fl_cap_" + f.s
		addUser(capActor)
		capStart := time.Date(2030, 6, 1, 10, 0, 10, 0, time.UTC)
		clock = capStart
		for i := range maxServerDenialsPerHour {
			if err := refuse(capActor, fmt.Sprintf("cap-%d", i)); err != nil {
				t.Fatal(err)
			}
		}
		droppedAt := func(hour time.Time) int64 {
			t.Helper()
			var d int64
			err := f.store.SQL().QueryRowContext(ctx, `SELECT coalesce(dropped,0) FROM paperboat.flow_ingest_hours WHERE machine_id=$1 AND workspace_id='personal:'||$2 AND hour=$3`, f.machine, f.owner, hour).Scan(&d)
			if errors.Is(err, sql.ErrNoRows) {
				return 0
			}
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
		capZero := rowsFor(capActor, "cap-0")[0]
		f.exec(`UPDATE paperboat.flow_events SET final_sequence=nextval('flow_events_final_sequence'),finalized_at=clock_timestamp() WHERE flow_key=$1`, capZero.key)
		capZero = rowsFor(capActor, "cap-0")[0]
		clock = time.Date(2030, 6, 1, 10, 0, 20, 0, time.UTC)
		if err := refuse(capActor, "cap-0"); err != nil {
			t.Fatal(err)
		}
		if got := rowsFor(capActor, "cap-0"); len(got) != 1 || got[0] != capZero {
			t.Fatalf("refusal meeting closed row bypassed cap: %+v", got)
		}
		if d := droppedAt(time.Date(2030, 6, 1, 10, 0, 0, 0, time.UTC)); d != 1 {
			t.Fatalf("dropped at 10:00Z = %d, want 1", d)
		}
		clock = time.Date(2030, 6, 1, 11, 0, 1, 0, time.UTC)
		if err := refuse(capActor, "cap-0"); err != nil {
			t.Fatal(err)
		}
		if got := rowsFor(capActor, "cap-0"); len(got) != 1 {
			t.Fatalf("refusal inside Service.Now cap window stored: %+v", got)
		}
		if d := droppedAt(time.Date(2030, 6, 1, 11, 0, 0, 0, time.UTC)); d != 1 {
			t.Fatalf("dropped at 11:00Z = %d, want 1", d)
		}
		clock = time.Date(2030, 6, 1, 11, 0, 11, 0, time.UTC)
		if err := refuse(capActor, "cap-0"); err != nil {
			t.Fatal(err)
		}
		if got := rowsFor(capActor, "cap-0"); len(got) != 2 || !got[1].started.UTC().Equal(clock) {
			t.Fatalf("refusal just past Service.Now cap window = %+v, want 2nd row at %s", got, clock)
		}
	})

	t.Run("open rows and server refusals are bounded per machine", func(t *testing.T) {
		s := f.service(nil)
		// Open server refusal rows do not count against the host open-row cap.
		if err := s.RecordDenied(context.Background(), Refusal{Machine: f.machine, Actor: f.member, Consumer: "private_tcp", Reason: "policy", Workspace: "team:" + f.team, Target: "open-cap"}); err != nil {
			t.Fatal(err)
		}
		var existingOpen int
		if err := f.store.SQL().QueryRow(`SELECT count(*) FROM paperboat.flow_events WHERE dst_machine_id=$1 AND final_sequence IS NULL AND path_mode<>'server'`, f.machine).Scan(&existingOpen); err != nil {
			t.Fatal(err)
		}
		f.exec(`INSERT INTO paperboat.flow_events(flow_key,workspace_id,dst_machine_id,consumer,path_mode,started_at,last_seen,outcome) SELECT 'h:'||$1||':open'||g,'personal:'||$2,$1,'terminal','direct',now(),now(),'allowed' FROM generate_series(1,$3::int) g`, f.machine, f.owner, maxOpenFlows-1-existingOpen)
		allowedOpen := openFlow(now)
		allowedOpen.AccessSessionID = f.session
		ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{allowedOpen}})
		if _, ok := f.row(f.machine, allowedOpen.ID); !ok {
			t.Fatal("an open server refusal counted against the host open-row cap")
		}
		open := openFlow(now)
		open.AccessSessionID = f.session
		ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{open}})
		if _, ok := f.row(f.machine, open.ID); ok {
			t.Fatal("an open row past the open-row cap was stored")
		}
		f.exec(`DELETE FROM paperboat.flow_events WHERE flow_key LIKE 'h:'||$1||':open%' OR flow_key=$2`, f.machine, "h:"+f.machine+":"+allowedOpen.ID)
		var before int
		if err := f.store.SQL().QueryRow(`SELECT count(*) FROM paperboat.flow_events WHERE dst_machine_id=$1 AND path_mode='server' AND workspace_id='personal:'||$2 AND src_account_id=$3`, f.machine, f.owner, f.stranger).Scan(&before); err != nil {
			t.Fatal(err)
		}
		for i := range maxServerDenialsPerHour + 5 {
			if err := s.RecordDenied(context.Background(), Refusal{Machine: f.machine, Actor: f.stranger, Consumer: "private_tcp", Reason: "machine_not_in_workspace", Workspace: "personal:" + f.stranger, Target: fmt.Sprint("probe", i)}); err != nil {
				t.Fatal(err)
			}
		}
		var n int
		if err := f.store.SQL().QueryRow(`SELECT count(*) FROM paperboat.flow_events WHERE dst_machine_id=$1 AND path_mode='server' AND workspace_id='personal:'||$2 AND src_account_id=$3`, f.machine, f.owner, f.stranger).Scan(&n); err != nil || n != maxServerDenialsPerHour {
			t.Fatalf("server refusal rows = %d, want %d (%v)", n, maxServerDenialsPerHour, err)
		}
		// Another person still gets rows after the first person filled the cap.
		other := "fl_other_" + f.s
		t.Cleanup(func() {
			if _, err := f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.flow_events WHERE dst_machine_id=$1 AND src_account_id=$2`, f.machine, other); err != nil {
				t.Error(err)
			}
			if _, err := f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, other); err != nil {
				t.Error(err)
			}
		})
		f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, other)
		if err := s.RecordDenied(context.Background(), Refusal{Machine: f.machine, Actor: other, Consumer: "private_tcp", Reason: "machine_not_in_workspace", Workspace: "personal:" + other, Target: "other-probe"}); err != nil {
			t.Fatal(err)
		}
		var otherRows int
		if err := f.store.SQL().QueryRow(`SELECT count(*) FROM paperboat.flow_events WHERE dst_machine_id=$1 AND path_mode='server' AND workspace_id='personal:'||$2 AND src_account_id=$3`, f.machine, f.owner, other).Scan(&otherRows); err != nil || otherRows != 1 {
			t.Fatalf("second person's server refusal rows = %d, want 1 (%v)", otherRows, err)
		}
		// The refusals past the cap are counted, in the workspace they would have been logged in.
		var dropped int64
		want := int64(5 + before)
		if err := f.store.SQL().QueryRow(`SELECT coalesce(sum(dropped),0) FROM paperboat.flow_ingest_hours WHERE machine_id=$1 AND workspace_id='personal:'||$2 AND hour<'2030-01-01'`, f.machine, f.owner).Scan(&dropped); err != nil || dropped != want {
			t.Fatalf("server refusals counted dropped = %d, want %d (%v)", dropped, want, err)
		}
	})

	t.Run("prune keeps each plan's window", func(t *testing.T) {
		s := f.service(nil) // Free 0, Pro 30 d, Team 90 d
		insert := func(key, workspace string, age time.Duration) {
			f.exec(`INSERT INTO paperboat.flow_events(flow_key,workspace_id,dst_machine_id,consumer,path_mode,started_at,last_seen,outcome) VALUES($1,$2,$3,'terminal','direct',now()-$4::interval,now()-$4::interval,'allowed')`, "h:"+f.machine+":"+key, workspace, f.machine, fmt.Sprintf("%d seconds", int(age.Seconds())))
		}
		day := 24 * time.Hour
		insert("team-old", "team:"+f.team, 91*day)
		insert("team-kept", "team:"+f.team, 80*day)
		insert("pro-old", "personal:"+f.owner, 31*day)
		insert("pro-kept", "personal:"+f.owner, 20*day)
		insert("free-old", "personal:"+f.free, time.Hour)
		f.exec(`INSERT INTO paperboat.flow_ingest_hours(machine_id,workspace_id,hour,rows) VALUES($1,'personal:'||$2,date_trunc('hour',now()-interval '100 days'),1)`, f.machine, f.owner)
		for {
			n, err := s.Prune(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if n < PruneBatch {
				break
			}
		}
		for key, want := range map[string]bool{"team-old": false, "team-kept": true, "pro-old": false, "pro-kept": true, "free-old": false} {
			if _, ok := f.row(f.machine, key); ok != want {
				t.Errorf("%s kept = %v, want %v", key, ok, want)
			}
		}
		var hours int
		if err := f.store.SQL().QueryRow(`SELECT count(*) FROM paperboat.flow_ingest_hours WHERE machine_id=$1 AND hour<now()-interval '99 days'`, f.machine).Scan(&hours); err != nil || hours != 0 {
			t.Fatalf("old hour counters kept: %d %v", hours, err)
		}
	})
}
