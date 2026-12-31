package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func companyAuth(t *testing.T) (*db.DB, *Service, string) {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err = db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	return store, NewService(store, nil, FakeSignInVerifier{}, []string{"test-company-key"}, true), fmt.Sprint(time.Now().UnixNano())
}

// callback signs in as whoever the hosted sign-in says, with the session open in the browser.
func callback(s *Service, profile SignInProfile, open string) (User, Session, error) {
	service := *s
	service.verifier = sessionLogoutVerifier{profile: profile}
	return service.VerifyCallback(context.Background(), CallbackInput{Code: "code", Session: open})
}

// A company sign-in made the account: the hosted sign-in finds it by the same confirmed address, once, and by no other. It is
// the person's own from then on, and who used it before is signed out.
func TestPostgresHostedSignInFindsACompanyAccount(t *testing.T) {
	store, s, x := companyAuth(t)
	ctx := context.Background()
	email := "worker" + x + "@example.test"
	var id string
	var before Session
	if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		if id, _, err = CreateAccountTx(ctx, tx, NewAccount{Email: email, Name: "Worker", Invited: true, Method: "company"}); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE users SET made_by_company='team' WHERE id=$1`, id); err != nil {
			return err
		}
		before, err = s.CreateCompanySessionTx(ctx, tx, id, "team", "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	open := func(session Session) (open bool) {
		t.Helper()
		if err := store.Pool().QueryRow(ctx, `SELECT revoked_at IS NULL FROM paperboat.sessions WHERE id=$1`, session.ID).Scan(&open); err != nil {
			t.Fatal(err)
		}
		return open
	}
	login := func(subject, email string, confirmed bool) (User, Session, error) {
		return callback(s, SignInProfile{Subject: subject + x, Email: email, EmailVerified: confirmed}, "")
	}
	var unconfirmed *SignInError
	if _, _, err := login("thief", email, false); !errors.As(err, &unconfirmed) {
		t.Fatalf("an address the provider does not confirm: %v", err)
	}
	var taken *EmailAlreadyRegisteredError
	if _, _, err := login("alias", "worker"+x+"+tag@example.test", true); !errors.As(err, &taken) {
		t.Fatalf("another spelling: %v", err)
	}
	if !open(before) {
		t.Fatal("a refused sign-in ended the session")
	}
	user, own, err := login("worker", email, true)
	if err != nil || user.ID != id || !user.EmailVerified {
		t.Fatalf("the person's own sign-in: %+v %v", user, err)
	}
	if open(before) || !open(own) {
		t.Fatal("only the person's own session goes on")
	}
	if user, _, err = login("worker", email, true); err != nil || user.ID != id || !open(own) {
		t.Fatalf("again: %+v %v", user, err)
	}
	if _, _, err = login("second", email, true); !errors.As(err, &taken) {
		t.Fatalf("a second identity for the address: %v", err)
	}
}

// A company with SAML behind the hosted sign-in may say any address too: it opens the accounts it made, and no other.
func TestPostgresSAMLOpensOnlyAccountsItMade(t *testing.T) {
	store, s, x := companyAuth(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	own := func(who string) User {
		t.Helper()
		user, _, err := callback(s, SignInProfile{Subject: who + x, Email: who + x + "@example.test", EmailVerified: true}, "")
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	anna, operator := own("anna"), own("operator")
	exec(`UPDATE paperboat.users SET role='operations' WHERE id=$1`, operator.ID)
	team, org := "saml-"+x, "org_"+x
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,display_name,workos_organization_id) VALUES($1,$2,1,'Acme',$3)`, team, anna.ID, org)
	connection := func(id string) {
		t.Helper()
		exec(`INSERT INTO paperboat.team_identity_state(team_id,connections) VALUES($1,jsonb_build_array(jsonb_build_object('id',$2::text,'state','active')))
 ON CONFLICT (team_id) DO UPDATE SET connections=EXCLUDED.connections`, team, id)
	}
	connection("conn_1" + x)
	samlFrom := func(session, subject, who string) (User, Session, error) {
		return callback(s, SignInProfile{Subject: subject + x, Email: who + x + "@example.test", EmailVerified: true, AuthenticationMethod: "SSO", OrganizationID: org}, session)
	}
	saml := func(subject, who, open string) (User, error) {
		t.Helper()
		var session string
		if open != "" {
			if err := store.Pool().QueryRow(ctx, `SELECT id FROM paperboat.sessions WHERE user_id=$1 AND revoked_at IS NULL LIMIT 1`, open).Scan(&session); err != nil {
				t.Fatal(err)
			}
		}
		user, _, err := samlFrom(session, subject, who)
		return user, err
	}
	first := func(what, subject, who, open string) {
		t.Helper()
		if user, err := saml(subject, who, open); !errors.Is(err, ErrCompanyAccountFirst) {
			t.Fatalf("%s: %+v %v", what, user, err)
		}
	}
	// The hosted sign-in links the company to the account of the address by itself, or comes with a new identity for it.
	first("the owner", "anna", "anna", "")
	first("the owner, as somebody new", "evil", "anna", "")
	first("a server operator", "operator", "operator", "")
	first("the owner, for somebody else who is signed in", "anna", "anna", operator.ID)
	if user, err := saml("anna", "anna", anna.ID); err != nil || user.ID != anna.ID || !user.EmailVerified {
		t.Fatalf("anna, signed in: %+v %v", user, err)
	}
	first("anna connected once, and signed out", "anna", "anna", "")

	lisa, err := saml("lisa", "lisa", "")
	if err != nil || lisa.EmailVerified {
		t.Fatalf("a new person: %+v %v", lisa, err)
	}
	if user, err := saml("lisa", "lisa", ""); err != nil || user.ID != lisa.ID || user.EmailVerified {
		t.Fatalf("the company opens the account it made: %+v %v", user, err)
	}
	// The company calls its people something else: an account keeps its own address, proved or not.
	for open, subject := range map[string]string{anna.ID: "anna", "": "lisa"} {
		if user, err := saml(subject, "victim-"+subject, open); err != nil || user.PrimaryEmail != subject+x+"@example.test" || user.EmailVerified != (open != "") {
			t.Fatalf("%s renamed by the company: %+v %v", subject, user, err)
		}
	}
	connection("conn_2" + x)
	first("another connection of the same team", "lisa", "lisa", "")
	first("another connection, while the account is still open by the first one", "lisa", "lisa", lisa.ID)
	exec(`UPDATE paperboat.team_identity_state SET connections=jsonb_build_array(jsonb_build_object('id','conn_1'||$2::text,'state','active'),jsonb_build_object('id','conn_2'||$2::text,'state','active')) WHERE team_id=$1`, team, x)
	first("nobody says which of two connections it was", "lisa", "lisa", "")
	exec(`UPDATE paperboat.team_identity_state SET connections='[]' WHERE team_id=$1`, team)
	first("no connection", "lisa", "lisa", "")
	connection("conn_1" + x)
	_, stale, err := samlFrom("", "lisa", "lisa")
	if err != nil {
		t.Fatal(err)
	}
	if user := own("lisa"); user.ID != lisa.ID || !user.EmailVerified {
		t.Fatalf("lisa's own sign-in: %+v", user)
	}
	first("lisa's own account now", "lisa", "lisa", "")
	// The company's session was open when its sign-in began, and lisa took the account over meanwhile.
	if user, _, err := samlFrom(stale.ID, "lisa", "lisa"); !errors.Is(err, ErrCompanyAccountFirst) {
		t.Fatalf("the company came in with a session that lisa's own sign-in ended: %+v %v", user, err)
	}
	var reaches bool
	if err := store.Pool().QueryRow(ctx, `SELECT saml_reaches FROM paperboat.users WHERE id=$1`, lisa.ID).Scan(&reaches); err != nil || !reaches {
		t.Fatalf("an account a company signed in to is not marked: %v", err)
	}
}

