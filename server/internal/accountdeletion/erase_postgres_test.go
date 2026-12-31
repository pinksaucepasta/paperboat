package accountdeletion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/audit/audittest"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/environment"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
)

type fixture struct {
	t      *testing.T
	store  *db.DB
	writer *audit.Writer
	svc    *Service
	suffix string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated remote PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	writer := audit.NewWriter(store)
	machines := usermachines.New(store, writer, usermachines.Policy{}, nil)
	mail := config.TransactionalMail{ConsoleOrigin: "https://console.example.test"}
	t.Cleanup(mailtest.On(t, store))
	return &fixture{t: t, store: store, writer: writer, svc: New(store, machines, mail), suffix: fmt.Sprint(time.Now().UnixNano())}
}

func (f *fixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.store.SQL().ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatalf("%v: %s", err, query)
	}
}

func (f *fixture) count(query string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.store.SQL().QueryRowContext(f.t.Context(), query, args...).Scan(&n); err != nil {
		f.t.Fatalf("%v: %s", err, query)
	}
	return n
}

func (f *fixture) id(kind string) string {
	return kind + "_" + f.suffix + "_" + fmt.Sprint(time.Now().UnixNano())
}

func digest(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

// user creates an active account whose email is name@example.test.
func (f *fixture) user(name string) auth.User {
	id := name + "_" + f.suffix
	email := id + "@example.test"
	f.exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$2,$3,'active')`, id, "subj_"+id, email)
	return auth.User{ID: id, ProviderSubject: "subj_" + id, PrimaryEmail: email, Status: "active"}
}

// seedPersonal gives the account one of each personal thing the deletion must handle.
func (f *fixture) seedPersonal(u auth.User) (machine string) {
	f.t.Helper()
	sessionID := "sess_" + u.ID
	f.exec(`INSERT INTO sessions(id,user_id,session_hash,csrf_hash,expires_at) VALUES($1,$2,$3,'csrf',now()+interval '1 day')`, sessionID, u.ID, hex.EncodeToString(digest(sessionID)))
	cli := "cli_" + u.ID
	f.exec(`INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,'pb','laptop','linux','linux',ARRAY['account:read'],'active',now(),now())`, cli, u.ID)
	f.exec(`INSERT INTO cli_refresh_tokens(token_hash,cli_client_session_id,state,expires_at,created_at) VALUES($1,$2,'active',now()+interval '1 day',now())`, "rt_"+u.ID, cli)
	f.exec(`INSERT INTO cli_access_tokens(token_hash,cli_client_session_id,expires_at,created_at) VALUES($1,$2,now()+interval '1 hour',now())`, "at_"+u.ID, cli)
	f.exec(`INSERT INTO api_tokens(id,account_id,name,secret_hash,expires_at) VALUES($1,$2,'ci',$3,now()+interval '1 day')`, "tok_"+u.ID, u.ID, digest("tok_"+u.ID))
	f.exec(`INSERT INTO recipes(id,token_id,account_id,name,source,canonical,auth_hash,expires_at) VALUES($1,substr(md5($1),1,10),$2,'ci','','{"expires":"90d"}',$3,now()+interval '1 day')`, "recipe_"+u.ID, u.ID, digest("recipe_"+u.ID))
	machine = "machine_" + u.ID
	f.exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$1,'m-'||md5($1),'linux','amd64','/workspace','online','occupied',true,1)`, machine, u.ID)
	f.exec(`INSERT INTO user_favorites(user_id,kind,resource_id) VALUES($1,'machine',$2)`, u.ID, machine)
	f.exec(`INSERT INTO team_company_log(team_id,source,action,subject,ok,answer) SELECT 'team_x','sign_in','sign_in',upper(primary_email),false,'' FROM users WHERE id=$1`, u.ID)
	f.exec(`INSERT INTO team_scim(team_id) VALUES('team_x') ON CONFLICT DO NOTHING`)
	f.exec(`INSERT INTO team_directory_removed(team_id,address) SELECT 'team_x',sha256(convert_to(primary_email,'UTF8')) FROM users WHERE id=$1`, u.ID)
	f.exec(`INSERT INTO product_usage_days(feature,day,account_id,hours,seen_at) VALUES('active',current_date,$1,1,now())`, u.ID)
	f.exec(`INSERT INTO user_identities(user_id,provider,provider_subject,email) VALUES($1,'workos',$2,$3)`, u.ID, u.ProviderSubject, u.PrimaryEmail)
	f.exec(`INSERT INTO account_e2ee_keys(key_id,user_id,public_key,fingerprint) VALUES($1,$2,$3,$3)`, e2eeKeyID(u), u.ID, digest("pk_"+u.ID))
	f.exec(`INSERT INTO environment_vault_scopes(owner_kind,owner_id,machine_id,key_epoch,revision,document_id,envelope,writer_public,workspace_id)
		VALUES('personal',$1,'',1,1,$2,'\x01',$3,'personal')`, u.ID, "sha256:"+hex.EncodeToString(digest("doc_"+u.ID)), digest("writer_"+u.ID))
	testutil.LeasedTunnel{ID: "lease_" + u.ID, Host: "temporary-" + uuidFor(u.ID) + ".example.test", Account: u.ID, Machine: machine, Ready: true}.Insert(f.t, f.store.SQL())
	f.exec(`INSERT INTO tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id)
		VALUES($1,$2,'docs',$3,'https://tunnel-'||md5($1)||'.example.test',$4,$2)`, "tun_"+u.ID, u.ID, "endpoint_"+uuidFor(u.ID), machine)
	f.exec(`SELECT claim_managed_hostname('tunnel-'||md5($1)||'.example.test','tunnel',$1)`, "tun_"+u.ID)
	f.exec(`INSERT INTO billing_workspaces(id,user_id,provider_subscription_id,state) VALUES($1,$2,$3,'active')`, "bw_"+u.ID, u.ID, "sub_"+u.ID)
	f.exec(`INSERT INTO peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,signer_public_key,issued_at,expires_at,key_id)
		VALUES($1,$2,$3,'cli',1,1,decode(repeat('00',200),'hex'),$4,$5,now(),now()+interval '1 day',$6)`, digest("quic_"+u.ID), u.ID, "peer_"+u.ID, digest("qpk_"+u.ID), digest("signer_"+u.ID), e2eeKeyID(u))
	f.exec(`INSERT INTO peer_network_identities(user_id,endpoint_id,role,endpoint_generation,machine_generation,key_generation,wireguard_public_key,quic_certificate_fingerprint,virtual_address,created_at,updated_at)
		VALUES($1,$2,'cli',1,0,1,$3,$4,$5::inet,now(),now())`, u.ID, "peer_"+u.ID, digest("wg_"+u.ID), digest("quic_"+u.ID), f.virtualAddress())
	if err := f.writer.Write(f.t.Context(), audit.Event{ActorUserID: u.ID, ActorType: audit.ActorUser, EventType: "machine.renamed", ResourceType: "user_machine", ResourceID: machine, Metadata: map[string]any{}}); err != nil {
		f.t.Fatal(err)
	}
	return machine
}

