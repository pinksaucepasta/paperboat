package usermachines

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/helperruntime"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

// This signed runtime fixture isolates the real database authorization and
// projection boundary from transport behavior covered by the terminal tests.
type terminalIdentificationRuntime struct {
	helperruntime.Client
	signer                                        *mint.Provider
	machine, environment, account, session, route string
	calls                                         atomic.Int64
	unavailable                                   bool
	unknown                                       bool
	absent                                        map[string]bool
	slow                                          bool
	multiple                                      bool
	generation                                    uint64 // the host's process generation, when not the fixture's 1
	dial                                          func(context.Context, string, string) (net.Conn, error)
}

func (r *terminalIdentificationRuntime) Terminal(ctx context.Context, route, credential, operation, session, operationID string) (helperruntime.Snapshot, error) {
	r.calls.Add(1)
	claims, err := r.signer.VerifyCredential(credential, "https://api.paperboat.test", "terminal_operation", time.Now().UTC())
	if err != nil || operation != "snapshot" || (!r.multiple && session != r.session) || route != r.route || operationID == "" || claims.MachineID != r.machine || claims.EnvironmentID != r.environment || claims.UserID != r.account || claims.SessionID != session {
		return helperruntime.Snapshot{}, errors.New("snapshot fixture received incorrect resource binding")
	}
	if r.dial != nil {
		conn, err := r.dial(ctx, "tcp", strings.TrimPrefix(route, "https://")+":443")
		if err != nil {
			return helperruntime.Snapshot{}, err
		}
		_ = conn.Close()
	}
	if r.slow {
		<-ctx.Done()
		return helperruntime.Snapshot{}, ctx.Err()
	}
	if r.unavailable {
		return helperruntime.Snapshot{}, errors.New("fixture host unavailable")
	}
	if r.unknown || r.absent[session] {
		return helperruntime.Snapshot{}, hostUnknownSession{}
	}
	snapshot := helperruntime.Snapshot{ID: session, Name: "runtime-launch-name", State: "running", Generation: 1}
	if r.generation > 0 {
		snapshot.Generation = r.generation
	}
	return snapshot, nil
}

// hostUnknownSession is the host's "no such session" answer (not_found_or_forbidden).
type hostUnknownSession struct{}

func (hostUnknownSession) Error() string                  { return "session unknown on host" }
func (hostUnknownSession) DiagnosticProtocolCode() string { return "not_found_or_forbidden" }

