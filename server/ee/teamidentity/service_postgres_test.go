package teamidentity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

type fakeWorkOS struct {
	mu    sync.Mutex
	state OrganizationState
	orgs  int
	org   string // teams.workos_organization_id is unique across the database: one per test run
	links int    // portal links generated
	// onCreate runs inside CreateOrganization (a change made while the provider call is in flight)
	onCreate func()
}

func (f *fakeWorkOS) CreateOrganization(context.Context, string, string, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.orgs++
	if f.onCreate != nil {
		f.onCreate()
	}
	return f.org, nil
}
func (f *fakeWorkOS) DeleteOrganization(context.Context, string) error { return nil }
func (f *fakeWorkOS) PortalLink(_ context.Context, org, intent, _ string) (string, error) {
	f.mu.Lock()
	f.links++
	f.mu.Unlock()
	return "https://setup.example.test/" + org + "/" + intent, nil
}
func (f *fakeWorkOS) Events(context.Context, string, int) ([]Event, string, error) {
	return nil, "", nil
}
func (f *fakeWorkOS) Organization(context.Context, string) (OrganizationState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state, nil
}

// fakeSeats sells seats, to a team in declined none.
type fakeSeats struct {
	db       *db.DB
	mu       sync.Mutex
	calls    []int
	declined string
}

var errDeclined = errors.New("card declined")

func (f *fakeSeats) EnsureSeats(ctx context.Context, _, team string, quantity int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, quantity)
	if team == f.declined {
		return errDeclined
	}
	_, err := f.db.SQL().ExecContext(ctx, `UPDATE paperboat.billing_workspaces SET quantity=greatest(quantity,$2) WHERE team_id=$1`, team, quantity)
	return err
}

func testStore(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	return store
}