// e2eeKeyID is the account's E2EE key id, a fixed function of the account.
func e2eeKeyID(u auth.User) string { return "aek_" + strings.ReplaceAll(u.ID, "_", "")[:20] }

// uuidFor returns a version-4 UUID shaped value derived from id, as tunnels require.
func uuidFor(id string) string {
	h := hex.EncodeToString(digest(id))
	return h[0:8] + "-" + h[8:12] + "-4" + h[13:16] + "-8" + h[17:20] + "-" + h[20:32]
}

func (f *fixture) virtualAddress() string {
	n := time.Now().UnixNano()
	return fmt.Sprintf("100.127.%d.%d", (n/256)%250+1, n%250+1)
}

// seedTeam creates a team owned by owner with the given extra active members.
func (f *fixture) seedTeam(owner auth.User, name string, members ...string) string {
	f.t.Helper()
	team := f.id("team")
	f.exec(`INSERT INTO teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,$3)`, team, owner.ID, name)
	f.exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, owner.ID)
	for _, m := range members {
		f.exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, team, m)
	}
	return team
}

func (f *fixture) jobs(userID string) map[string]int {
	f.t.Helper()
	out := map[string]int{}
	rows, err := f.store.SQL().QueryContext(f.t.Context(), `SELECT kind, state FROM account_deletion_jobs WHERE user_id=$1`, userID)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, state string
		if err := rows.Scan(&kind, &state); err != nil {
			f.t.Fatal(err)
		}
		out[kind+":"+state]++
	}
	return out
}