// A session that a company opened behind the hosted sign-in takes no address from its refresh either.
func TestPostgresARefreshOfACompanySessionKeepsTheAddress(t *testing.T) {
	_, s, x := companyAuth(t)
	ctx := context.Background()
	email := "kept" + x + "@example.test"
	before := SignInProfile{Subject: "kept" + x, Email: email, EmailVerified: true, AuthenticationMethod: "SSO", OrganizationID: "org_" + x, SessionID: "session_" + x, RefreshToken: "before", AccessExpiresAt: time.Now().Add(9 * time.Second)}
	after := before
	after.Email, after.RefreshToken, after.AccessExpiresAt = "victim"+x+"@example.test", "after", time.Now().Add(time.Hour)
	s.verifier = verifiedEmailRefreshVerifier{before: before, after: after}
	s.RequireProviderSessions("company-refresh-encryption-key")
	_, session, err := s.VerifyCallback(ctx, CallbackInput{Code: "code"})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "http://console.example.test/v1/me", nil)
	request.AddCookie(&http.Cookie{Name: SessionCookieName, Value: session.Token})
	for range 2 {
		if user, _, err := s.AuthenticateRequest(ctx, request); err != nil || user.PrimaryEmail != email || user.EmailVerified {
			t.Fatalf("after the refresh: %+v %v", user, err)
		}
	}
}