// PLAN F19-02..04 end to end against PostgreSQL with a fake WorkOS; people and groups are in scim_postgres_test.go.
func TestPostgresTeamSSO(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	domain := "acme" + x + ".test"
	owner, alice, dave := "sso_owner_"+x, "sso_alice_"+x, "sso_dave_"+x
	team := "sso-" + x
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,email_verified) VALUES($1,$1,'owner@'||$4,'active',true),($2,$2,'alice@'||$4,'active',true),($3,$3,'dave@'||$4,'active',true)`, owner, alice, dave, domain)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'SSO team')`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, owner, alice)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,addon,period_start,period_end) VALUES('team:'||$1,$1,'active',2,'saml',now()-interval '1 day',now()+interval '30 days')`, team)
	org := "org_" + x
	fake := &fakeWorkOS{org: org}
	seats := &fakeSeats{db: store}
	s := New(store, fake, config.Default().Business, config.Default().Mail.InvitationLifetimeSeconds, "https://console.example.test/team", seats)
	tx := func(fn func(context.Context, *db.Tx) error) error { return store.InTx(ctx, fn) }

	if _, err := s.PortalLink(ctx, dave, team, "sso"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-member portal: %v", err)
	}
	link, err := s.PortalLink(ctx, owner, team, "sso")
	if err != nil || link != "https://setup.example.test/"+org+"/sso" {
		t.Fatalf("portal link=%q err=%v", link, err)
	}
	fake.state = OrganizationState{
		Domains:     []Domain{{Domain: domain, State: "verified"}, {Domain: "other.test", State: "pending"}},
		Connections: []Connection{{ID: "conn_1", Type: "OktaSAML", State: "active"}},
	}
	if err = s.Reconcile(ctx, team); err != nil {
		t.Fatal(err)
	}
	status, err := s.Status(ctx, owner, team)
	if err != nil || len(status.SSO.Domains) != 2 || status.SSO.Kind != "saml" || status.Directory.Enabled {
		t.Fatalf("status=%+v err=%v", status, err)
	}

	// Require SSO: review lists alice (no SSO sign-in), the owner is exempt by definition.
	on := true
	_, err = s.UpdateSSO(ctx, owner, team, SSOSettings{Required: &on})
	var review *ReviewRequired
	if !errors.As(err, &review) || len(review.Members) != 1 || review.Members[0].AccountID != alice {
		t.Fatalf("review err=%v", err)
	}
	if _, err = s.UpdateSSO(ctx, owner, team, SSOSettings{Required: &on, Confirm: review.Digest}); err != nil {
		t.Fatal(err)
	}
	guard := func(account string) error {
		return tx(func(ctx context.Context, tx *db.Tx) error { return teams.SSOGuardTx(ctx, tx, team, account) })
	}
	if err = guard(alice); !errors.Is(err, teams.ErrSSORequired) {
		t.Fatalf("alice without SSO: %v", err)
	}
	if err = guard(owner); err != nil {
		t.Fatalf("owner break-glass: %v", err)
	}
	if err = tx(func(ctx context.Context, tx *db.Tx) error {
		return teams.RecordSSOSignInTx(ctx, tx, org, alice, "alice@"+domain)
	}); err != nil {
		t.Fatal(err)
	}
	if err = guard(alice); err != nil {
		t.Fatalf("alice after SSO: %v", err)
	}
	var bypass int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.audit_events WHERE resource_id=$1 AND event_type='sso.bypassed' AND actor_user_id=$2`, team, owner).Scan(&bypass); err != nil || bypass != 1 {
		t.Fatalf("owner bypass audited %d times err=%v", bypass, err)
	}

	// JIT: dave signs in through the team's SSO and becomes a member.
	jit := true
	if _, err = s.UpdateSSO(ctx, owner, team, SSOSettings{JIT: &jit}); err != nil {
		t.Fatal(err)
	}
	if err = tx(func(ctx context.Context, tx *db.Tx) error {
		return teams.RecordSSOSignInTx(ctx, tx, org, dave, "dave@"+domain)
	}); err != nil {
		t.Fatal(err)
	}
	if err = s.processJIT(ctx); err != nil {
		t.Fatal(err)
	}
	if err = guard(dave); err != nil {
		t.Fatalf("dave after JIT: %v", err)
	}
	var events int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.audit_events WHERE resource_id=$1 AND event_type IN ('member.joined_by_sso','sso.signed_in')`, team).Scan(&events); err != nil || events < 2 {
		t.Fatalf("audit events=%d err=%v", events, err)
	}
}

// The add-on gates SAML only (PLAN F19-02/04): a removed add-on runs to the end of the
// paid period, and an operator's grant counts like the paid add-on.
func TestPostgresAddonGatesSAML(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	owner, team := "addon_owner_"+x, "addon-"+x
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,email_verified) VALUES($1,$1,'owner@addon.test','active',true)`, owner)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,display_name,workos_organization_id) VALUES($1,$2,1,'Addon team','org_'||$1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active',50,now()-interval '1 day',now()+interval '30 days')`, team)
	s := New(store, &fakeWorkOS{}, config.Default().Business, config.Default().Mail.InvitationLifetimeSeconds, "https://console.example.test/team", &fakeSeats{db: store})
	expect := func(step, intent string, want error) {
		t.Helper()
		if _, err := s.PortalLink(ctx, owner, team, intent); !errors.Is(err, want) {
			t.Fatalf("%s: %s link err=%v, want %v", step, intent, err, want)
		}
	}
	expect("no add-on", "sso", ErrNeedsSAMLAddon)
	expect("no add-on", "domain_verification", ErrNeedsSAMLAddon)
	exec(`UPDATE paperboat.billing_workspaces SET addon='saml' WHERE team_id=$1`, team)
	expect("add-on", "sso", nil)
	st, err := s.Status(ctx, owner, team)
	if err != nil || !st.SAMLAddon || !st.Paid {
		t.Fatalf("status = %+v, %v", st, err)
	}
	// Removed in Stripe: the add-on still runs to the end of the paid period, then stops.
	exec(`UPDATE paperboat.billing_workspaces SET addon_until=now()+interval '1 day' WHERE team_id=$1`, team)
	expect("removed, paid period left", "sso", nil)
	exec(`UPDATE paperboat.billing_workspaces SET addon_until=now()-interval '1 minute' WHERE team_id=$1`, team)
	expect("removed, period over", "sso", ErrNeedsSAMLAddon)
	exec(`INSERT INTO paperboat.billing_workspace_grants(id,workspace_id,kind,amount,reason,created_by) VALUES('grant_'||$1,'team:'||$1,'saml',1,'test','op')`, team)
	expect("granted", "sso", nil)
	// Without the paid plan it is gone.
	exec(`DELETE FROM paperboat.billing_workspace_grants WHERE workspace_id='team:'||$1`, team)
	exec(`UPDATE paperboat.billing_workspaces SET addon_until=NULL,state='canceled' WHERE team_id=$1`, team)
	expect("plan canceled", "sso", ErrNeedsSAMLAddon)
}