func TestAccountDeletionErasesPersonalData(t *testing.T) {
	f := newFixture(t)
	u := f.user("erase")
	other := f.user("erase_other")
	machine := f.seedPersonal(u)
	// The account's personal layer inside a team workspace it does not own must be erased too.
	f.exec(`INSERT INTO environment_vault_scopes(owner_kind,owner_id,machine_id,key_epoch,revision,document_id,envelope,writer_public,workspace_id)
		VALUES('personal',$1,'',1,1,$2,'\x01',$3,'team_workspace')`, u.ID, "sha256:"+hex.EncodeToString(digest("teamdoc_"+u.ID)), digest("teamwriter_"+u.ID))
	f.exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$1,'other','linux','amd64','/workspace','online','occupied',true,1)`, "m2_"+u.ID, u.ID)
	f.exec(`INSERT INTO personal_buckets(account_id,endpoint,region,bucket,access_key_id,secret,checked_at) VALUES($1,'https://s3.example.test','test-region','own-bucket','test-access','\x00',now())`, u.ID)
	// They manage a teammate's tunnel, and changed who can open it last.
	f.seedPersonal(other)
	f.exec(`INSERT INTO browser_viewer_policies(resource_kind,resource_id,owner_account_id,audience,allowed_emails,generation,updated_by_account) VALUES('tunnel',$1,$2,'specific_emails','{guest@partner.test}',1,$3)`, "tun_"+other.ID, other.ID, u.ID)
	ownedAlone := f.seedTeam(u, "Solo team")
	inOther := f.seedTeam(other, "Other team", u.ID)
	f.exec(`INSERT INTO transactional_mail_outbox(mail_id,payload,state) VALUES($1,jsonb_build_object('to',jsonb_build_array($2::text)),'failed')`, "mail_"+u.ID, u.PrimaryEmail)
	tagged := strings.Replace(u.PrimaryEmail, "@", "+tag@", 1)
	f.exec(`INSERT INTO sign_in_links(token_hash,kind,email,mailed,created_by,expires_at) VALUES(sha256(convert_to($1,'UTF8')),'confirm_email',$1,true,'sign-up',now()+interval '1 hour')`, tagged)
	if pv, err := f.svc.Preview(t.Context(), u, time.Now()); err != nil || pv.EnvVaults != 2 {
		t.Fatalf("preview ENV scopes = %d (err %v), want the personal and the team-workspace layer", pv.EnvVaults, err)
	}
	if err := f.svc.Delete(t.Context(), u, time.Now(), u.PrimaryEmail); err != nil {
		t.Fatal(err)
	}
	checks := map[string]struct {
		query string
		want  int
	}{
		"browser session revoked":          {`SELECT count(*) FROM sessions WHERE user_id=$1 AND revoked_at IS NULL`, 0},
		"CLI session revoked":              {`SELECT count(*) FROM cli_client_sessions WHERE user_id=$1 AND state='active'`, 0},
		"CLI refresh token revoked":        {`SELECT count(*) FROM cli_refresh_tokens rt JOIN cli_client_sessions cs ON cs.id=rt.cli_client_session_id WHERE cs.user_id=$1 AND rt.state='active'`, 0},
		"CLI access token revoked":         {`SELECT count(*) FROM cli_access_tokens at JOIN cli_client_sessions cs ON cs.id=at.cli_client_session_id WHERE cs.user_id=$1 AND at.revoked_at IS NULL`, 0},
		"API token revoked":                {`SELECT count(*) FROM api_tokens WHERE account_id=$1 AND revoked_at IS NULL`, 0},
		"recipe revoked":                   {`SELECT count(*) FROM recipes WHERE account_id=$1 AND revoked_at IS NULL`, 0},
		"machines deleted":                 {`SELECT count(*) FROM user_machines WHERE user_id=$1 AND deleted_at IS NULL`, 0},
		"mail to them removed":             {`SELECT count(*) FROM transactional_mail_outbox WHERE mail_id='mail_'||$1`, 0},
		"only the other's in company logs": {`SELECT count(*) FROM team_company_log WHERE subject<>'' AND $1<>''`, 1},
		"a company's block stays":          {`SELECT count(*) FROM team_directory_removed WHERE address=(SELECT sha256(convert_to($1||'@example.test','UTF8')))`, 1},
		"favorites removed":                {`SELECT count(*) FROM user_favorites WHERE user_id=$1`, 0},
		"usage counters removed":           {`SELECT count(*) FROM product_usage_days WHERE account_id=$1`, 0},
		"identity links removed":           {`SELECT count(*) FROM user_identities WHERE user_id=$1`, 0},
		"own bucket removed":               {`SELECT count(*) FROM personal_buckets WHERE account_id=$1`, 0},
		"E2EE keys removed":                {`SELECT count(*) FROM account_e2ee_keys WHERE user_id=$1`, 0},
		"peer identities removed":          {`SELECT count(*) FROM peer_network_identities WHERE user_id=$1`, 0},
		"personal ENV removed":             {`SELECT count(*) FROM environment_vault_scopes WHERE owner_kind='personal' AND owner_id=$1`, 0},
		"temporary tunnels ended":          {`SELECT count(*) FROM tunnel_leases l JOIN tunnels t ON t.id=l.tunnel_id WHERE t.account_id=$1 AND l.end_reason IS NULL`, 0},
		"tunnels deleted":                  {`SELECT count(*) FROM tunnels WHERE account_id=$1 AND deleted_at IS NULL`, 0},
		"names free for anyone":            {`SELECT count(*) FROM managed_hostnames WHERE resource_kind='tunnel' AND resource_id IN ('tun_'||$1,'lease_'||$1)`, 0},
		"single-member team deleted":       {`SELECT count(*) FROM teams WHERE team_id=$1 AND deleted_at IS NULL`, 0},
		"membership of other team removed": {`SELECT count(*) FROM team_members WHERE team_id=$1 AND account_id=$2 AND active`, 0},
		"subscription kept for invoices":   {`SELECT count(*) FROM billing_workspaces WHERE user_id=$1 AND provider_subscription_id IS NOT NULL`, 1},
		"changes to others' lists":         {`SELECT count(*) FROM browser_viewer_policies WHERE updated_by_account=$1`, 0},
		"audit actor cleared":              {`SELECT count(*) FROM audit_events WHERE actor_user_id=$1 OR account_id=$1`, 0},
	}
	for name, c := range checks {
		var n int
		if name == "membership of other team removed" {
			n = f.count(c.query, inOther, u.ID)
		} else if name == "single-member team deleted" {
			n = f.count(c.query, ownedAlone)
		} else {
			n = f.count(c.query, u.ID)
		}
		if n != c.want {
			t.Errorf("%s: %d rows, want %d", name, n, c.want)
		}
	}
	if n := f.count(`SELECT count(*) FROM browser_viewer_policies WHERE resource_id=$1 AND updated_by_account=owner_account_id AND allowed_emails='{guest@partner.test}'`, "tun_"+other.ID); n != 1 {
		t.Error("the teammate's list is gone or changed")
	}
	if got := f.count(`SELECT count(*) FROM audit_events WHERE actor_type='deleted_user' AND actor_email IS NULL AND actor_user_id IS NULL`); got == 0 {
		t.Error("the anonymized audit event is missing")
	}
	delRows, err := f.store.SQL().QueryContext(t.Context(), `SELECT actor_type,coalesce(actor_user_id,''),coalesce(actor_email,''),coalesce(actor_id,''),result,resource_type,coalesce(activity_target_name,''),coalesce(metadata::text,''),coalesce(changes::text,''),coalesce(targets::text,''),coalesce(client_ip,''),coalesce(user_agent,'')
 FROM audit_events WHERE event_type='account.deleted' AND resource_id=$1`, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer delRows.Close()
	delCount := 0
	for delRows.Next() {
		var actorType, actorUserID, actorEmail, actorID, result, resourceType, targetName, rawMeta, rawChanges, rawTargets, clientIP, userAgent string
		if err := delRows.Scan(&actorType, &actorUserID, &actorEmail, &actorID, &result, &resourceType, &targetName, &rawMeta, &rawChanges, &rawTargets, &clientIP, &userAgent); err != nil {
			t.Fatal(err)
		}
		if actorType != "deleted_user" || actorUserID != "" || actorEmail != "" || actorID != "" || result != "success" || resourceType != "account" || targetName != "" || rawChanges != "" || rawTargets != "" || clientIP != "" || userAgent != "" {
			t.Fatalf("account.deleted = actor_type=%q actor_user_id=%q actor_email=%q actor_id=%q result=%q resource_type=%q target=%q changes=%q targets=%q ip=%q ua=%q", actorType, actorUserID, actorEmail, actorID, result, resourceType, targetName, rawChanges, rawTargets, clientIP, userAgent)
		}
		if strings.Contains(rawMeta, u.PrimaryEmail) || strings.Contains(rawMeta, u.ProviderSubject) || strings.Contains(rawMeta, "@") {
			t.Fatalf("account.deleted metadata kept personal data: %s", rawMeta)
		}
		delCount++
	}
	if delRows.Err() != nil || delCount != 1 {
		t.Fatalf("account.deleted count = %d, want 1 (%v)", delCount, delRows.Err())
	}
	if n := f.count(`SELECT count(*) FROM sign_in_links WHERE email=$1`, tagged); n != 0 {
		t.Error("a sign-in link to another form of the address is still there")
	}
	var status, email string
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT status, primary_email FROM users WHERE id=$1`, u.ID).Scan(&status, &email); err != nil {
		t.Fatal(err)
	}
	if status != "deleted" || strings.Contains(email, "@") {
		t.Errorf("tombstone status=%q email=%q", status, email)
	}
	want := map[string]int{"workos_user:queued": 1, "stripe_subscription:queued": 1, "confirmation_mail:queued": 1}
	got := f.jobs(u.ID)
	for k, n := range want {
		if got[k] != n {
			t.Errorf("job %s: %d, want %d (all: %v)", k, got[k], n, got)
		}
	}
	_ = machine
}