// Whoever used the account before its person claimed it keeps no way in, and nothing the account holds is deleted.
func TestPostgresAClaimedAccountEndsEarlierAccess(t *testing.T) {
	store, s, x := companyAuth(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, q, args...); err != nil {
			t.Fatalf("%v in %s", err, q)
		}
	}
	email := "claimed" + x + "@example.test"
	var id string
	if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		if id, _, err = CreateAccountTx(ctx, tx, NewAccount{Email: email, Name: "Worker", Invited: true, Method: "company"}); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE users SET made_by_company='team' WHERE id=$1`, id); err != nil {
			return err
		}
		_, err = s.CreateCompanySessionTx(ctx, tx, id, "team", "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cli, machine, tunnel, team, recording := "cli_"+x, "machine_"+x, "tunnel_"+x, "claimed-"+x, "rec_"+uuid.NewString()
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Side')`, team, id)
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,'pb','phone','app','android',ARRAY['account:read'],'active',now(),now())`, cli, id)
	exec(`INSERT INTO paperboat.cli_refresh_tokens(token_hash,cli_client_session_id,state,expires_at,created_at) VALUES('rt_'||$1,$1,'active',now()+interval '1 day',now())`, cli)
	exec(`INSERT INTO paperboat.cli_access_tokens(token_hash,cli_client_session_id,expires_at,created_at) VALUES('at_'||$1,$1,now()+interval '1 hour',now())`, cli)
	exec(`INSERT INTO paperboat.phones(id,user_id,installation_hash,session_id,name,os,created_at,push_address) VALUES('machine_phone'||$1,$2,$1,$3,'phone','android',now(),'push')`, x, id, cli)
	exec(`INSERT INTO paperboat.managed_ssh_client_keys(fingerprint,user_id,cli_client_session_id,algorithm,public_key) VALUES(sha256(convert_to($1,'UTF8')),$2,$1,'ssh-ed25519',repeat('k',80))`, cli, id)
	exec(`INSERT INTO paperboat.account_e2ee_keys(key_id,user_id,public_key,fingerprint,cli_client_session_id) VALUES('aek_'||md5($1),$2,sha256(convert_to('pk'||$1,'UTF8')),sha256(convert_to('fp'||$1,'UTF8')),$1)`, cli, id)
	exec(`INSERT INTO paperboat.api_tokens(id,account_id,name,secret_hash,expires_at) VALUES('tok_'||$1,$2,'ci',sha256(convert_to($1,'UTF8')),now()+interval '1 day')`, x, id)
	// A team's token and key act as this person too.
	exec(`INSERT INTO paperboat.api_tokens(id,account_id,team_id,name,secret_hash,expires_at) VALUES('team_tok_'||$1,$2,$3,'ci',sha256(convert_to('t'||$1,'UTF8')),now()+interval '1 day')`, x, id, team)
	exec(`INSERT INTO paperboat.recipes(id,token_id,account_id,name,source,canonical,auth_hash,expires_at) VALUES('recipe_'||$1,substr(md5($1),1,10),$2,'ci','','{"expires":"90d"}',sha256(convert_to('r'||$1,'UTF8')),now()+interval '1 day')`, x, id)
	exec(`INSERT INTO paperboat.mcp_authorizations(consent_id,user_id,subject,client_id,client_name) VALUES('agent'||$1,$2,'subject','client','Editor')`, x, id)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$1,'m-'||md5($1),'linux','amd64','/workspace','online','occupied',true,1)`, machine, id)
	// A computer the team owns, joined by this account and with its pb login on it.
	teamMachine, teamCLI := "team_machine_"+x, "team_cli_"+x
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,owner_team_id) VALUES($1,$2,$1,'t-'||md5($1),'linux','amd64','/workspace','online','occupied',true,1,$3)`, teamMachine, id, team)
	exec(`INSERT INTO paperboat.machine_control_renewals(operation_id,machine_id,installation_generation,credential_jti,issued_at,expires_at,session_generation) VALUES('op'||$1,$1,1,'jti'||$1,now(),now()+interval '1 hour',1)`, teamMachine)
	exec(`INSERT INTO paperboat.machine_control_sessions(machine_id,installation_generation,session_generation,operation_id,credential_jti,issued_at,expires_at) VALUES($1,1,1,'op'||$1,'jti'||$1,now(),now()+interval '1 hour')`, teamMachine)
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,user_machine_id) VALUES($1,$2,'pb','server','linux','linux',ARRAY['account:read'],'active',now(),now(),$3)`, teamCLI, id, teamMachine)
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,'web','endpoint_'||gen_random_uuid(),'https://tunnel-'||md5($1)||'.example.test',$3,$2)`, tunnel, id, machine)
	exec(`INSERT INTO paperboat.access_keys(id,token_hash,resource_kind,resource_id,name,created_by,created_at) VALUES('key_'||$1,sha256(convert_to($1,'UTF8')),'tunnel',$1,'hook',$2,now())`, tunnel, id)
	teamTunnel := "team_tunnel_" + x
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,owner_team_id) VALUES($1,$2,'side','endpoint_'||gen_random_uuid(),'https://tunnel-'||md5($1)||'.example.test',$3,$2,$4)`, teamTunnel, id, teamMachine, team)
	exec(`INSERT INTO paperboat.access_keys(id,token_hash,resource_kind,resource_id,name,created_by,created_at) VALUES('key_'||$1,sha256(convert_to($1,'UTF8')),'tunnel',$1,'hook',$2,now())`, teamTunnel, id)
	exec(`INSERT INTO paperboat.team_invitations(invitation_id,team_id,recipient_email,created_by,expires_at,role) VALUES('invitation_'||$1,$1,'guest@example.test',$2,now()+interval '1 day','member')`, team, id)
	exec(`INSERT INTO paperboat.session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at) VALUES($1,'personal:'||$2,$3,'m','session_'||$1,'rule',1,now())`, recording, id, machine)
	exec(`INSERT INTO paperboat.recording_shares(id,recording_id,machine_id,created_by,audience,secret_sealed,key_sealed) VALUES('rsh_'||substr(md5($1),1,22),$1,$2,$3,'public',decode(repeat('00',1168),'hex'),decode(repeat('00',60),'hex'))`, recording, machine, id)
	exec(`INSERT INTO paperboat.selfhost_join_tokens(id,token_hash,scope_kind,scope_id,region,slug,name,created_by,expires_at) VALUES('join_'||$1,sha256(convert_to($1,'UTF8')),'account',$2,'eu','s'||$1,'server',$2,now()+interval '1 hour')`, x, id)
	exec(`INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,region,slug,name,address) VALUES('server_'||$1,'account',$2,'eu','s'||$1,'server','192.0.2.10')`, x, id)
	exec(`INSERT INTO paperboat.selfhost_share_codes(code_hash,server_id,scope_kind,scope_id,created_by,expires_at) VALUES(sha256(convert_to($1,'UTF8')),'server_'||$1,'account',$2,$2,now()+interval '1 hour')`, x, id)

	ways := map[string]string{
		"browser":        `SELECT count(*) FROM paperboat.sessions WHERE user_id=$1 AND revoked_at IS NULL`,
		"pb or phone":    `SELECT count(*) FROM paperboat.cli_client_sessions WHERE user_id=$1 AND state='active'`,
		"access token":   `SELECT count(*) FROM paperboat.cli_access_tokens a JOIN paperboat.cli_client_sessions c ON c.id=a.cli_client_session_id WHERE c.user_id=$1 AND a.revoked_at IS NULL`,
		"refresh token":  `SELECT count(*) FROM paperboat.cli_refresh_tokens a JOIN paperboat.cli_client_sessions c ON c.id=a.cli_client_session_id WHERE c.user_id=$1 AND a.state='active'`,
		"phone notices":  `SELECT count(*) FROM paperboat.phones p JOIN paperboat.cli_client_sessions c ON c.id=p.session_id AND c.state='active' WHERE p.user_id=$1`,
		"SSH key":        `SELECT count(*) FROM paperboat.managed_ssh_client_keys WHERE user_id=$1 AND state='active'`,
		"E2EE key":       `SELECT count(*) FROM paperboat.account_e2ee_keys WHERE user_id=$1 AND revoked_at IS NULL`,
		"API token":      `SELECT count(*) FROM paperboat.api_tokens WHERE account_id=$1 AND revoked_at IS NULL`,
		"recipe":         `SELECT count(*) FROM paperboat.recipes WHERE account_id=$1 AND revoked_at IS NULL`,
		"agent":          `SELECT count(*) FROM paperboat.mcp_authorizations WHERE user_id=$1 AND revoked_at IS NULL`,
		"access key":     `SELECT count(*) FROM paperboat.access_keys WHERE created_by=$1`,
		"invitation":     `SELECT count(*) FROM paperboat.team_invitations WHERE created_by=$1 AND accepted_at IS NULL AND cancelled_at IS NULL`,
		"server code":    `SELECT count(*) FROM paperboat.selfhost_join_tokens WHERE created_by=$1`,
		"share code":     `SELECT count(*) FROM paperboat.selfhost_share_codes WHERE created_by=$1`,
		"recording link": `SELECT count(*) FROM paperboat.recording_shares WHERE created_by=$1`,
	}
	count := func(what, q string, want int) {
		t.Helper()
		var n int
		if err := store.Pool().QueryRow(ctx, q, id).Scan(&n); err != nil || n != want {
			t.Errorf("%s: %d (%v), want %d", what, n, err, want)
		}
	}
	for what, q := range ways {
		before := 1
		if what == "pb or phone" || what == "API token" || what == "access key" {
			before = 2
		}
		count(what+" before", q, before)
	}
	if user, _, err := callback(s, SignInProfile{Subject: "claimed" + x, Email: email, EmailVerified: true}, ""); err != nil || user.ID != id {
		t.Fatalf("the person's own sign-in: %+v %v", user, err)
	}
	for what, q := range ways {
		want := 0
		if what == "browser" {
			want = 1 // the person's own
		}
		count(what, q, want)
	}
	for what, q := range map[string]string{
		"machine": `SELECT count(*) FROM paperboat.user_machines WHERE user_id=$1 AND owner_team_id IS NULL AND state='online' AND online AND revoked_at IS NULL AND deleted_at IS NULL`,
		// What a machine's own credential is checked against (controlplane currentControlSession, privateaccess verifyMachine).
		"the team's machine": `SELECT count(*) FROM paperboat.user_machines m JOIN paperboat.machine_control_sessions c ON c.machine_id=m.id AND c.installation_generation=m.installation_generation AND c.expires_at>now()
 WHERE m.user_id=$1 AND m.owner_team_id IS NOT NULL AND m.state='online' AND m.online AND m.seat_state='occupied' AND m.revoked_at IS NULL AND m.deleted_at IS NULL`,
		"tunnel":    `SELECT count(*) FROM paperboat.tunnels WHERE account_id=$1 AND owner_team_id IS NULL AND deleted_at IS NULL`,
		"team":      `SELECT count(*) FROM paperboat.teams WHERE owner_account=$1 AND deleted_at IS NULL`,
		"recording": `SELECT count(*) FROM paperboat.session_recordings WHERE team_id='personal:'||$1`,
	} {
		count(what+" stays", q, 1)
	}
}