func TestPostgresTerminalLiveIdentificationAuthorization(t *testing.T) {
	store := testStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, stranger, machine, environment := "ti_owner_"+suffix, "ti_stranger_"+suffix, "ti_machine_"+suffix, "ti_environment_"+suffix
	session, edge, epoch, route := "terminal_"+uuid.NewString(), "ti_edge_"+suffix, "ti_epoch_"+suffix, "ti_route_"+suffix
	identity := newIntegrationPublicIdentityKey(t)
	insert := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	insert(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT x,x,x||'@invalid.test','active' FROM unnest($1::text[]) x`, []string{owner, stranger})
	insert(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,public_identity_key,worker_generation,configured_capabilities,observed_capabilities) VALUES($1,$2,$3,'identification-host','linux','amd64','/launch','online','occupied',true,$4,1,ARRAY['terminal_host'],ARRAY['terminal_host'])`, machine, owner, environment, identity)
	insert(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id,desired_state) VALUES($1,$2,$3,'active')`, environment, machine, owner)
	insert(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,roles,transports,registry_expires_at,region,failure_domain,capacity_observed_at) VALUES($1,'development','1.0',$2,'ready',true,now(),ARRAY['edge'],ARRAY['http2','http3'],now()+interval '1 hour','test-region','test-domain',now())`, edge, epoch)
	insert(`INSERT INTO paperboat.control_connector_generations(environment_id,machine_id,generation,edge_pool,edge_node_id,state) VALUES($1,$2,1,'development',$3,'admitted')`, environment, machine, edge)
	host := "identification-" + suffix + ".example.test"
	insert(`INSERT INTO paperboat.control_routes(id,environment_id,kind,public_host,target_host,target_port,desired_revision,applied_revision,applied_node_id,applied_generation) VALUES($1,$2,'runtime_https_wss',$3,'127.0.0.1',8080,1,1,$4,1)`, route, environment, host, edge)
	insert(`INSERT INTO paperboat.runtime_carrier_attachments(route_id,machine_id,account_id,installation_generation,worker_generation,process_id,generation,edge_node_id,edge_process_epoch,public_identity_key,route_revision,session_id,lease_session_id,admission,expires_at,ready,observed_at,active) VALUES($1,$2,$3,1,1,$4,1,$5,$6,$7,1,$8,$9,'{}',now()+interval '1 hour',true,now(),true)`, route, machine, owner, "ti_process_"+suffix, edge, epoch, identity, "session_"+uuid.NewString(), "session_"+uuid.NewString())
	insert(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,name,runtime_state) VALUES($1,$2,$3,'my-work','running')`, session, machine, owner)
	var carrierReady bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT paperboat.runtime_carrier_current($1,true)`, route).Scan(&carrierReady); err != nil || !carrierReady {
		t.Fatalf("fixture carrier readiness=%t error=%v", carrierReady, err)
	}
	signer, err := mint.NewEphemeral(5 * time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	service := New(store, audit.NewWriter(store), Policy{}, nil)
	service.issuer = "https://api.paperboat.test"
	service.ConfigureTerminalSessions(signer, nil)
	runtime := &terminalIdentificationRuntime{signer: signer, machine: machine, environment: environment, account: owner, session: session, route: "https://" + host}
	service.controlRuntime = runtime
	// A ready carrier without verified public ingress is temporarily unavailable,
	// not a missing or closed terminal. Authorization still precedes that check.
	if _, err = service.ResolveTerminalBrowserRole(ctx, stranger, session); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("unverified edge disclosed terminal to stranger: %v", err)
	}
	if _, err = service.ResolveTerminalBrowserRole(ctx, owner, session); !errors.Is(err, ErrMachineCapabilityUnavailable) {
		t.Fatalf("unverified edge must preserve terminal availability classification: %v", err)
	}
	insert(`UPDATE paperboat.control_tunnel_nodes SET public_ingress_verified_at=now() WHERE id=$1`, edge)
	decision, err := service.ResolveTerminalBrowserRole(ctx, owner, session)
	if err != nil || decision.EdgeNodeID != edge || decision.EdgeProcessEpoch != epoch || decision.HostWSSURL != "wss://"+host+"/v1/browser-terminal" {
		t.Fatalf("verified browser route unavailable: %+v error=%v", decision, err)
	}
	if _, err = service.TerminalSessionSharing(ctx, stranger, session); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("unauthorized sharing metadata: %v", err)
	}
	if _, err = service.TerminalBrowserSession(ctx, stranger, "", session); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("unauthorized browser metadata: %v", err)
	}
	if runtime.calls.Load() != 0 {
		t.Fatal("unauthorized metadata request probed runtime")
	}
	item, err := service.TerminalSessionSharing(ctx, owner, session)
	if err != nil || runtime.calls.Load() != 1 || item.Name != "my-work" || item.State != "running" || item.RuntimeGeneration != 1 {
		t.Fatalf("authorized session=%+v calls=%d error=%v", item, runtime.calls.Load(), err)
	}
	// round 21: for a few seconds after create /sharing said closed while the host had not
	// created the session yet ("unknown"). A session the host never confirmed is not closed by that.
	fresh := "terminal_" + uuid.NewString()
	insert(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,name,runtime_state) VALUES($1,$2,$3,'just-created','creating')`, fresh, machine, owner)
	runtime.unknown, runtime.multiple = true, true
	starting, err := service.TerminalSessionSharing(ctx, owner, fresh)
	if err != nil || starting.State == "closed" || starting.RuntimeState == "closed" {
		t.Fatalf("a just-created session was reported closed: state=%q runtime=%q err=%v", starting.State, starting.RuntimeState, err)
	}
	var freshState string
	if err = store.SQL().QueryRowContext(ctx, `SELECT runtime_state FROM paperboat.user_machine_terminal_sessions WHERE id=$1`, fresh).Scan(&freshState); err != nil || freshState != "creating" {
		t.Fatalf("a just-created session row became %q err=%v", freshState, err)
	}
	// Once the host has confirmed the session, its "unknown" means the session is gone.
	insert(`UPDATE paperboat.user_machine_terminal_sessions SET last_runtime_sync_at=now(),runtime_state='running' WHERE id=$1`, fresh)
	gone, err := service.TerminalSessionSharing(ctx, owner, fresh)
	if err != nil || gone.RuntimeState != "closed" {
		t.Fatalf("a confirmed session the host no longer has: runtime=%q err=%v", gone.RuntimeState, err)
	}
	runtime.unknown, runtime.multiple = false, false
	insert(`DELETE FROM paperboat.user_machine_terminal_sessions WHERE id=$1`, fresh)
	// The route's applied edge is still ready, but only another edge holds the machine's carrier: browser terminal,
	// sharing and code access must reach the machine there, by its runtime host, never by an edge's own name.
	holder := "ti_holder_" + suffix
	insert(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,roles,transports,registry_expires_at,region,failure_domain,capacity_observed_at,public_ingress_ipv4,public_ingress_verified_at) VALUES($1,'development','1.0',$2,'ready',true,now(),ARRAY['edge'],ARRAY['http2','http3'],now()+interval '1 hour','test-region','test-domain-2',now(),'192.0.2.2',now())`, holder, epoch)
	insert(`UPDATE paperboat.control_tunnel_nodes SET public_ingress_ipv4='192.0.2.1' WHERE id=$1`, edge)
	insert(`UPDATE paperboat.runtime_carrier_attachments SET edge_node_id=$2 WHERE route_id=$1`, route, holder)
	insert(`INSERT INTO paperboat.terminal_code_access(terminal_session_id,code_hash,role,enabled,generation,expires_at) VALUES($1,$2,'viewer',true,1,now()+interval '1 hour')`, session, make([]byte, 32))
	insert(`INSERT INTO paperboat.terminal_guest_sessions(id,terminal_session_id,token_hash,display_name,code_generation,expires_at) VALUES($1,$2,$3,'guest',1,now()+interval '1 hour')`, "guest_"+suffix, session, make([]byte, 32))
	dialer := runtimeattachment.EdgeDialer{DB: store, Dial: func(_ context.Context, _, address string) (net.Conn, error) {
		if address != "192.0.2.2:443" {
			return nil, fmt.Errorf("dialed %s, not the edge holding the carrier", address)
		}
		near, far := net.Pipe()
		_ = far.Close()
		return near, nil
	}}
	runtime.dial = dialer.DialContext
	decision, err = service.ResolveTerminalBrowserRole(ctx, owner, session)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.SnapshotTerminalForBrowser(ctx, decision); err != nil {
		t.Fatalf("browser terminal snapshot: %v", err)
	}
	// A browser that arrives while its terminal is being started waits for the start and is admitted to the generation
	// the host answered it with, without another call to the host. Later the host is asked, as for any terminal.
	insert(`INSERT INTO paperboat.user_machine_terminal_session_operations(id,user_machine_id,terminal_session_id,operation) VALUES($1,$2,$3,'create')`, "start_"+suffix, machine, session)
	asked := runtime.calls.Load()
	type admitted struct {
		generation uint64
		err        error
	}
	admission := make(chan admitted, 1)
	go func() {
		generation, err := service.TerminalGenerationForBrowser(ctx, decision)
		admission <- admitted{generation, err}
	}()
	select {
	case early := <-admission:
		t.Fatalf("admitted before the start was done: %+v", early)
	case <-time.After(400 * time.Millisecond):
	}
	insert(`UPDATE paperboat.user_machine_terminal_sessions SET runtime_generation=7 WHERE id=$1`, session)
	insert(`UPDATE paperboat.user_machine_terminal_session_operations SET state='applied',completed_at=now() WHERE id=$1`, "start_"+suffix)
	if got := <-admission; got.err != nil || got.generation != 7 || runtime.calls.Load() != asked {
		t.Fatalf("admission during a start: %+v after %d host calls, want generation 7 and none", got, runtime.calls.Load()-asked)
	}
	revoked := decision
	revoked.PolicyGeneration++
	if _, err = service.TerminalGenerationForBrowser(ctx, revoked); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("a start admitted a browser whose access had changed: %v", err)
	}
	insert(`UPDATE paperboat.user_machine_terminal_session_operations SET completed_at=now()-interval '1 minute' WHERE id=$1`, "start_"+suffix)
	if generation, err := service.TerminalGenerationForBrowser(ctx, decision); err != nil || generation != 1 || runtime.calls.Load() != asked+1 {
		t.Fatalf("a terminal started a minute ago: generation %d after %d host calls (%v), want the live 1", generation, runtime.calls.Load()-asked, err)
	}
	insert(`DELETE FROM paperboat.user_machine_terminal_session_operations WHERE id=$1`, "start_"+suffix)
	insert(`UPDATE paperboat.user_machine_terminal_sessions SET runtime_generation=NULL WHERE id=$1`, session)
	insert(`UPDATE paperboat.users SET email_verified=true WHERE id=$1`, stranger)
	insert(`UPDATE paperboat.terminal_browser_access_policies SET audience='specific_emails',allowed_emails=ARRAY[$2::text] WHERE terminal_session_id=$1`, session, stranger+"@invalid.test")
	if item, err = service.TerminalSessionSharing(ctx, stranger, session); err != nil || !item.BrowserOnly {
		t.Fatalf("sharing: %+v %v", item, err)
	}
	if item, err = service.TerminalBrowserSession(ctx, "", "guest_"+suffix, session); err != nil || item.Name != "my-work" || item.Role != "viewer" {
		t.Fatalf("code access: %+v %v", item, err)
	}
	runtime.dial = nil
	insert(`UPDATE paperboat.terminal_browser_access_policies SET audience='owner',allowed_emails='{}' WHERE terminal_session_id=$1`, session)
	insert(`DELETE FROM paperboat.terminal_code_access WHERE terminal_session_id=$1`, session)
	insert(`UPDATE paperboat.runtime_carrier_attachments SET edge_node_id=$2 WHERE route_id=$1`, route, edge)
	items, err := service.ListTerminalSessions(ctx, owner, machine)
	if err != nil || len(items) != 1 || items[0].State != "running" || items[0].Name != "my-work" {
		t.Fatalf("machine list=%+v error=%v", items, err)
	}

	// Sharing changes Team access, not the Personal terminal's launch workspace.
	team := "ti-team-" + suffix
	insert(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	insert(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, owner, stranger)
	insert(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, "bw_"+team, team)
	personal := workspace.WithContext(ctx, workspace.Scope{ID: "personal"})
	otherID := "ti-other-" + suffix
	insert(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, otherID, owner)
	insert(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, otherID, owner)
	otherTeam := workspace.WithContext(ctx, workspace.Scope{ID: otherID, TeamID: otherID})
	var teamGeneration uint64
	if err = store.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.teams WHERE team_id=$1`, team).Scan(&teamGeneration); err != nil {
		t.Fatal(err)
	}
	grant := teams.TerminalSessionGrantRequest{OperationID: "share_" + suffix, ExpectedGeneration: teamGeneration, Audience: "all_members", Role: "viewer", Active: true}
	if _, err = service.GrantTerminalSessionSharing(otherTeam, owner, team, session, grant); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("other workspace could share Personal terminal: %v", err)
	}
	shared, err := service.GrantTerminalSessionSharing(personal, owner, team, session, grant)
	if err != nil || shared.Sharing.TeamID != team {
		t.Fatalf("Personal terminal sharing failed: %+v error=%v", shared.Sharing, err)
	}
	var keptPersonal bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT owner_team_id IS NULL FROM paperboat.user_machine_terminal_sessions WHERE id=$1`, session).Scan(&keptPersonal); err != nil || !keptPersonal {
		t.Fatalf("sharing changed launch workspace: %v", err)
	}
	shared, err = service.RemoveTerminalParticipant(personal, owner, session, stranger, "exclude_"+suffix, shared.Sharing.Generation)
	if err != nil {
		t.Fatalf("Personal sharing participant removal: %v", err)
	}
	if _, err = service.EndTerminalSessionSharing(otherTeam, owner, session, "wrong-end_"+suffix, shared.Sharing.Generation); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("other workspace could end sharing: %v", err)
	}
	shared, err = service.EndTerminalSessionSharing(personal, owner, session, "end_"+suffix, shared.Sharing.Generation)
	if err != nil || shared.Sharing.TeamID != "" {
		t.Fatalf("Personal end sharing: %+v error=%v", shared.Sharing, err)
	}

	// A grant to one member must show up in the owner's view, not only an all-members grant.
	selected := teams.TerminalSessionGrantRequest{OperationID: "sel_" + suffix, ExpectedGeneration: 0, Audience: "selected_member", AccountID: stranger, Role: "viewer", Active: true}
	if err = store.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.teams WHERE team_id=$1`, team).Scan(&selected.ExpectedGeneration); err != nil {
		t.Fatal(err)
	}
	shared, err = service.GrantTerminalSessionSharing(personal, owner, team, session, selected)
	if err != nil || shared.Sharing.TeamID != team || len(shared.Sharing.Grants) != 1 || shared.Sharing.Grants[0].AccountID != stranger || !shared.Sharing.Grants[0].Active {
		t.Fatalf("selected-member grant not visible: %+v error=%v", shared.Sharing, err)
	}
	if _, err = service.EndTerminalSessionSharing(personal, owner, session, "end2_"+suffix, shared.Sharing.Generation); err != nil {
		t.Fatalf("ending the selected-member share: %v", err)
	}

	// A plain member shares to one member who owns the team (teammate machine: 404 terminal_session_not_found).
	ownedElsewhere := "ti-team-owned-" + suffix
	insert(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, ownedElsewhere, stranger)
	insert(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'member',true)`, ownedElsewhere, stranger, owner)
	insert(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, "bw_"+ownedElsewhere, ownedElsewhere)
	// the order: share with everyone, end it, then share with the team owner alone.
	everyone := teams.TerminalSessionGrantRequest{OperationID: "all_owned_" + suffix, Audience: "all_members", Role: "interactive", Active: true}
	if err = store.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.teams WHERE team_id=$1`, ownedElsewhere).Scan(&everyone.ExpectedGeneration); err != nil {
		t.Fatal(err)
	}
	if shared, err = service.GrantTerminalSessionSharing(personal, owner, ownedElsewhere, session, everyone); err != nil {
		t.Fatalf("member sharing with everyone: %v", err)
	}
	if _, err = service.EndTerminalSessionSharing(personal, owner, session, "end_all_owned_"+suffix, shared.Sharing.Generation); err != nil {
		t.Fatalf("ending the all-members share: %v", err)
	}
	// A host that does not answer the live snapshot, with no fresh report of its own, is unavailable, not a missing
	// session (it said 404 before). A fresh report would let the share bind its generation (peersessions network test).
	runtime.unavailable = true
	insert(`UPDATE paperboat.user_machine_terminal_sessions SET last_runtime_sync_at=now()-interval '4 hours' WHERE id=$1`, session)
	unreachable := everyone
	unreachable.OperationID = "unreachable_" + suffix
	if err = store.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.teams WHERE team_id=$1`, ownedElsewhere).Scan(&unreachable.ExpectedGeneration); err != nil {
		t.Fatal(err)
	}
	if _, err = service.GrantTerminalSessionSharing(personal, owner, ownedElsewhere, session, unreachable); !errors.Is(err, ErrMachineCapabilityUnavailable) {
		t.Fatalf("sharing while the host does not answer: %v, want ErrMachineCapabilityUnavailable", err)
	}
	runtime.unavailable = false
	toTeamOwner := teams.TerminalSessionGrantRequest{OperationID: "sel_owner_" + suffix, Audience: "selected_member", AccountID: stranger, Role: "interactive", Active: true}
	if err = store.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.teams WHERE team_id=$1`, ownedElsewhere).Scan(&toTeamOwner.ExpectedGeneration); err != nil {
		t.Fatal(err)
	}
	shared, err = service.GrantTerminalSessionSharing(personal, owner, ownedElsewhere, session, toTeamOwner)
	if err != nil || shared.Sharing.TeamID != ownedElsewhere || len(shared.Sharing.Grants) != 1 || shared.Sharing.Grants[0].AccountID != stranger {
		t.Fatalf("member sharing to the team owner: %+v error=%v", shared.Sharing, err)
	}
	if _, err = service.EndTerminalSessionSharing(personal, owner, session, "end3_"+suffix, shared.Sharing.Generation); err != nil {
		t.Fatalf("ending the share to the team owner: %v", err)
	}

	// The console (browser) join of a session shared with pb session share. The pb share alone admits no browser
	// viewer: the browser follows the session's browser access policy. With that policy on the team, the viewer's join
	// carries the host's live process generation, which the host enforces at attach. A restart the host reports ends
	// the pb share; the next browser join carries the new generation, never the one the pb share was made at.
	browserShare := toTeamOwner
	browserShare.OperationID = "browser_share_" + suffix
	if err = store.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.teams WHERE team_id=$1`, ownedElsewhere).Scan(&browserShare.ExpectedGeneration); err != nil {
		t.Fatal(err)
	}
	if _, err = service.GrantTerminalSessionSharing(personal, owner, ownedElsewhere, session, browserShare); err != nil {
		t.Fatalf("pb share before the browser join: %v", err)
	}
	if _, err = service.ResolveTerminalBrowserRole(ctx, stranger, session); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("a pb share alone admitted a browser viewer: %v", err)
	}
	insert(`UPDATE paperboat.terminal_browser_access_policies SET audience='team',team_id=$2 WHERE terminal_session_id=$1`, session, ownedElsewhere)
	viewer, err := service.ResolveTerminalBrowserRole(ctx, stranger, session)
	if err != nil || viewer.Role != TerminalBrowserRoleViewer {
		t.Fatalf("team browser viewer: %+v %v", viewer, err)
	}
	if live, liveErr := service.SnapshotTerminalForBrowser(ctx, viewer); liveErr != nil || live.Generation != 1 {
		t.Fatalf("browser join generation %+v %v, want the live 1", live, liveErr)
	}
	runtime.generation = 2
	if _, err = service.RecordTerminalStates(ctx, environment, machine, false, []TerminalStateObservation{{ID: session, State: "running", Generation: 2}}); err != nil {
		t.Fatal(err)
	}
	var pbShared bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT active FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_kind='terminal_session' AND resource_id=$2`, ownedElsewhere, session).Scan(&pbShared); err != nil || pbShared {
		t.Fatalf("pb share after a reported restart: active=%v err=%v", pbShared, err)
	}
	if viewer, err = service.ResolveTerminalBrowserRole(ctx, stranger, session); err != nil {
		t.Fatalf("team browser viewer after the restart: %v", err)
	}
	if live, liveErr := service.SnapshotTerminalForBrowser(ctx, viewer); liveErr != nil || live.Generation != 2 {
		t.Fatalf("browser join after a restart carries generation %+v %v, want the new 2", live, liveErr)
	}
	insert(`UPDATE paperboat.terminal_browser_access_policies SET audience='owner',team_id=NULL WHERE terminal_session_id=$1`, session)
	// A live look that read an older generation than the host has since reported does not roll the stored one back,
	// so a share at that older generation is refused.
	if _, err = service.RecordTerminalStates(ctx, environment, machine, false, []TerminalStateObservation{{ID: session, State: "running", Generation: 3}}); err != nil {
		t.Fatal(err)
	}
	if _, err = service.TerminalSessionSharing(ctx, owner, session); err != nil { // the fixture host still answers 2
		t.Fatal(err)
	}
	var storedGeneration int64
	if err = store.SQL().QueryRowContext(ctx, `SELECT runtime_generation FROM paperboat.user_machine_terminal_sessions WHERE id=$1`, session).Scan(&storedGeneration); err != nil || storedGeneration != 3 {
		t.Fatalf("a stale live look stored generation %d (err %v), want the reported 3", storedGeneration, err)
	}
	staleShare := toTeamOwner
	staleShare.OperationID = "stale_live_share_" + suffix
	if err = store.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.teams WHERE team_id=$1`, ownedElsewhere).Scan(&staleShare.ExpectedGeneration); err != nil {
		t.Fatal(err)
	}
	if _, err = service.GrantTerminalSessionSharing(personal, owner, ownedElsewhere, session, staleShare); !errors.Is(err, ErrTerminalSharingNotApplied) {
		t.Fatalf("a share at the stale live generation: %v, want ErrTerminalSharingNotApplied", err)
	}
	runtime.generation = 3

	// An accepted close can precede the host's last running snapshot. Neither
	// exact detail nor global paging may turn it back into an attachable session.
	insert(`UPDATE user_machine_terminal_sessions SET desired_state='closed',runtime_state='closing' WHERE id=$1`, session)
	closedShare := grant
	closedShare.OperationID = "closed_" + suffix
	if err = store.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.teams WHERE team_id=$1`, team).Scan(&closedShare.ExpectedGeneration); err != nil {
		t.Fatal(err)
	}
	if _, err = service.GrantTerminalSessionSharing(personal, owner, team, session, closedShare); !errors.Is(err, ErrTerminalSessionEnded) {
		t.Fatalf("a closing session was shared: %v", err)
	}
	item, err = service.TerminalSessionSharing(ctx, owner, session)
	if err != nil || item.State != "closing" || item.DesiredState != "closed" || item.RuntimeState != "running" {
		t.Fatalf("close intent lost during live enrichment: %+v err%v", item, err)
	}
	closed := true
	page, total, err := service.TerminalSessionInventory(ctx, owner, InventoryOptions{Limit: 20, Closed: &closed})
	if err != nil || total != 1 || len(page) != 1 || page[0].State != "closing" {
		t.Fatalf("closing page %+v total%d err%v", page, total, err)
	}
	page, total, err = service.TerminalSessionInventory(ctx, owner, InventoryOptions{Limit: 20, State: "running"})
	if err != nil || total != 0 || len(page) != 0 {
		t.Fatalf("close request listed as running %+v total%d err%v", page, total, err)
	}
	// The machine filter (the console's machine page) pages and counts only that machine's sessions.
	page, total, err = service.TerminalSessionInventory(ctx, owner, InventoryOptions{Limit: 20, Closed: &closed, MachineID: machine})
	if err != nil || total != 1 || len(page) != 1 || page[0].ID != session {
		t.Fatalf("sessions of machine %s: %+v total%d err%v", machine, page, total, err)
	}
	page, total, err = service.TerminalSessionInventory(ctx, owner, InventoryOptions{Limit: 20, Closed: &closed, MachineID: machine + "_other"})
	if err != nil || total != 0 || len(page) != 0 {
		t.Fatalf("another machine's filter listed %+v total%d err%v", page, total, err)
	}
	beforeCalls := runtime.calls.Load()
	if _, err = service.TerminalBrowserSession(ctx, owner, "", session); !errors.Is(err, ErrTerminalBrowserSessionClosed) {
		t.Fatalf("owner close error %v", err)
	}
	if _, err = service.TerminalBrowserSession(ctx, stranger, "", session); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("closed session disclosed to stranger %v", err)
	}
	if runtime.calls.Load() != beforeCalls {
		t.Fatal("closed attachment probed runtime")
	}
	insert(`UPDATE user_machine_terminal_sessions SET desired_state='open',runtime_state='running' WHERE id=$1`, session)
	runtime.unavailable = true
	item, err = service.TerminalSessionSharing(ctx, owner, session)
	if err != nil || item.State != "unavailable" {
		t.Fatalf("a host that did not answer: %+v error=%v", item, err)
	}
	// No list asks a machine: a slow host costs nothing, and its sessions run by its own fresh report only.
	runtime.unavailable, runtime.multiple, runtime.slow = false, true, true
	insert(`UPDATE user_machine_terminal_sessions SET last_runtime_sync_at=now() WHERE id=$1`, session)
	for i := 0; i < 8; i++ {
		insert(`INSERT INTO user_machine_terminal_sessions(id,user_machine_id,owner_account,name,runtime_state) VALUES($1,$2,$3,$4,'running')`, fmt.Sprintf("slow_%s_%d", suffix, i), machine, owner, fmt.Sprintf("slow%d", i))
	}
	beforeCalls = runtime.calls.Load()
	page, total, err = service.TerminalSessionInventory(ctx, owner, InventoryOptions{Limit: 20, Owner: "mine"})
	listed, listedTotal, listErr := service.ListTerminalSessionInventory(ctx, owner, machine, InventoryOptions{Limit: 20})
	if err != nil || listErr != nil || total != 9 || len(page) != 9 || listedTotal != 9 || len(listed) != 9 {
		t.Fatalf("pages: %d of %d (%v), %d of %d (%v)", len(page), total, err, len(listed), listedTotal, listErr)
	}
	state := func(id string) string {
		if id == session {
			return "running"
		}
		return "unavailable"
	}
	for _, item := range page {
		if item.State != state(item.ID) || item.Target.MachineID != machine || item.CreatedAt.IsZero() || item.UpdatedAt.Before(item.CreatedAt) || item.IsDefault {
			t.Fatalf("catalog row: %+v", item)
		}
	}
	for _, item := range listed {
		if item.State != state(item.ID) {
			t.Fatalf("machine row: %+v", item)
		}
	}
	if probes := runtime.calls.Load() - beforeCalls; probes != 0 {
		t.Fatalf("the lists asked the machine %d times", probes)
	}
	// The host's next report no longer lists the session (its process went away with a restart): it does not run any more,
	// although its last confirmation is seconds old, and the next sweep asks the host about it.
	if _, err = service.RecordTerminalStates(ctx, environment, machine, false, []TerminalStateObservation{}); err != nil {
		t.Fatal(err)
	}
	if page, _, err = service.TerminalSessionInventory(ctx, owner, InventoryOptions{Limit: 20, Owner: "mine"}); err != nil {
		t.Fatal(err)
	}
	for _, item := range page {
		if item.State != "unavailable" {
			t.Fatalf("a session its host no longer lists is shown %q", item.State)
		}
	}
	var due bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT last_runtime_sync_at<=now()-$2::interval FROM user_machine_terminal_sessions WHERE id=$1`, session, terminalReprobeAfter.String()).Scan(&due); err != nil || !due {
		t.Fatalf("the sweep does not ask about a session its host no longer lists: %v %v", due, err)
	}
}