func TestAccountDeletionRefusals(t *testing.T) {
	f := newFixture(t)
	u := f.user("refuse")
	f.seedPersonal(u)
	stale := time.Now().Add(-ReauthenticationWindow - time.Minute)
	if err := f.svc.Delete(t.Context(), u, stale, u.PrimaryEmail); !errors.Is(err, ErrReauthenticationRequired) {
		t.Fatalf("stale sign-in: %v", err)
	}
	if err := f.svc.Delete(t.Context(), u, time.Now(), "someone@example.test"); !errors.Is(err, ErrConfirmationMismatch) {
		t.Fatalf("wrong email: %v", err)
	}
	member := f.user("refuse_member")
	shared := f.seedTeam(u, "Shared team", member.ID)
	err := f.svc.Delete(t.Context(), u, time.Now(), u.PrimaryEmail)
	var owned *OwnedTeamsError
	if !errors.As(err, &owned) || len(owned.Teams) != 1 || owned.Teams[0].Slug != shared || owned.Teams[0].Members != 2 {
		t.Fatalf("owned team with members: %v", err)
	}
	if f.count(`SELECT count(*) FROM users WHERE id=$1 AND status='active'`, u.ID) != 1 || f.count(`SELECT count(*) FROM sessions WHERE user_id=$1 AND revoked_at IS NULL`, u.ID) != 1 {
		t.Fatal("a refused deletion changed the account")
	}
}