// CreateOrganization can return an existing organization (same external id, see
// TestCreateOrganizationAdoptsExactExternalID). One that another team is linked to, deleted teams
// included, is never linked again: no portal link, the team stays unlinked.
func TestPostgresPortalLinkNeverLinksAnotherTeamsOrganization(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	owner, team, other, deleted := "taken_owner_"+x, "taken-"+x, "holder-"+x, "deleted-"+x
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,email_verified) VALUES($1,$1,'owner@taken.test','active',true)`, owner)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Taken team')`, team, owner)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,display_name,workos_organization_id) VALUES($1,$2,1,'Holder','org_held_'||$3)`, other, owner, x)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,display_name,workos_organization_id,deleted_at) VALUES($1,$2,1,'Deleted','org_gone_'||$3,now())`, deleted, owner, x)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,addon,period_start,period_end) VALUES('team:'||$1,$1,'active',2,'saml',now()-interval '1 day',now()+interval '30 days')`, team)
	linked := func() string {
		t.Helper()
		var org *string
		if err := store.SQL().QueryRowContext(ctx, `SELECT workos_organization_id FROM paperboat.teams WHERE team_id=$1`, team).Scan(&org); err != nil {
			t.Fatal(err)
		}
		if org == nil {
			return ""
		}
		return *org
	}
	for _, held := range []string{"org_held_" + x, "org_gone_" + x} {
		fake := &fakeWorkOS{org: held}
		s := New(store, fake, config.Default().Business, config.Default().Mail.InvitationLifetimeSeconds, "https://console.example.test/team", &fakeSeats{db: store})
		if link, err := s.PortalLink(ctx, owner, team, "sso"); !errors.Is(err, ErrOrganizationTaken) || link != "" || fake.links != 0 {
			t.Fatalf("%s: link=%q links=%d err=%v, want ErrOrganizationTaken", held, link, fake.links, err)
		}
		if got := linked(); got != "" {
			t.Fatalf("%s: team linked to %q", held, got)
		}
	}
	// A team deleted while the organization was being created is not linked and gets no link.
	gone := &fakeWorkOS{org: "org_late_" + x, onCreate: func() { exec(`UPDATE paperboat.teams SET deleted_at=now() WHERE team_id=$1`, team) }}
	s := New(store, gone, config.Default().Business, config.Default().Mail.InvitationLifetimeSeconds, "https://console.example.test/team", &fakeSeats{db: store})
	if link, err := s.PortalLink(ctx, owner, team, "sso"); !errors.Is(err, ErrNotFound) || link != "" || gone.links != 0 || linked() != "" {
		t.Fatalf("deleted meanwhile: link=%q links=%d err=%v linked=%q", link, gone.links, err, linked())
	}
	exec(`UPDATE paperboat.teams SET deleted_at=NULL WHERE team_id=$1`, team)
	// A fresh organization still links and opens the portal.
	fake := &fakeWorkOS{org: "org_fresh_" + x}
	s = New(store, fake, config.Default().Business, config.Default().Mail.InvitationLifetimeSeconds, "https://console.example.test/team", &fakeSeats{db: store})
	if link, err := s.PortalLink(ctx, owner, team, "sso"); err != nil || link == "" || linked() != "org_fresh_"+x {
		t.Fatalf("fresh org: link=%q err=%v linked=%q", link, err, linked())
	}
}