// Who may ask a machine what a terminal shows: exactly who lists it, with the people attached only for those who see
// them. The grant names one person, one machine and exactly those terminals, and the server asks the machine nothing.
func TestPostgresTerminalDetailGrants(t *testing.T) {
	f, source, signer := newWorkspaceDescriptorFixture(t)
	f.service.issuer = "https://api.paperboat.test"
	runtime := &terminalIdentificationRuntime{signer: signer}
	f.service.controlRuntime = runtime
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	viewer, stranger, app := "td_viewer_"+f.suffix, "td_stranger_"+f.suffix, "td_app_"+f.suffix
	ids := make([]string, terminaldetails.MaxSessions+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("td_%s_%02d", f.suffix, i)
		exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,name,runtime_state,runtime_generation,last_runtime_sync_at) VALUES($1,$2,$3,$4,'running',1,now())`, ids[i], f.machine, f.account, fmt.Sprintf("td%02d", i))
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status) SELECT x,x,x||'@example.test',true,'active' FROM unnest($1::text[]) x`, []string{viewer, stranger})
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=ANY($1::text[])`, []string{viewer, stranger})
	})
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,'paperboat-app','Phone','app','android',ARRAY['terminal'],'active',now(),now())`, app, f.account)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.cli_client_sessions WHERE id=$1`, app)
	})
	ask := func(who TerminalViewer, sessions ...string) []terminaldetails.Grant {
		t.Helper()
		grants, err := f.service.TerminalDetailGrants(f.ctx, who, sessions)
		if err != nil {
			t.Fatal(err)
		}
		for _, grant := range grants {
			claims, err := signer.VerifyCredential(grant.Credential, f.service.issuer, terminaldetails.CredentialClass, time.Now().UTC())
			if err != nil || claims.UserID != who.AccountID || claims.MachineID != grant.MachineID || claims.AssignmentID != grant.AccessSessionID || !terminaldetails.Names(claims.RequestHash, grant.SessionIDs) {
				t.Fatalf("grant %+v carries %+v (%v)", grant, claims, err)
			}
		}
		return grants
	}
	people := func(grant terminaldetails.Grant) bool {
		claims, err := signer.VerifyCredential(grant.Credential, f.service.issuer, terminaldetails.CredentialClass, time.Now().UTC())
		return err == nil && len(claims.Scopes) == 2
	}
	browser, pb := TerminalViewer{AccountID: f.account}, TerminalViewer{AccountID: f.account, CLIClientSessionID: "cli_" + f.suffix, SourceMachineID: source}
	for name, who := range map[string]TerminalViewer{"browser": browser, "pb": pb, "app": {AccountID: f.account, CLIClientSessionID: app}} {
		grants := ask(who, ids...)
		if len(grants) != 2 || len(grants[0].SessionIDs)+len(grants[1].SessionIDs) != len(ids) || !people(grants[0]) || grants[0].MachineID != f.machine {
			t.Fatalf("%s: the owner's %d sessions in %+v", name, len(ids), grants)
		}
	}
	if grants := ask(TerminalViewer{AccountID: stranger}, ids[0]); len(grants) != 0 {
		t.Fatalf("a stranger was granted %+v", grants)
	}
	exec(`UPDATE paperboat.control_tunnel_nodes SET public_ingress_verified_at=now() WHERE id=$1`, "ws_edge_"+f.suffix) // a browser link needs a verified edge
	// Someone who holds only a browser link: a browser sees what the terminal shows, not who is there; pb has no way in.
	exec(`UPDATE paperboat.terminal_browser_access_policies SET audience='specific_emails',allowed_emails=ARRAY[$2::text] WHERE terminal_session_id=$1`, ids[0], viewer+"@example.test")
	if grants := ask(TerminalViewer{AccountID: viewer}, ids[0], ids[1]); len(grants) != 1 || len(grants[0].SessionIDs) != 1 || grants[0].SessionIDs[0] != ids[0] || people(grants[0]) {
		t.Fatalf("a browser link was granted %+v", grants)
	}
	if grants := ask(TerminalViewer{AccountID: viewer, CLIClientSessionID: "td_none"}, ids[0]); len(grants) != 0 {
		t.Fatalf("pb was granted a browser link: %+v", grants)
	}
	if channel, err := f.service.ResolveMachineChannel(f.ctx, viewer, f.machine); err != nil || channel.Inbox {
		t.Fatalf("the link's machine channel: %+v %v, want one without the Inbox", channel, err)
	}
	if _, err := f.service.ResolveMachineChannel(f.ctx, stranger, f.machine); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a stranger's machine channel: %v", err)
	}
	// A terminal of one's own and one a teammate shared, on one machine: each is asked for with its own scope, so the
	// owner is told the accounts in theirs.
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.teamOne, viewer)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.team_members WHERE account_id=$1`, viewer)
	})
	theirs := "td_theirs_" + f.suffix
	exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,runtime_state,runtime_generation,last_runtime_sync_at) VALUES($1,$2,$3,$4,'theirs','running',1,now())`, theirs, f.machine, viewer, f.teamOne)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,terminal_process_generation) VALUES($1,'terminal_session',$2,$3,1)`, f.teamOne, theirs, viewer)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.team_resource_bindings WHERE resource_id=$1`, theirs)
	})
	exec(`INSERT INTO paperboat.team_terminal_session_grants(team_id,terminal_session_id,audience,role,active) VALUES($1,$2,'all_members','viewer',true)`, f.teamOne, theirs)
	scopes := map[string]string{}
	for _, grant := range ask(browser, theirs, ids[1]) {
		claims, err := signer.VerifyCredential(grant.Credential, f.service.issuer, terminaldetails.CredentialClass, time.Now().UTC())
		if err != nil || len(grant.SessionIDs) != 1 || len(claims.Scopes) != 2 {
			t.Fatalf("a mixed request was granted %+v with %+v (%v)", grant, claims, err)
		}
		scopes[grant.SessionIDs[0]] = claims.Scopes[1]
	}
	if len(scopes) != 2 || scopes[ids[1]] != terminaldetails.ScopePeople || scopes[theirs] != terminaldetails.ScopeOthers {
		t.Fatalf("scopes of a mixed request: %v", scopes)
	}
	// Closed terminals and offline machines have nothing to say.
	exec(`UPDATE paperboat.user_machine_terminal_sessions SET desired_state='closed' WHERE id=$1`, ids[0])
	if grants := ask(browser, ids[0], ids[1]); len(grants) != 1 || len(grants[0].SessionIDs) != 1 || grants[0].SessionIDs[0] != ids[1] {
		t.Fatalf("a closed terminal was granted: %+v", grants)
	}
	exec(`UPDATE paperboat.user_machines SET online=false WHERE id=$1`, f.machine)
	if grants := ask(browser, ids...); len(grants) != 0 {
		t.Fatalf("an offline machine was granted: %+v", grants)
	}
	if calls := runtime.calls.Load(); calls != 0 {
		t.Fatalf("the server asked the machine %d times", calls)
	}
}