func TestAccountDeletionAllowsSignUpAgain(t *testing.T) {
	f := newFixture(t)
	u := f.user("again")
	f.seedPersonal(u)
	if err := f.svc.Delete(t.Context(), u, time.Now(), u.PrimaryEmail); err != nil {
		t.Fatal(err)
	}
	verifier := fixedVerifier{subject: "subj_new_" + u.ID, email: u.PrimaryEmail}
	writer := f.writer
	signIn := auth.NewService(f.store, writer, verifier, []string{"test-accountdeletion-key"}, false)
	again, _, err := signIn.VerifyCallback(t.Context(), auth.CallbackInput{Code: "code", RedirectURI: "https://console.example.test/callback", State: "state"})
	if err != nil {
		t.Fatalf("sign-up after deletion: %v", err)
	}
	if again.ID == u.ID || again.Status != "active" || again.PrimaryEmail != u.PrimaryEmail {
		t.Fatalf("new account = %+v, deleted account %s", again, u.ID)
	}
	f.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = f.store.SQL().ExecContext(ctx, `DELETE FROM sessions WHERE user_id=$1`, again.ID)
	})
}

// fixedVerifier answers every sign-in with one WorkOS profile.
type fixedVerifier struct {
	subject, email string
}

func (v fixedVerifier) VerifyCallback(context.Context, auth.CallbackInput) (auth.SignInProfile, error) {
	return auth.SignInProfile{Subject: v.subject, Email: v.email, EmailVerified: true, DisplayName: "Again"}, nil
}

