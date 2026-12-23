package browseraccess

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/retention"
)

func TestBrowserAccessPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() }) // the first cleanup runs last: later cleanups still use store
	if os.Getenv("PAPERBOAT_TEST_SCHEMA_READY") != "1" {
		if err = db.Migrate(ctx, store); err != nil {
			t.Fatal(err)
		}
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner := "usr_ba_owner_" + suffix
	viewer := "usr_ba_viewer_" + suffix
	session := "ses_ba_" + suffix
	tunnel := "tun_ba_" + suffix
	route := "rte_ba_" + suffix
	hostMachine := "host_ba_" + suffix
	team := "team_ba_" + suffix
	secondTeam := "team_ba_second_" + suffix
	host := uuid.NewString() + ".tunnels.example.test"
	now := time.Now().UTC().Truncate(time.Microsecond)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := store.SQL().ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.user_machines WHERE id=$1`, hostMachine)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.teams WHERE team_id IN($1,$2)`, team, secondTeam)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id IN($1,$2)`, owner, viewer)
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@test.invalid','active'),($2,$2,$2||'@test.invalid','active')`, owner, viewer)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$3,'browser-host','linux','amd64','/workspace','offline','released')`, hostMachine, owner, "env_"+suffix)
	exec(`INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,expires_at) VALUES($1,$2,$3,$4,$5)`, session, owner, "hash_"+suffix, "csrf_"+suffix, now.Add(2*time.Hour))
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,created_at,updated_at) VALUES($1,$2,$1,'active','private',3,$3,$4,$5,$2,$6,$6)`, tunnel, owner, "endpoint_"+strings.TrimSuffix(host, ".tunnels.example.test"), "https://"+host, hostMachine, now)
	exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,origin_scheme,origin_address,generation,desired_state,created_by_actor_id,updated_by_actor_id,created_at,updated_at) VALUES($1,$2,'web','http','catch_all','http','127.0.0.1:3000',7,'active',$3,$3,$4,$4)`, route, tunnel, owner, now)
	svc, err := NewService(store, "https://login.example.test")
	if err != nil {
		t.Fatal(err)
	}
	svc.now = func() time.Time { return now }
	begin, err := svc.Begin(ctx, BeginRequest{Host: host, ReturnPath: "/ok?q=1"})
	if err != nil {
		t.Fatal(err)
	}
	if begin.LoginOrigin != "https://login.example.test" {
		t.Fatalf("Begin login origin %q, want the configured one", begin.LoginOrigin)
	}
	first, err := svc.Issue(ctx, IssueRequest{TransactionID: begin.TransactionID, Principal: auth.Session{ID: session, UserID: owner, ExpiresAt: now.Add(2 * time.Hour)}})
	if err != nil {
		t.Fatal(err)
	}
	// The console retrying after a lost response: the same session gets a new handoff and the first one dies.
	repeat, err := svc.Issue(ctx, IssueRequest{TransactionID: begin.TransactionID, Principal: auth.Session{ID: session, UserID: owner}})
	if err != nil || repeat.Handoff == "" || repeat.Handoff == first.Handoff {
		t.Fatalf("repeat issue by the same session: %v, want a new handoff", err)
	}
	// Another session, even of the same account, cannot take over an issued transaction.
	exec(`INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,expires_at) VALUES($1,$2,$3,$4,$5)`, session+"_other", owner, "hash_other_"+suffix, "csrf_other_"+suffix, now.Add(2*time.Hour))
	if issue, e := svc.Issue(ctx, IssueRequest{TransactionID: begin.TransactionID, Principal: auth.Session{ID: session + "_other", UserID: owner}}); e == nil || issue.Handoff != "" {
		t.Fatal("another session re-issued an issued transaction")
	}
	if _, e := svc.Redeem(ctx, RedeemRequest{TransactionID: begin.TransactionID, State: begin.State, Handoff: first.Handoff, Host: host, Origin: begin.LoginOrigin}); !errors.Is(e, ErrNotAuthorized) {
		t.Fatalf("replaced handoff: %v, want ErrNotAuthorized", e)
	}
	if _, e := svc.Redeem(ctx, RedeemRequest{TransactionID: begin.TransactionID, State: begin.State, Handoff: repeat.Handoff, Host: host, Origin: begin.LoginOrigin}); e != nil {
		t.Fatalf("current handoff: %v", e)
	}
	// Once redeemed, no session can issue it again.
	if issue, e := svc.Issue(ctx, IssueRequest{TransactionID: begin.TransactionID, Principal: auth.Session{ID: session, UserID: owner}}); e == nil || issue.Handoff != "" {
		t.Fatal("issue after redemption succeeded")
	}
	// A signed-in account without access is refused as such (403 "no access"), not as an unknown or expired link or a
	// name that does not exist, though the tunnel's machine is offline.
	exec(`INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,expires_at) VALUES($1,$2,$3,$4,$5)`, session+"_viewer", viewer, "hash_viewer_"+suffix, "csrf_viewer_"+suffix, now.Add(2*time.Hour))
	refused, _ := svc.Begin(ctx, BeginRequest{Host: host, ReturnPath: "/ok"})
	deniedIssue, err := svc.Issue(ctx, IssueRequest{TransactionID: refused.TransactionID, Principal: auth.Session{ID: session + "_viewer", UserID: viewer}})
	if err != nil || !deniedIssue.Denied || deniedIssue.Handoff == "" {
		t.Fatalf("viewer without access: %+v %v, want a denied handoff", deniedIssue, err)
	}
	if again, e := svc.Issue(ctx, IssueRequest{TransactionID: refused.TransactionID, Principal: auth.Session{ID: session + "_viewer", UserID: viewer}}); e != nil || !again.Denied || again.Handoff == deniedIssue.Handoff {
		t.Fatalf("repeat denied issue: %v, want a new denied handoff", e)
	} else {
		deniedIssue = again
	}
	if _, err = svc.Redeem(ctx, RedeemRequest{TransactionID: refused.TransactionID, State: refused.State, Handoff: deniedIssue.Handoff, Host: host, Origin: refused.LoginOrigin}); !errors.Is(err, ErrAccessDenied) {
		t.Fatalf("denied handoff exchange: %v, want ErrAccessDenied", err)
	}
	if _, err = svc.Redeem(ctx, RedeemRequest{TransactionID: refused.TransactionID, State: refused.State, Handoff: "bah_wrong", Host: host, Origin: refused.LoginOrigin}); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("denied transaction with a wrong handoff: %v, want ErrNotAuthorized", err)
	}
	// Obtain a fresh issued handoff for the redemption race.
	begin, _ = svc.Begin(ctx, BeginRequest{Host: host, ReturnPath: "/ok"})
	issued, err := svc.Issue(ctx, IssueRequest{TransactionID: begin.TransactionID, Principal: auth.Session{ID: session, UserID: owner}})
	if err != nil {
		t.Fatal(err)
	}
	req := RedeemRequest{TransactionID: begin.TransactionID, State: begin.State, Handoff: issued.Handoff, Host: host, Origin: begin.LoginOrigin}
	// A handoff posted from another console origin is refused and stays redeemable from the login origin.
	if _, err = svc.Redeem(ctx, RedeemRequest{TransactionID: req.TransactionID, State: req.State, Handoff: req.Handoff, Host: host, Origin: "https://dev.example.test"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("redeem from another origin: %v, want ErrInvalid", err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	results := make(chan RedeemResult, 2)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { defer wg.Done(); r, e := svc.Redeem(ctx, req); results <- r; errs <- e }()
	}
	wg.Wait()
	close(results)
	close(errs)
	wins := 0
	var token string
	for r := range results {
		if r.Token != "" {
			wins++
			token = r.Token
		}
	}
	var redemptionErrors []error
	for e := range errs {
		redemptionErrors = append(redemptionErrors, e)
	}
	if wins != 1 {
		t.Fatalf("redeem winners=%d errors=%v", wins, redemptionErrors)
	}
	issueRedeemRace(t, ctx, store, svc, host, auth.Session{ID: session, UserID: owner})
	if a, e := svc.Authorize(ctx, AuthorizeRequest{Token: token, Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route}); e != nil || a.RouteGeneration != 7 || a.ExpiresAt.Sub(now) > 10*time.Second {
		t.Fatalf("authorize=%#v %v", a, e)
	}
	if _, e := svc.Authorize(ctx, AuthorizeRequest{Token: token, Host: "wrong." + host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route}); e == nil {
		t.Fatal("wrong host authorized")
	}

	admitted, err := svc.Authorize(ctx, AuthorizeRequest{Token: token, Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route})
	if err != nil {
		t.Fatal(err)
	}
	// Lookup (a name the edge does not serve) decides as sign-in does: the owner may open it (no live machine), a cookie
	// of another name or a made-up one signs in again, an account without access is "no access", a name gone "not found".
	if allowed, e := svc.Lookup(ctx, token, host, "/ok"); e != nil || !allowed {
		t.Fatalf("owner lookup: %v %v, want allowed", allowed, e)
	}
	for _, c := range []struct{ token, host string }{{token, "wrong." + host}, {"bat_made_up_token_never_issued", host}} {
		if _, e := svc.Lookup(ctx, c.token, c.host, "/"); !errors.Is(e, ErrExpired) {
			t.Fatalf("lookup %s: %v, want ErrExpired", c.host, e)
		}
	}
	grantAccount := `UPDATE browser_access_sessions SET account_id=$2,trusted_session_id=$3,trusted_session_version=(SELECT version FROM paperboat.sessions WHERE id=$3) WHERE grant_id=$1`
	exec(grantAccount, admitted.GrantID, viewer, session+"_viewer")
	if _, e := svc.Lookup(ctx, token, host, "/ok"); !errors.Is(e, ErrAccessDenied) {
		t.Fatalf("viewer lookup: %v, want ErrAccessDenied", e)
	}
	// Another account's machine service before its first sign-in exists too: "no access".
	service := "svc-" + suffix + ".preview.example.test"
	svc.MachineServiceDomain = "preview.example.test"
	exec(`INSERT INTO paperboat.managed_hostnames(hostname,resource_kind,resource_id,port,domain,machine_id) VALUES($1,'machine',$2,3000,'preview.example.test',$2)`, service, hostMachine)
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.managed_hostnames WHERE hostname=$1`, service)
	})
	exec(`UPDATE browser_access_sessions SET hostname=$2 WHERE grant_id=$1`, admitted.GrantID, service)
	if _, e := svc.Lookup(ctx, token, service, "/"); !errors.Is(e, ErrAccessDenied) {
		t.Fatalf("viewer lookup of an unclaimed machine service: %v, want ErrAccessDenied", e)
	}
	exec(`UPDATE browser_access_sessions SET hostname=$2 WHERE grant_id=$1`, admitted.GrantID, host)
	exec(grantAccount, admitted.GrantID, owner, session)
	// A cookie for an older binding signs in again, never "offline" until it expires.
	exec(`UPDATE browser_access_sessions SET resource_generation=resource_generation+100 WHERE grant_id=$1`, admitted.GrantID)
	if _, e := svc.Lookup(ctx, token, host, "/ok"); !errors.Is(e, ErrExpired) {
		t.Fatalf("lookup with a stale binding: %v, want ErrExpired", e)
	}
	exec(`UPDATE browser_access_sessions SET resource_generation=resource_generation-100 WHERE grant_id=$1`, admitted.GrantID)
	exec(`UPDATE paperboat.tunnels SET desired_state='paused' WHERE id=$1`, tunnel)
	if _, e := svc.Lookup(ctx, token, host, "/ok"); !errors.Is(e, ErrNotAuthorized) {
		t.Fatalf("lookup of a paused tunnel (it opens for no one): %v, want ErrNotAuthorized", e)
	}
	exec(`UPDATE paperboat.tunnels SET desired_state='active' WHERE id=$1`, tunnel)
	exec(`UPDATE browser_access_sessions SET expires_at=$2 WHERE grant_id=$1`, admitted.GrantID, now.Add(-time.Second))
	if _, err := svc.Authorize(ctx, AuthorizeRequest{Token: token, Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route}); err == nil {
		t.Fatal("expired credential admitted a new browser request")
	}
	if _, err := retention.Run(ctx, store, config.Default().Retention); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE sessions SET expires_at=$2 WHERE id=$1`, session, now.Add(-time.Second))
	if current, err := svc.AuthorizeGrant(ctx, admitted.GrantID, host, "tunnel", tunnel, route); err != nil || !current.ExpiresAt.After(now) {
		t.Fatal("admitted browser authority lost to credential expiry or cleanup")
	}
	exec(`UPDATE sessions SET expires_at=$2 WHERE id=$1`, session, now.Add(2*time.Hour))
	exec(`UPDATE paperboat.sessions SET version=version+1,rotated_at=$2 WHERE id=$1`, session, now)
	if _, err := svc.AuthorizeGrant(ctx, admitted.GrantID, host, "tunnel", tunnel, route); err == nil {
		t.Fatal("signed-out session retained admitted browser authority")
	}
	// The owner signed in again (a new session version): the old grant answers "sign in again" (401 at the edge,
	// which restarts sign-in), not "not authorized" (404, "your account cannot open it").
	if _, e := svc.Authorize(ctx, AuthorizeRequest{Token: token, Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route}); !errors.Is(e, ErrExpired) {
		t.Fatalf("rotated trusted session: %v, want ErrExpired", e)
	}
	if _, e := svc.Authorize(ctx, AuthorizeRequest{Token: "bat_made_up_token_never_issued", Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route}); !errors.Is(e, ErrNotAuthorized) {
		t.Fatalf("a token never issued: %v, want ErrNotAuthorized (404, like a missing name)", e)
	}
	rotatedBegin, _ := svc.Begin(ctx, BeginRequest{Host: host, ReturnPath: "/rotated"})
	if _, e := svc.Issue(ctx, IssueRequest{TransactionID: rotatedBegin.TransactionID, Principal: auth.Session{ID: session, UserID: owner}}); e != nil {
		t.Fatalf("current rotated session could not issue: %v", e)
	}
	exec(`UPDATE paperboat.tunnels SET generation=generation+1 WHERE id=$1`, tunnel)
	if _, e := svc.Authorize(ctx, AuthorizeRequest{Token: token, Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route}); e == nil {
		t.Fatal("changed generation authorized")
	}
	// Current explicit team grant is required and removal revokes immediately.
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'member',true)`, team, owner, viewer)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'tunnel',$2,$3)`, team, tunnel, owner)
	exec(`INSERT INTO paperboat.team_resource_grants(team_id,account_id,resource_kind,resource_id,permission,generation,active) VALUES($1,$2,'tunnel',$3,'use',1,true)`, team, viewer, tunnel)
	exec(`INSERT INTO paperboat.team_resource_grants(team_id,account_id,resource_kind,resource_id,permission,generation,active) VALUES($1,$2,'tunnel',$3,'use',1,true)`, team, owner, tunnel)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',2,$3,$4)`, "bw_"+team, team, now.Add(-time.Hour), now.Add(time.Hour))
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, hostMachine, team)
	if _, err = svc.IssueMachineCredential(ctx, MachineCredentialRequest{AccountID: viewer, Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route, Action: "use", TTL: time.Minute}); err != nil {
		t.Fatalf("paid private team viewer denied: %v", err)
	}
	// The same viewer opens the private tunnel of the team-owned machine in a browser: the session carries the team
	// authority although the mode is private (migration 305; the baseline check refused it and redeem answered 503).
	teamBegin, _ := svc.Begin(ctx, BeginRequest{Host: host, ReturnPath: "/team-private"})
	teamIssue, err := svc.Issue(ctx, IssueRequest{TransactionID: teamBegin.TransactionID, Principal: auth.Session{ID: session + "_viewer", UserID: viewer}})
	if err != nil || teamIssue.Denied {
		t.Fatalf("team member of a team-owned private tunnel: %+v %v", teamIssue, err)
	}
	teamSession, err := svc.Redeem(ctx, RedeemRequest{TransactionID: teamBegin.TransactionID, State: teamBegin.State, Handoff: teamIssue.Handoff, Host: host, Origin: teamBegin.LoginOrigin})
	if err != nil {
		t.Fatalf("redeem for a team-owned private tunnel: %v", err)
	}
	if a, e := svc.Authorize(ctx, AuthorizeRequest{Token: teamSession.Token, Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route}); e != nil || a.AccessMode != "private" || a.TeamID != team {
		t.Fatalf("team-owned private session: %#v %v", a, e)
	}
	deniedGrantedRepeats(t, ctx, svc, exec, host, auth.Session{ID: session + "_viewer", UserID: viewer}, team)
	exec(`UPDATE paperboat.team_members SET active=false,membership_generation=membership_generation+1 WHERE team_id=$1 AND account_id=$2`, team, owner)
	if _, err = svc.IssueMachineCredential(ctx, MachineCredentialRequest{AccountID: owner, Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route, Action: "use", TTL: time.Minute}); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("removed private publisher authorized: %v", err)
	}
	exec(`UPDATE paperboat.team_members SET active=true,membership_generation=membership_generation+1 WHERE team_id=$1 AND account_id=$2`, team, owner)
	exec(`DELETE FROM paperboat.browser_machine_credentials WHERE account_id=$1`, viewer)
	exec(`UPDATE paperboat.tunnels SET generation=5,access_mode='team' WHERE id=$1`, tunnel)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, secondTeam, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, secondTeam, viewer)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'tunnel',$2,$3)`, secondTeam, tunnel, owner)
	exec(`INSERT INTO paperboat.team_resource_grants(team_id,account_id,resource_kind,resource_id,permission,generation,active) VALUES($1,$2,'tunnel',$3,'use',1,true)`, secondTeam, viewer, tunnel)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',1,$3,$4)`, "bw_"+secondTeam, secondTeam, now.Add(-time.Hour), now.Add(time.Hour))
	if _, err = svc.IssueMachineCredential(ctx, MachineCredentialRequest{AccountID: viewer, Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route, Action: "use", TTL: 5 * time.Minute}); !errors.Is(err, ErrAmbiguousTeamAccess) {
		t.Fatalf("multiply-authorized browser access: %v", err)
	}
	var ambiguousCredentials int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.browser_machine_credentials WHERE account_id=$1`, viewer).Scan(&ambiguousCredentials); err != nil || ambiguousCredentials != 0 {
		t.Fatalf("ambiguous browser access persisted payer: count=%d err=%v", ambiguousCredentials, err)
	}
	exec(`UPDATE paperboat.team_resource_bindings SET active=false,generation=generation+1 WHERE team_id=$1 AND resource_kind='tunnel' AND resource_id=$2`, secondTeam, tunnel)
	machine, err := svc.IssueMachineCredential(ctx, MachineCredentialRequest{AccountID: viewer, Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route, Action: "use", TTL: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.AuthorizeMachineCredential(ctx, machine.Token, host, "tunnel", tunnel, route, "use"); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE paperboat.team_resource_grants SET active=false,generation=generation+1 WHERE team_id=$1 AND account_id=$2`, team, viewer)
	if _, err = svc.AuthorizeMachineCredential(ctx, machine.Token, host, "tunnel", tunnel, route, "use"); err == nil {
		t.Fatal("revoked team machine credential authorized")
	}
	exec(`UPDATE paperboat.browser_machine_credentials SET issued_at=$2,expires_at=$3 WHERE credential_id=$1`, machine.CredentialID, now.Add(-10*time.Minute), now.Add(-5*time.Minute))
	if _, err = svc.IssueMachineCredential(ctx, MachineCredentialRequest{AccountID: viewer, Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route, Action: "use", TTL: time.Minute}); err == nil {
		t.Fatal("revoked team issued another machine credential")
	}
	var retained int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.browser_machine_credentials WHERE credential_id=$1`, machine.CredentialID).Scan(&retained); err != nil || retained != 1 {
		t.Fatalf("cleanup removed unrevoked admission authority: count=%d err=%v", retained, err)
	}
}

// issueRedeemRace: the console repeating issue for one session while the edge redeems. Exactly one handoff ever
// redeems, and no issue lands after the redemption (it would replace handoff_hash).
func issueRedeemRace(t *testing.T, ctx context.Context, store *db.DB, svc *Service, host string, session auth.Session) {
	t.Helper()
	begin, err := svc.Begin(ctx, BeginRequest{Host: host, ReturnPath: "/race"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := svc.Issue(ctx, IssueRequest{TransactionID: begin.TransactionID, Principal: session})
	if err != nil {
		t.Fatal(err)
	}
	const issuers, repeats = 8, 4
	handoffs := make(chan string, issuers*repeats+1)
	handoffs <- first.Handoff
	var mu sync.Mutex
	var redeemed []string
	var failures []error
	fail := func(e error) { mu.Lock(); failures = append(failures, e); mu.Unlock() }
	redeem := func(h string) {
		_, e := svc.Redeem(ctx, RedeemRequest{TransactionID: begin.TransactionID, State: begin.State, Handoff: h, Host: host, Origin: begin.LoginOrigin})
		switch {
		case e == nil:
			mu.Lock()
			redeemed = append(redeemed, h)
			mu.Unlock()
		case !errors.Is(e, ErrNotAuthorized) && !errors.Is(e, ErrAlreadyRedeemed) && !serializationFailure(e):
			fail(fmt.Errorf("redeem: %w", e))
		}
	}
	var issuing, redeeming sync.WaitGroup
	redeeming.Add(1)
	go func() { // the edge: tries every handoff the console got, as it gets them
		defer redeeming.Done()
		for h := range handoffs {
			redeem(h)
		}
	}()
	for i := 0; i < issuers; i++ {
		issuing.Add(1)
		go func() {
			defer issuing.Done()
			for j := 0; j < repeats; j++ {
				out, e := svc.Issue(ctx, IssueRequest{TransactionID: begin.TransactionID, Principal: session})
				switch {
				case e == nil:
					handoffs <- out.Handoff
				case out.Handoff != "":
					fail(fmt.Errorf("failed issue returned a handoff: %w", e))
				case !errors.Is(e, ErrNotAuthorized) && !serializationFailure(e): // ErrNotAuthorized: already redeemed
					fail(fmt.Errorf("issue: %w", e))
				}
			}
		}()
	}
	issuing.Wait()
	close(handoffs)
	redeeming.Wait()
	if len(failures) != 0 {
		t.Fatalf("issue/redeem race: %v", failures)
	}
	// The redeemer tries each handoff after its issue committed; the newest has nothing replacing it, so 0 wins is a bug.
	if len(redeemed) != 1 {
		t.Fatalf("%d handoffs redeemed, want exactly 1", len(redeemed))
	}
	var hash []byte
	var redeemedAt *time.Time
	if err := store.SQL().QueryRowContext(ctx, `SELECT handoff_hash,redeemed_at FROM paperboat.browser_access_transactions WHERE transaction_id=$1`, begin.TransactionID).Scan(&hash, &redeemedAt); err != nil {
		t.Fatal(err)
	}
	if want := digest(redeemed[0]); redeemedAt == nil || string(hash) != string(want[:]) {
		t.Fatal("an issue replaced the handoff after it was redeemed")
	}
	if out, e := svc.Issue(ctx, IssueRequest{TransactionID: begin.TransactionID, Principal: session}); e == nil || out.Handoff != "" {
		t.Fatal("issue after redemption succeeded")
	}
}

// deniedGrantedRepeats: one transaction repeated while the viewer's team grant is revoked, restored, revoked and
// restored. Each repeat answers the current access, and only the newest handoff works.
func deniedGrantedRepeats(t *testing.T, ctx context.Context, svc *Service, exec func(string, ...any), host string, viewer auth.Session, team string) {
	t.Helper()
	setGrant := func(active bool) {
		exec(`UPDATE paperboat.team_resource_grants SET active=$3,generation=generation+1 WHERE team_id=$1 AND account_id=$2`, team, viewer.UserID, active)
	}
	begin, err := svc.Begin(ctx, BeginRequest{Host: host, ReturnPath: "/switch"})
	if err != nil {
		t.Fatal(err)
	}
	var handoffs []string
	for i, granted := range []bool{false, true, false, true} {
		setGrant(granted)
		out, e := svc.Issue(ctx, IssueRequest{TransactionID: begin.TransactionID, Principal: viewer})
		if e != nil || out.Denied == granted || out.Handoff == "" {
			t.Fatalf("repeat %d (granted=%v): denied=%v err=%v", i, granted, out.Denied, e)
		}
		handoffs = append(handoffs, out.Handoff)
		if i == 2 { // the newest handoff is a denied one: the edge shows No access, never a session
			if _, e := svc.Redeem(ctx, RedeemRequest{TransactionID: begin.TransactionID, State: begin.State, Handoff: out.Handoff, Host: host, Origin: begin.LoginOrigin}); !errors.Is(e, ErrAccessDenied) {
				t.Fatalf("current denied handoff: %v, want ErrAccessDenied", e)
			}
		}
	}
	for i, h := range handoffs[:len(handoffs)-1] {
		if _, e := svc.Redeem(ctx, RedeemRequest{TransactionID: begin.TransactionID, State: begin.State, Handoff: h, Host: host, Origin: begin.LoginOrigin}); !errors.Is(e, ErrNotAuthorized) {
			t.Fatalf("stale handoff %d: %v, want ErrNotAuthorized", i, e)
		}
	}
	if _, e := svc.Redeem(ctx, RedeemRequest{TransactionID: begin.TransactionID, State: begin.State, Handoff: handoffs[len(handoffs)-1], Host: host, Origin: begin.LoginOrigin}); e != nil {
		t.Fatalf("newest granted handoff: %v", e)
	}
}

// serializationFailure: a race PostgreSQL resolved by failing one side after the store's own retries; the console
// retries that answer (503) like any other transient failure.
func serializationFailure(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "40001" || pg.Code == "40P01")
}
