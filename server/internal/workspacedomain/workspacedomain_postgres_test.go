package workspacedomain

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/certrenewal"
)

func openTestDB(t *testing.T) *db.DB {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run workspace domain PostgreSQL tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(context.Background(), database); err != nil {
		t.Fatal(err)
	}
	return database
}

// runPass is one pass of the domain checks, then of the certificates.
func runPass(ctx context.Context, w *Worker) error {
	return errors.Join(w.CheckDNS(ctx, 500), w.IssueCertificates(ctx, 500))
}

// A name server that never answers holds up neither another domain's check nor a certificate, and all lookups of its domain share
// one time limit. Looking at the domain does not have it checked sooner.
func TestADeadNameServerHoldsUpOnlyItsOwnDomainOnPostgres(t *testing.T) {
	ctx, database := t.Context(), openTestDB(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, dead, live := "usr_dead_"+suffix, "dead-"+suffix+".example.com", "live-"+suffix+".example.com"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(context.Background(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, owner)
	t.Cleanup(func() { exec(`DELETE FROM paperboat.workspace_domains WHERE account_id=$1`, owner) })
	id := testutil.VerifiedWorkspaceDomain(t, database.SQL(), owner, "", dead)
	testutil.VerifiedWorkspaceDomain(t, database.SQL(), owner, "", live)
	exec(`UPDATE paperboat.workspace_domains SET dns_last_checked_at=NULL,certificate_retry_at=NULL,certificate_expires_at=NULL,dns_next_check_at=CASE WHEN hostname=$2 THEN now()-interval '2 days' ELSE now()-interval '1 day' END WHERE account_id=$1`, owner, dead)

	asked := make(chan time.Time, 64)
	issuer := &fakeIssuer{}
	worker, err := NewWorker(database, Config{ChallengeZone: "challenges.example.test", RoutingBase: "tunnels.example.test"}, WorkerConfig{
		Issuer: issuer, Keys: tunnelcert.ReferenceKeySource{Keys: map[string][]byte{"master/test": make([]byte, 32)}}, MasterKeyReference: "master/test", OwnerID: "wsd-dead",
		Lookup: func(ctx context.Context, name string, _ uint16) ([]string, error) {
			if !strings.HasSuffix(name, dead) {
				return nil, nil
			}
			deadline, _ := ctx.Deadline()
			asked <- deadline
			<-ctx.Done()
			return nil, ctx.Err()
		}})
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- worker.CheckDNS(ctx, 500) }()
	limit := <-asked
	if left := time.Until(limit); left > checkTimeout {
		t.Fatalf("a check of a dead domain has %s", left)
	}
	checked := func(host string) (done bool) {
		t.Helper()
		if err := database.SQL().QueryRowContext(ctx, `SELECT dns_last_checked_at IS NOT NULL FROM paperboat.workspace_domains WHERE hostname=$1`, host).Scan(&done); err != nil {
			t.Fatal(err)
		}
		return done
	}
	for !checked(live) {
		if time.Now().After(limit) {
			t.Fatal("the dead name server held up another domain's check")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if checked(dead) {
		t.Fatal("the dead domain's check is over already")
	}
	exec(`UPDATE paperboat.workspace_domains SET ownership_state='verified' WHERE hostname=$1`, live)
	if err := worker.IssueCertificates(ctx, 500); err != nil || !slices.Contains(issuer.names, live) {
		t.Fatalf("certificates during the check: %v, %v", issuer.names, err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	for len(asked) > 0 {
		if next := <-asked; !next.Equal(limit) {
			t.Fatalf("a later lookup of the domain ends at %s, the first at %s", next, limit)
		}
	}
	var soon bool
	exec(`UPDATE paperboat.workspace_domains SET dns_next_check_at=now()+interval '1 hour' WHERE id=$1`, id)
	if err := database.Queries().WatchWorkspaceDomains(ctx, dbsqlc.WatchWorkspaceDomainsParams{Ids: []string{id}, Now: time.Now(), RetrySeconds: 30}); err != nil {
		t.Fatal(err)
	}
	if err := database.SQL().QueryRowContext(ctx, `SELECT dns_next_check_at<now()+interval '30 minutes' FROM paperboat.workspace_domains WHERE hostname=$1`, dead).Scan(&soon); err != nil || soon {
		t.Fatalf("looking at a domain with a dead name server has it checked sooner: %v, %v", soon, err)
	}
}

// The whole user path on PostgreSQL: add, DNS records, verification by the _acme-challenge CNAME, use by a
// tunnel hostname, removal refused while used, team roles, and takeover of an unverified claim.
func TestWorkspaceDomainLifecycleOnPostgres(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, member, stranger := "usr_wsd_owner_"+suffix, "usr_wsd_member_"+suffix, "usr_wsd_stranger_"+suffix
	team := "wsd-team-" + suffix[len(suffix)-8:]
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, account := range []string{owner, member, stranger} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, account)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'member',true)`, team, owner, member)

	cfg := Config{ChallengeZone: "challenges.example.test", RoutingBase: "tunnels.example.test"}
	service := New(database, cfg)
	personal := workspace.WithContext(ctx, workspace.Scope{ID: "personal"})
	teamCtx := workspace.WithContext(ctx, workspace.Scope{ID: team, TeamID: team})
	hostname := "dev-" + suffix + ".example.com"

	for _, bad := range []string{"*.example.com", "com", "co.uk", "10.0.0.1", "a..example.com", "tunnels.example.test", "x.challenges.example.test",
		"eu.tunnels.example.test", "x.eu.tunnels.example.test", "own-garage-1a2b3c4d.tunnels.example.test"} { // a region's name and everything under it
		if _, err := service.Add(personal, owner, owner, bad, PurposeTunnels); !errors.Is(err, ErrInvalidHostname) && !errors.Is(err, ErrReserved) {
			t.Fatalf("Add(%q) = %v, want invalid or reserved", bad, err)
		}
	}
	view, err := service.Add(personal, owner, owner, "  HTTPS://"+strings.ToUpper(hostname)+". ", PurposeTunnels)
	if err != nil {
		t.Fatal(err)
	}
	challenge, _ := tunnelcert.WorkspaceChallengeTarget("account:"+owner, hostname, cfg.ChallengeZone)
	var name string
	if err := database.SQL().QueryRowContext(ctx, `SELECT paperboat.own_workspace_label_v1('account',$1)`, owner).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if view.Hostname != hostname || view.State != "pending_dns" || len(view.Records) != 3 ||
		!reflect.DeepEqual(view.Records[0], Record{Name: "_acme-challenge." + hostname, Type: "CNAME", Value: challenge, Purpose: "verification", Required: true,
			Status: RecordPending, ObservedValues: []string{}}) || view.DNSHealth != HealthChecking || view.Records[2].Status != RecordNotChecked ||
		view.Records[1].Name != "*."+hostname || view.Records[1].Value != name+"."+cfg.RoutingBase || view.Records[1].Type != "CNAME" {
		t.Fatalf("added view = %+v", view)
	}
	if again, err := service.Add(personal, owner, owner, hostname, PurposeTunnels); err != nil || again.ID != view.ID {
		t.Fatalf("adding it again = %+v %v, want the same domain", again, err)
	}

	// Another workspace may take over a claim nobody verified, and the owner takes it back: same target.
	if taken, err := service.Add(personal, stranger, stranger, hostname, PurposeTunnels); err != nil || taken.ID == view.ID {
		t.Fatalf("takeover of an unverified claim = %+v %v", taken, err)
	}
	if view, err = service.Add(personal, owner, owner, hostname, PurposeTunnels); err != nil || view.Records[0].Value != challenge {
		t.Fatalf("owner re-add = %+v %v", view, err)
	}

	// DNS: missing, wrong, then the exact CNAME verifies.
	answers := map[string]string{}
	worker, err := NewWorker(database, cfg, WorkerConfig{Lookup: func(_ context.Context, name string, qtype uint16) ([]string, error) {
		if qtype != dns.TypeCNAME || strings.HasPrefix(name, "_pb-probe-") {
			return []string{"192.0.2.99"}, errors.New("routing lookups never decide ownership")
		}
		if a := answers[name]; a != "" && qtype == dns.TypeCNAME {
			return []string{a}, nil
		}
		return nil, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	check := func(want string) View {
		t.Helper()
		if _, err := service.Check(personal, owner, view.ID); err != nil {
			t.Fatal(err)
		}
		if err := runPass(ctx, worker); err != nil {
			t.Fatal(err)
		}
		got, err := service.Get(personal, owner, view.ID)
		if err != nil || got.State != want {
			t.Fatalf("state = %+v %v, want %s", got, err, want)
		}
		return got
	}
	if got := check("pending_dns"); got.DNSFailure == nil || got.DNSFailure.Code != "dns_not_found" {
		t.Fatalf("missing record failure = %+v", got.DNSFailure)
	}
	answers["_acme-challenge."+hostname] = "elsewhere.example.net"
	if got := check("pending_dns"); got.DNSFailure == nil || got.DNSFailure.Code != "wrong_record" {
		t.Fatalf("wrong record failure = %+v", got.DNSFailure)
	}
	answers["_acme-challenge."+hostname] = challenge
	if got := check("verified"); got.DNSFailure != nil || got.VerifiedAt == nil {
		t.Fatalf("verified view = %+v", got)
	} else if got.Records[0].Status != RecordVerified {
		t.Fatalf("verification record status = %q", got.Records[0].Status)
	}
	if _, err := service.Add(personal, stranger, stranger, hostname, PurposeTunnels); !errors.Is(err, ErrConflict) {
		t.Fatalf("claiming a verified domain = %v, want ErrConflict", err)
	}
	if _, err := worker.WorkspaceCertificate(ctx, owner, view.ID); !errors.Is(err, tunnelcert.ErrWorkspaceCertificatePending) {
		t.Fatalf("certificate before issuance = %v", err)
	}
	issuer := &fakeIssuer{}
	worker.wc.Issuer, worker.wc.Keys, worker.wc.MasterKeyReference, worker.wc.OwnerID = issuer, tunnelcert.ReferenceKeySource{Keys: map[string][]byte{"master/test": make([]byte, 32)}}, "master/test", "wsd-test"
	setState := func(state string) {
		t.Helper()
		if _, err := database.Pool().Exec(ctx, `UPDATE paperboat.workspace_domains SET ownership_state=$2 WHERE id=$1`, view.ID, state); err != nil {
			t.Fatal(err)
		}
	}
	stale := dbsqlc.WorkspaceDomain{ID: view.ID, AccountID: sql.NullString{String: owner, Valid: true}, Hostname: hostname, OwnershipState: "verified"} // as the due list read it
	// Lapsed before the order starts: no order at all.
	setState("pending")
	if err := worker.issue(ctx, stale); !errors.Is(err, ErrNotVerified) || len(issuer.names) != 0 {
		t.Fatalf("order on a lapsed domain = %v (%d names)", err, len(issuer.names))
	}
	// Lapsed while the order runs: the certificate is not stored.
	setState("verified")
	issuer.onOrder = func() { setState("failed") }
	if err := worker.issue(ctx, stale); !errors.Is(err, ErrNotVerified) {
		t.Fatalf("finalize on a lapsed domain = %v", err)
	}
	// Through Run too: lost authority is not an issuer failure, so no backoff delays the next order.
	setState("verified")
	if err := runPass(ctx, worker); err != nil {
		t.Fatal(err)
	}
	var stored, backoff bool
	if err := database.Pool().QueryRow(ctx, `SELECT certificate_ciphertext IS NOT NULL OR certificate_state='ready', certificate_retry_at IS NOT NULL OR certificate_failure_code IS NOT NULL FROM paperboat.workspace_domains WHERE id=$1`, view.ID).Scan(&stored, &backoff); err != nil || stored || backoff {
		t.Fatalf("after a mid-order lapse: stored %v backoff %v %v", stored, backoff, err)
	}
	issuer.onOrder, issuer.names = nil, nil
	setState("verified")
	// Issuance: one order for the domain and its wildcard, sealed, then served to hostnames under it.
	if err := runPass(ctx, worker); err != nil {
		t.Fatal(err)
	}
	if got, _ := service.Get(personal, owner, view.ID); got.Certificate.State != "ready" || got.Certificate.ExpiresAt == nil ||
		len(issuer.names) != 2 || issuer.names[0] != "*."+hostname || issuer.names[1] != hostname || issuer.domain.TargetKind != tunnelcert.TargetWorkspaceDomain {
		t.Fatalf("certificate = %+v (%+v), order %v %+v", got.Certificate, got.Certificate.Failure, issuer.names, issuer.domain)
	}
	bundle, err := worker.WorkspaceCertificate(ctx, owner, view.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bundle.Validate("app."+hostname, time.Now(), 0); err != nil {
		t.Fatalf("served certificate does not cover a hostname under the domain: %v", err)
	}
	if err := runPass(ctx, worker); err != nil || len(issuer.names) != 2 {
		t.Fatalf("a fresh certificate was ordered again: %v (%d names)", err, len(issuer.names))
	}

	// Renewal: once when due, naming the replaced certificate to the CA; the next pass orders nothing.
	issued, err := certrenewal.Leaf(bundle.CertificatePEM)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		at     time.Time
		orders int
	}{{certrenewal.Fallback(issued).Add(-time.Minute), 1}, {certrenewal.Fallback(issued).Add(time.Minute), 2}, {certrenewal.Fallback(issued).Add(2 * time.Minute), 2}} {
		worker.now = func() time.Time { return step.at.UTC() }
		issuer.notBefore = step.at
		if err := runPass(ctx, worker); err != nil || len(issuer.names) != 2*step.orders {
			t.Fatalf("at %s: %v, %d names ordered, want %d orders", step.at, err, len(issuer.names), step.orders)
		}
	}
	if issuer.domain.Replaces == nil || !issuer.domain.Replaces.Equal(issued) {
		t.Fatal("the renewal did not name the certificate it replaces")
	}
	var planned, checked time.Time
	if err := database.Pool().QueryRow(ctx, `SELECT certificate_renewal_at, certificate_renewal_check_at FROM paperboat.workspace_domains WHERE id=$1`, view.ID).Scan(&planned, &checked); err != nil || !planned.After(worker.now()) || !checked.After(worker.now()) {
		t.Fatalf("renewed certificate's plan = %s, check %s, %v", planned, checked, err)
	}

	// A renewal that fails close to the end is mailed by the pass itself.
	var expires time.Time
	if err := database.Pool().QueryRow(ctx, `SELECT certificate_expires_at FROM paperboat.workspace_domains WHERE id=$1`, view.ID).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE paperboat.users SET email_verified=true WHERE id=$1`, owner)
	t.Cleanup(mailtest.On(t, database))
	ordered := issuer.names
	worker.wc.Mail, issuer.err = testMail, errors.New("order refused")
	worker.now = func() time.Time { return expires.Add(-13 * 24 * time.Hour).UTC() }
	if err := runPass(ctx, worker); err != nil {
		t.Fatal(err)
	}
	var mails int
	if err := database.Pool().QueryRow(ctx, `SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE 'domain-certificate-ending:'||$1||':%'`, view.ID).Scan(&mails); err != nil || mails != 1 {
		t.Fatalf("mails after a failed renewal = %d %v, want 1", mails, err)
	}
	issuer.err, issuer.names = nil, ordered
	exec(`UPDATE paperboat.workspace_domains SET certificate_failure_code=NULL, certificate_attempts=0, certificate_retry_at=NULL WHERE id=$1`, view.ID)
	worker.now = func() time.Time { return time.Now().UTC() }

	// Covering: the domain, one label under it and its wildcard; nothing deeper but a wildcard, nothing of another workspace.
	err = database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		for host, want := range map[string]error{hostname: nil, "app." + hostname: nil, "*." + hostname: nil, "a.b." + hostname: ErrNotCovered} {
			if _, err := Covering(ctx, tx, owner, teamArg(workspace.Scope{}), host); !errors.Is(err, want) {
				return fmt.Errorf("Covering(%q) = %v, want %v", host, err, want)
			}
		}
		if _, err := Covering(ctx, tx, stranger, teamArg(workspace.Scope{}), "app."+hostname); !errors.Is(err, ErrNotCovered) {
			return fmt.Errorf("another account covered = %v", err)
		}
		// A deeper wildcard makes its base a domain of the same workspace, which waits for its own records; the verified domain
		// still answers for that name itself, and nobody else gets a deeper wildcard here.
		deep, err := Covering(ctx, tx, owner, teamArg(workspace.Scope{}), "*.b.a."+hostname)
		if err != nil || deep.Hostname != "b.a."+hostname || deep.OwnershipState == "verified" {
			return fmt.Errorf("a deeper wildcard is covered by %q (%s), %w", deep.Hostname, deep.OwnershipState, err)
		}
		if again, err := Covering(ctx, tx, owner, teamArg(workspace.Scope{}), "app.b.a."+hostname); err != nil || again.ID != deep.ID {
			return fmt.Errorf("a name under the deeper domain is covered by %q, %w", again.Hostname, err)
		}
		if first, err := Covering(ctx, tx, owner, teamArg(workspace.Scope{}), "*.a."+hostname); err != nil || first.Hostname != "a."+hostname {
			return fmt.Errorf("the wildcard between is covered by %q, %w", first.Hostname, err)
		}
		if itself, err := Covering(ctx, tx, owner, teamArg(workspace.Scope{}), "a."+hostname); err != nil || itself.Hostname != hostname {
			return fmt.Errorf("the name itself is covered by %q, %w", itself.Hostname, err)
		}
		if _, err := Covering(ctx, tx, stranger, teamArg(workspace.Scope{}), "*.a."+hostname); !errors.Is(err, ErrNotCovered) {
			return fmt.Errorf("another account's deeper wildcard = %v", err)
		}
		// One label under it that another workspace verified as its own domain is that workspace's.
		child := "app." + hostname
		if _, err := tx.Exec(ctx, `INSERT INTO paperboat.workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, "wsd_child"+suffix, stranger, child); err != nil {
			return err
		}
		if _, err := Covering(ctx, tx, owner, teamArg(workspace.Scope{}), child); !errors.Is(err, ErrNotCovered) {
			return fmt.Errorf("another workspace's own domain covered by its parent = %v", err)
		}
		if _, err := Covering(ctx, tx, stranger, teamArg(workspace.Scope{}), child); err != nil {
			return fmt.Errorf("the child's own workspace = %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM paperboat.workspace_domains WHERE id=$1`, "wsd_child"+suffix); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// A deeper wildcard is refused in a domain of the installation's, as Add refuses it.
	exec(`INSERT INTO paperboat.workspace_domains(id,hostname,purpose,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,'private','installation','pending',$3)`, "wsd_inst"+suffix, "inst."+hostname, owner)
	cover := func(host string, then func()) error {
		return database.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			_, err := Covering(ctx, tx, owner, teamArg(workspace.Scope{}), host)
			then()
			return err
		})
	}
	if err := cover("*.x.inst."+hostname, func() {}); !errors.Is(err, ErrNotCovered) {
		t.Fatalf("a deeper wildcard in the installation's domain = %v", err)
	}
	// Two at once: the second waits for the first and uses the domain it added.
	second := make(chan error, 1)
	if err := cover("*.c.d."+hostname, func() {
		go func() { second <- cover("*.c.d."+hostname, func() {}) }()
		time.Sleep(300 * time.Millisecond)
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatalf("the same deeper wildcard at the same moment = %v", err)
	}
	exec(`DELETE FROM paperboat.workspace_domains WHERE hostname LIKE '%.'||$1`, hostname)

	// In use: removal is refused and names the use.
	tunnel := "tun_wsd_" + suffix
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$1,'linux','amd64','/w','offline','released')`, "mch_wsd_"+suffix, owner)
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,'web',$3,$4,$5,$2)`, tunnel, owner, testutil.EndpointID(tunnel), "https://"+testutil.EndpointLabel(testutil.EndpointID(tunnel))+".example.test", "mch_wsd_"+suffix)
	exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,created_by_actor_id,updated_by_actor_id) VALUES($1,$2,'web','http','managed','m.example.test','http','127.0.0.1:3000',$3,$3)`, "rte_wsd_"+suffix, tunnel, owner)
	exec(`INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,workspace_domain_id,certificate_state) VALUES($1,$2,$3,$4,$5,'exact','x','t',$6,'issuing')`,
		"dom_wsd_"+suffix, owner, tunnel, "rte_wsd_"+suffix, "app."+hostname, view.ID)
	testutil.ServeTunnelRoute(t, database.SQL(), owner, "mch_wsd_"+suffix, tunnel, "rte_wsd_"+suffix) // a new domain is due only once its route is served
	var inUse *InUseError
	if err := service.Remove(personal, owner, view.ID); !errors.As(err, &inUse) || len(inUse.Uses) != 1 || inUse.Uses[0].Name != "web" || inUse.Uses[0].Hostname != "app."+hostname {
		t.Fatalf("removing a used domain = %v %+v", err, inUse)
	}
	if listed, _, err := service.List(personal, owner, 200, 0); err != nil || len(listed) != 1 || len(listed[0].UsedBy) != 1 {
		t.Fatalf("list = %+v %v", listed, err)
	}

	// The binding is served (here: due for its certificate) only while its workspace domain is verified.
	binding := "dom_wsd_" + suffix
	served := func() bool {
		t.Helper()
		due, err := database.Queries().ListDueTunnelCertificateDomainsV1(ctx, dbsqlc.ListDueTunnelCertificateDomainsV1Params{
			Now: time.Now(), RowLimit: 100000})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range due {
			if d.ID == binding {
				return true
			}
		}
		return false
	}
	if !served() {
		t.Fatal("binding under a verified domain is not served")
	}
	generation := func() (g int64) {
		t.Helper()
		if err := database.Pool().QueryRow(ctx, `SELECT generation FROM paperboat.tunnel_domains WHERE id=$1`, binding).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	before := generation()
	exec(`UPDATE paperboat.workspace_domains SET ownership_state='pending' WHERE id=$1`, view.ID)
	if generation() <= before { // certificate staging/activation fence on it
		t.Fatal("binding generation did not move when its workspace domain lapsed")
	}
	if served() {
		t.Fatal("binding still served after its workspace domain lapsed")
	}
	exec(`UPDATE paperboat.workspace_domains SET ownership_state='verified' WHERE id=$1`, view.ID)
	if !served() {
		t.Fatal("binding not served again after its workspace domain re-verified")
	}

	// Lapsed, then taken over by another account: the old binding is withdrawn, not orphaned.
	exec(`UPDATE paperboat.workspace_domains SET ownership_state='failed' WHERE id=$1`, view.ID)
	if taken, err := service.Add(personal, stranger, stranger, hostname, PurposeTunnels); err != nil || taken.ID == view.ID {
		t.Fatalf("takeover of a lapsed domain = %+v %v", taken, err)
	}
	var deleted bool
	if err := database.Pool().QueryRow(ctx, `SELECT deleted_at IS NOT NULL FROM paperboat.tunnel_domains WHERE id=$1`, binding).Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	if !deleted || served() {
		t.Fatalf("old binding after takeover: deleted %v served %v", deleted, served())
	}
	if _, err := service.Get(personal, owner, view.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("taken-over domain = %v", err)
	}

	// Teams: members see team domains, only owners and admins add or remove them.
	teamHost := "team-" + suffix + ".example.com"
	if _, err := service.Add(teamCtx, member, member, teamHost, PurposeTunnels); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member add = %v, want ErrForbidden", err)
	}
	added, err := service.Add(teamCtx, owner, owner, teamHost, PurposeTunnels)
	if err != nil || added.Workspace != team {
		t.Fatalf("owner add = %+v %v", added, err)
	}
	if listed, _, err := service.List(teamCtx, member, 200, 0); err != nil || len(listed) != 1 {
		t.Fatalf("member list = %+v %v", listed, err)
	}
	if listed, _, err := service.List(personal, member, 200, 0); err != nil || len(listed) != 0 {
		t.Fatalf("member personal list shows team domains = %+v %v", listed, err)
	}
	if err := service.Remove(teamCtx, member, added.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member remove = %v, want ErrForbidden", err)
	}
	exec(`UPDATE paperboat.team_members SET role='admin' WHERE team_id=$1 AND account_id=$2`, team, member)
	if err := service.Remove(teamCtx, member, added.ID); err != nil {
		t.Fatalf("admin remove = %v", err)
	}
	if _, _, err := service.List(teamCtx, stranger, 200, 0); err == nil {
		t.Fatal("a non-member listed team domains")
	}
}

// Adding and removing a domain is in the log of the workspace that has it, once, with who did it and the hostname.
func TestDomainAddAndRemoveAreAuditedOnPostgres(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, stranger, team := "usr_wsa_owner_"+suffix, "usr_wsa_stranger_"+suffix, "wsa-team-"+suffix[len(suffix)-8:]
	for _, account := range []string{owner, stranger} {
		if _, err := database.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, account); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.SQL().ExecContext(ctx, `INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := database.SQL().ExecContext(ctx, `INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, owner); err != nil {
		t.Fatal(err)
	}
	service := New(database, Config{ChallengeZone: "challenges.example.test", RoutingBase: "tunnels.example.test"})
	personal := workspace.WithContext(ctx, workspace.Scope{ID: "personal"})
	teamCtx := workspace.WithContext(ctx, workspace.Scope{ID: team, TeamID: team})
	host, teamHost := "audit-"+suffix+".example.com", "audit-team-"+suffix+".example.com"
	add := func(ctx context.Context, account, hostname string) string {
		t.Helper()
		view, err := service.Add(ctx, account, account, hostname, PurposeTunnels)
		if err != nil {
			t.Fatal(err)
		}
		return view.ID
	}
	id := add(teamCtx, owner, teamHost)
	add(teamCtx, owner, teamHost) // it is there already
	if err := service.Remove(teamCtx, owner, id); err != nil {
		t.Fatal(err)
	}
	if err := service.Remove(teamCtx, owner, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removing it again = %v, want ErrNotFound", err)
	}
	add(personal, owner, host)
	add(personal, stranger, host) // nobody verified it, so it changes hands
	rows, err := database.SQL().QueryContext(ctx, `SELECT event_type||' '||activity_workspace_id||' '||coalesce(actor_user_id,'')||' '||(reason IS NOT NULL AND reason<>'')
 FROM paperboat.audit_events WHERE resource_type='workspace_domain' AND activity_target_name IN ($1,$2) ORDER BY created_at,event_type DESC`, host, teamHost)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		got = append(got, line)
	}
	want := []string{
		"domain.added team:" + team + " " + owner + " false", "domain.removed team:" + team + " " + owner + " false",
		"domain.added personal:" + owner + " " + owner + " false",
		"domain.removed personal:" + owner + "  true", "domain.added personal:" + stranger + " " + stranger + " false",
	}
	if err := rows.Err(); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("domain events, %v:\n%s\nwant\n%s", err, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

type fakeIssuer struct {
	domain    tunnelcert.Domain
	names     []string
	onOrder   func() // runs while the order is in flight
	notBefore time.Time
	err       error
}

func (f *fakeIssuer) IssueDNS01Names(_ context.Context, domain tunnelcert.Domain, names []string) (tunnelcert.CertificateBundle, error) {
	f.domain, f.names = domain, append(f.names, names...)
	if f.onOrder != nil {
		f.onOrder()
	}
	if f.err != nil {
		return tunnelcert.CertificateBundle{}, f.err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tunnelcert.CertificateBundle{}, err
	}
	now := time.Now()
	if !f.notBefore.IsZero() {
		now = f.notBefore
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(90 * 24 * time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tunnelcert.CertificateBundle{}, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tunnelcert.CertificateBundle{}, err
	}
	return tunnelcert.CertificateBundle{CertificatePEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw}), PrivateKeyPEM: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})}, nil
}

// A member sees which tunnels use a team domain only for those they can see; the others are counted.
func TestDomainUsesHideWhatTheMemberCannotSee(t *testing.T) {
	ctx, database := context.Background(), openTestDB(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, member, team, machine, tunnel := "udo_"+suffix, "udm_"+suffix, "udt-"+suffix[len(suffix)-8:], "mch_ud_"+suffix, "tun_ud_"+suffix
	host := "dev-" + suffix + ".example.com"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT u,u,u||'@example.test','active' FROM unnest($1::text[]) u`, []string{owner, member})
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, owner, member)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,owner_team_id,environment_id,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$3,$1,'linux','amd64','/w','offline','released')`, machine, owner, team)
	exec(`INSERT INTO paperboat.tunnels(id,account_id,owner_team_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,$3,'secret-tunnel',$4,$5,$6,$2)`, tunnel, owner, team, testutil.EndpointID(tunnel), "https://"+testutil.EndpointLabel(testutil.EndpointID(tunnel))+".example.test", machine)
	exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,created_by_actor_id,updated_by_actor_id) VALUES($1,$2,'web','http','managed','m.example.test','http','127.0.0.1:3000',$3,$3)`, "rte_ud_"+suffix, tunnel, owner)
	service := New(database, Config{ChallengeZone: "challenges.example.test", RoutingBase: "tunnels.example.test"})
	teamCtx := workspace.WithContext(ctx, workspace.Scope{ID: team, TeamID: team})
	domain, err := service.Add(teamCtx, owner, owner, host, PurposeTunnels)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,workspace_domain_id,certificate_state) VALUES($1,$2,$3,$4,$5,'exact','x','t',$6,'issuing')`,
		"dom_ud_"+suffix, owner, tunnel, "rte_ud_"+suffix, "secret-host."+host, domain.ID)
	for account, want := range map[string][2]int{owner: {1, 0}, member: {0, 1}} {
		view, err := service.Get(teamCtx, account, domain.ID)
		if err != nil || len(view.UsedBy) != want[0] || view.UsedByOthers != want[1] {
			t.Errorf("%s sees %+v and %d others (%v), want %v", account, view.UsedBy, view.UsedByOthers, err, want)
		}
	}
}

// The record of a region of the workspace's own edges is listed after the wildcard. While DNS lacks it, reading the domain has it checked
// 30 s after the last check, however often it is read; with the record, and while nobody reads it, the check stays hourly.
func TestReadingADomainThatLacksARegionRecordChecksItSoonOnPostgres(t *testing.T) {
	ctx, database := context.Background(), openTestDB(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, region, server, host := "urr_"+suffix, "rr-"+suffix[len(suffix)-8:], "shi_rr_"+suffix, "rr-"+suffix+".example.com"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, owner)
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,public_ingress_ipv4,public_ingress_verified_at)
 VALUES($1,'default','1.0','epoch','ready',true,now(),$2,$1,ARRAY['edge'],ARRAY['http2'],0,now(),now()+interval '1 hour','192.0.2.1',now())`, server, region)
	exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$1,decode(repeat(md5($1),2),'hex'),decode(repeat(md5($1||'r'),2),'hex'),'\x00',$1,'tunnel','account',$2,$1,true)`, server, owner)
	exec(`INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account',$1,'tunnel','self-hosted-only',ARRAY[$2])`, owner, server)
	t.Cleanup(func() {
		exec(`DELETE FROM paperboat.workspace_domains WHERE account_id=$1`, owner)
		exec(`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`, owner)
		exec(`DELETE FROM paperboat.selfhost_installations WHERE id=$1`, server)
		exec(`DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, server)
	})
	testutil.VerifiedWorkspaceDomain(t, database.SQL(), owner, "", host)
	service := New(database, Config{ChallengeZone: "challenges.example.test", RoutingBase: "tunnels.example.test"})
	personal := workspace.WithContext(ctx, workspace.Scope{ID: "personal"})
	// read lists the domain twice, and says how long after its last check, 10 s ago, the next one is.
	read := func(observed string) (Record, time.Duration) {
		t.Helper()
		exec(`UPDATE paperboat.workspace_domains SET dns_last_checked_at=now()-interval '10 seconds',dns_next_check_at=now()+interval '1 hour',observed_records=$2::jsonb WHERE hostname=$1`, host, observed)
		var views []View
		var err error
		for range 2 {
			if views, _, err = service.List(personal, owner, 200, 0); err != nil || len(views) != 1 {
				t.Fatalf("list = %+v, %v", views, err)
			}
		}
		var seconds float64
		if err := database.SQL().QueryRowContext(ctx, `SELECT extract(epoch FROM dns_next_check_at-dns_last_checked_at)::float8 FROM paperboat.workspace_domains WHERE hostname=$1`, host).Scan(&seconds); err != nil {
			t.Fatal(err)
		}
		for _, r := range views[0].Records {
			if r.Purpose == regionRouting {
				return r, time.Duration(seconds * float64(time.Second)).Round(time.Second)
			}
		}
		t.Fatalf("no region record in %+v", views[0].Records)
		return Record{}, 0
	}
	wildcard := `"*.` + host + ` A 192.0.2.1"`
	record, next := read(`[` + wildcard + `,"` + region + `.` + host + ` CNAME (none)"]`)
	if record.Name != region+"."+host || record.Type != "CNAME" || !strings.HasPrefix(record.Value, "own-"+region+"-") || !strings.HasSuffix(record.Value, ".tunnels.example.test") || record.Required || record.Status != RecordMissing || next != dnsRetryMin {
		t.Fatalf("a missing region record = %+v, next check after %s", record, next)
	}
	if record, next = read(`[` + wildcard + `,"` + region + `.` + host + ` CNAME ` + record.Value + `"]`); record.Status != RecordVerified || next < time.Hour {
		t.Fatalf("with the record = %+v, next check after %s", record, next)
	}
}