// FIX-TEAMLOCK2: a deletion waits for its own account's ENV and teams, never for another account's. With
// another account's ENV transaction open (ROW SHARE on the team write fence, that account's ENV lock) the
// deletion completes; with the deleted account's own ENV transaction open it waits until that one ends.
func TestAccountDeletionWaitsOnlyForItsOwnAccount(t *testing.T) {
	f := newFixture(t)
	u := f.user("scoped")
	other := f.user("bystander")
	own := f.seedTeam(u, "Own team")
	holdENV := func(account string) (release func()) {
		// A team in another fence bucket: one of 16 random ids shared the owned team's bucket and blocked the deletion.
		bystander := ""
		for i := 0; bystander == ""; i++ {
			if candidate := fmt.Sprintf("bystander-team-%s-%d", account, i); db.TeamWriteFenceBucket(candidate) != db.TeamWriteFenceBucket(own) {
				bystander = candidate
			}
		}
		held, done, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			finished <- f.store.InReadCommittedTx(t.Context(), func(ctx context.Context, tx *db.Tx) error {
				if err := db.LockTeamsFor(ctx, tx, false, bystander); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,$2))`, account, int64(environment.VaultAccountLockSeed)); err != nil {
					return err
				}
				close(held)
				<-done
				return nil
			})
		}()
		select {
		case <-held:
		case err := <-finished:
			t.Fatalf("ENV transaction ended before it held its locks: %v", err)
		case <-time.After(time.Minute):
			t.Fatal("ENV transaction did not take its locks within a minute")
		}
		return func() {
			close(done)
			if err := <-finished; err != nil {
				t.Error(err)
			}
		}
	}
	// Bounds are generous: a loaded database made a 10 s one fail a deletion that was merely slow.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	release := holdENV(other.ID)
	deleted := make(chan error, 1)
	go func() { deleted <- f.svc.Delete(ctx, u, time.Now(), u.PrimaryEmail) }()
	select {
	case err := <-deleted:
		release()
		if err != nil {
			t.Fatalf("deletion with another account's ENV transaction open: %v", err)
		}
	case <-ctx.Done():
		release()
		t.Fatal("the deletion waited for another account's ENV transaction")
	}

	v := f.user("waits")
	release = holdENV(v.ID)
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancelWait()
	go func() { deleted <- f.svc.Delete(waitCtx, v, time.Now(), v.PrimaryEmail) }()
	// The deletion polls for the lock with a bound of its own (about 30 s), so it never shows as a blocked backend;
	// it must still be running after a pause far longer than a deletion takes, yet shorter than that bound.
	select {
	case err := <-deleted:
		release()
		t.Fatalf("the deletion did not wait for its own account's ENV transaction (err %v)", err)
	case <-time.After(3 * time.Second):
	}
	release()
	if err := <-deleted; err != nil {
		t.Fatalf("deletion after its account's ENV transaction ended: %v", err)
	}
}

// A deleted account leaves packed events as it leaves rows: they stay, without the actor, and nobody else's change.
func TestAccountDeletionReachesPackedAuditEvents(t *testing.T) {
	f := newFixture(t)
	u, other := f.user("erase_packed"), f.user("erase_packed_other")
	// A chunk holds one workspace: ten teams make more chunks than one run of the job takes.
	teams := make([]string, 10)
	for i := range teams {
		teams[i] = f.seedTeam(other, "Packed team", u.ID)
		for _, actor := range []string{u.ID, other.ID, u.ID} {
			if err := f.writer.Write(t.Context(), audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: "environment.changed", ResourceType: "team", ResourceID: teams[i]}); err != nil {
				t.Fatal(err)
			}
		}
	}
	audittest.AgeAndPack(t, f.store)
	if n := f.count(`SELECT count(*) FROM audit_events WHERE resource_id=ANY($1)`, teams); n != 0 {
		t.Fatalf("%d events were not packed", n)
	}
	read := func(of string) (events []audit.Row) {
		t.Helper()
		if err := f.store.InReadOnlySnapshot(t.Context(), func(ctx context.Context, tx *db.Tx) error {
			events = nil
			for _, team := range teams {
				r := audit.Read{OldestFirst: true, Until: time.Now().Add(-24 * time.Hour)}
				r.InWorkspace("team:" + team)
				if of != "" {
					r.Filter(`actor_user_id=?`, of, func(e *audit.Head) bool { return e.ActorUserID == of }, audit.Term(audit.TermActor, of))
				}
				page, err := r.PageTx(ctx, tx, 100)
				if err != nil {
					return err
				}
				events = append(events, page...)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return events
	}
	want := read("")
	if len(want) != 30 || want[0].ActorUserID != u.ID || want[1].ActorUserID != other.ID || len(read(u.ID)) != 20 {
		t.Fatalf("packed events before the deletion:\n%+v", want)
	}
	if err := f.svc.Delete(t.Context(), u, time.Now(), u.PrimaryEmail); err != nil {
		t.Fatal(err)
	}
	for i := range want {
		if want[i].ActorUserID == u.ID {
			want[i].ActorType, want[i].ActorUserID, want[i].ActorEmail = "deleted_user", "", ""
		}
	}
	// Whatever the job has done so far, nothing readable names the account.
	check := func(state string, wantChunks int) {
		t.Helper()
		if got := read(""); !slices.Equal(got, want) {
			t.Fatalf("events:\n%+v\nwant\n%+v", got, want)
		}
		if got := read(u.ID); len(got) != 0 {
			t.Fatalf("%d events are still found by the account", len(got))
		}
		if n := f.count(`SELECT count(*) FROM audit_chunks WHERE terms && ARRAY[$1::int]`, audit.Term(audit.TermActor, u.ID)); n != wantChunks {
			t.Fatalf("%d chunks name the account, want %d", n, wantChunks)
		}
		if n := f.jobs(u.ID)[audit.DeletedActorJob+":"+state]; n != 1 {
			t.Fatalf("jobs = %v, want the chunks' one %s", f.jobs(u.ID), state)
		}
	}
	check("queued", 10)
	// The job is run although it used up its attempts, and a new worker goes on where the first one stopped.
	f.exec(`DELETE FROM account_deletion_jobs WHERE user_id<>$1 OR kind<>$2`, u.ID, audit.DeletedActorJob)
	f.exec(`UPDATE account_deletion_jobs SET attempts=$1`, maxJobAttempts)
	f.exec(`INSERT INTO product_usage_days(feature,day,account_id,hours,seen_at) VALUES('active',current_date,$1,1,now())`, u.ID) // written while the deletion ran
	for _, step := range []struct {
		state  string
		chunks int
	}{{"queued", 2}, {"done", 0}} {
		if err := f.svc.Worker(nil, nil).Dispatch(t.Context()); err != nil {
			t.Fatal(err)
		}
		check(step.state, step.chunks)
	}
	if n := f.count(`SELECT count(*) FROM product_usage_days WHERE account_id=$1`, u.ID); n != 0 {
		t.Fatal("a usage counter written during the deletion is still there")
	}
	// The same change is refused outside a deletion.
	if _, err := f.store.SQL().ExecContext(t.Context(), `UPDATE audit_chunks SET events=events`); err == nil {
		t.Fatal("a chunk was changed")
	}
}

// A machine a team owns goes on when who added it deletes their account: its environment is what routes it, its peer
// identity what reaches it, its ENV key what opens the team's ENV. The person's own machine loses all of them.
func TestAccountDeletionKeepsTheTeamsMachineRunning(t *testing.T) {
	f := newFixture(t)
	u, owner := f.user("erase_adder"), f.user("erase_team_owner")
	team := f.seedTeam(owner, "Machine team", u.ID)
	owned, own := f.id("owned"), f.id("own")
	for _, id := range []string{owned, own} {
		f.exec(`INSERT INTO control_environments(id,workspace_id,owner_user_id) VALUES($1,'workspace_'||$1,$2)`, id, u.ID)
	}
	f.exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,owner_team_id) VALUES($1,$2,$1,'team-machine','linux','amd64','/workspace','online','occupied',true,1,$3)`, owned, u.ID, team)
	f.exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$1,'own-machine','linux','amd64','/workspace','online','occupied',true,1)`, own, u.ID)
	for _, id := range []string{owned, own} {
		fingerprint, operation := digest("quic_"+id), "operation_"+id
		f.exec(`INSERT INTO peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,signer_public_key,issued_at,expires_at,key_id)
			VALUES($1,$2,$3,'machine',1,1,decode(repeat('00',200),'hex'),$4,$5,now(),now()+interval '1 day','key')`, fingerprint, u.ID, id, digest("qpk_"+id), digest("signer_"+id))
		f.exec(`INSERT INTO peer_network_identities(user_id,endpoint_id,role,machine_id,endpoint_generation,machine_generation,key_generation,wireguard_public_key,quic_certificate_fingerprint,virtual_address,created_at,updated_at)
			VALUES($1,$2,'machine',$2,1,1,1,$3,$4,$5::inet,now(),now())`, u.ID, id, digest("wg_"+id), fingerprint, f.virtualAddress())
		f.exec(`INSERT INTO peer_endpoint_certificate_operations(operation_id,user_id,request_hash,certificate_fingerprint,created_at) VALUES($1,$2,$3,$3,now())`, operation, u.ID, fingerprint)
		f.exec(`INSERT INTO peer_network_registration_operations(operation_id,user_id,endpoint_id,request_hash,key_generation,created_at) VALUES($1,$2,$3,$4,1,now())`, operation, u.ID, id, fingerprint)
		f.exec(`INSERT INTO environment_vault_hosts(machine_id,account_id,installation_generation,host_key_generation,host_public) VALUES($1,$2,1,1,$3)`, id, u.ID, hybridkemtest.Public(3))
	}
	if err := f.svc.Delete(t.Context(), u, time.Now(), u.PrimaryEmail); err != nil {
		t.Fatal(err)
	}
	for what, query := range map[string]string{
		"environment":           `SELECT count(*) FROM control_environments WHERE id=$1 AND desired_state='active' AND revoked_at IS NULL`,
		"machine":               `SELECT count(*) FROM live_user_machines WHERE id=$1`,
		"certificate":           `SELECT count(*) FROM peer_endpoint_certificates WHERE endpoint_id=$1 AND revoked_at IS NULL`,
		"peer identity":         `SELECT count(*) FROM peer_network_identities WHERE machine_id=$1 AND revoked_at IS NULL`,
		"certificate operation": `SELECT count(*) FROM peer_endpoint_certificate_operations WHERE operation_id='operation_'||$1`,
		"registration":          `SELECT count(*) FROM peer_network_registration_operations WHERE endpoint_id=$1`,
		"ENV key":               `SELECT count(*) FROM environment_vault_hosts WHERE machine_id=$1`,
	} {
		if n := f.count(query, owned); n != 1 {
			t.Errorf("the team's machine lost its %s", what)
		}
		if n := f.count(query, own); n != 0 {
			t.Errorf("the person's own machine kept its %s", what)
		}
	}
}

// What hangs on a tunnel or a browser port goes with the person only on their own machines: on the one they added to a team it
// is the team's.
func TestAccountDeletionKeepsTheTeamsTunnelsServed(t *testing.T) {
	f := newFixture(t)
	u, owner := f.user("erase_tunnel_adder"), f.user("erase_tunnel_owner")
	team := f.seedTeam(owner, "Tunnel team", u.ID)
	kept, gone := f.id("kept"), f.id("gone")
	for id, of := range map[string]any{kept: team, gone: nil} {
		host := "h" + hex.EncodeToString(digest(id))[:20] + ".example.test"
		f.exec(`INSERT INTO control_environments(id,workspace_id,owner_user_id) VALUES($1,'workspace_'||$1,$2)`, id, u.ID)
		f.exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,owner_team_id) VALUES($1,$2,$1,'m'||left(md5($1),8),'linux','amd64','/workspace','online','occupied',true,1,$3)`, id, u.ID, of)
		f.exec(`INSERT INTO tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,owner_team_id) VALUES($1,$2,$1,$3,'https://'||$4,$1,$2,$5)`, id, u.ID, "endpoint_"+uuidFor(id), host, of)
		f.exec(`INSERT INTO tunnel_routes(id,tunnel_id,name,protocol,match_type,origin_scheme,origin_address,created_by_actor_id,updated_by_actor_id) VALUES('rte_'||$1::text,$1,'web','http','catch_all','http','127.0.0.1:3000',$2,$2)`, id, u.ID)
		f.exec(`INSERT INTO workspace_domains(id,account_id,owner_team_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES('wsd_'||md5($1),$2,$4,'app-'||$3::text,'x','verified',$2)`, id, u.ID, host, of)
		f.exec(`INSERT INTO tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_state,workspace_domain_id) VALUES('dom_'||$1::text,$2,$1,'rte_'||$1::text,'app-'||$3::text,'exact','x','t','issuing','wsd_'||md5($1))`, id, u.ID, host)
		f.exec(`INSERT INTO tunnel_log_entries(id,account_id,tunnel_id,level,component,code,message,metadata,correlation_id) VALUES('log_'||$1::text,$2,$1,'info','edge','test','test','{}','c')`, id, u.ID)
		f.exec(`INSERT INTO browser_viewer_policies(resource_kind,resource_id,owner_account_id,audience,allowed_emails,generation,updated_by_account) VALUES('tunnel',$1,$2,'specific_emails','{guest@partner.test}',1,$3)`, id, u.ID, owner.ID)
		f.exec(`INSERT INTO lazy_access_policies(id,hostname,account_id,environment_id,machine_id,installation_generation,generation,target_scheme,target_address,access_mode,ownership_mode,expires_at) VALUES('lz_'||$1::text,'lazy-'||$3::text,$2,$1,$1,1,1,'http','127.0.0.1:4000','private','persistent_port',now()+interval '1 hour')`, id, u.ID, host)
		f.exec(`INSERT INTO lazy_activations(policy_id,policy_generation,boot_id,activation_id,owner_session_id,deadline,state,cooldown_until) VALUES('lz_'||$1::text,1,'boot_0123456789abcdef','act_'||$1::text,'session_01234567-89ab-4cde-8fab-0123456789ab',now()+interval '1 minute','running',now())`, id)
		f.exec(`INSERT INTO lazy_runtime_owners(machine_id,account_id,installation_generation,boot_id,started_at,expires_at) VALUES($1,$2,1,'boot_0123456789abcdef',now(),now()+interval '1 minute')`, id, u.ID)
	}
	if err := f.svc.Delete(t.Context(), u, time.Now(), u.PrimaryEmail); err != nil {
		t.Fatal(err)
	}
	for what, query := range map[string]string{
		"tunnel":          `SELECT count(*) FROM tunnels WHERE id=$1 AND deleted_at IS NULL`,
		"domain":          `SELECT count(*) FROM tunnel_domains WHERE tunnel_id=$1 AND deleted_at IS NULL`,
		"log":             `SELECT count(*) FROM tunnel_log_entries WHERE tunnel_id=$1`,
		"list of viewers": `SELECT count(*) FROM browser_viewer_policies WHERE resource_id=$1`,
		"browser port":    `SELECT count(*) FROM lazy_access_policies WHERE machine_id=$1 AND deleted_at IS NULL`,
		"opened port":     `SELECT count(*) FROM lazy_activations WHERE policy_id='lz_'||$1::text`,
		"port owner":      `SELECT count(*) FROM lazy_runtime_owners WHERE machine_id=$1`,
	} {
		if n := f.count(query, kept); n != 1 {
			t.Errorf("the team's %s went with the person who added the machine", what)
		}
		if n := f.count(query, gone); n != 0 {
			t.Errorf("the person's own %s stayed", what)
		}
	}
}
