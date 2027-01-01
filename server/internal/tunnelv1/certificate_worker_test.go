package tunnelv1

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
)

func TestCertificateDomainUsesConfiguredIssuerAndIsDueWhenItsWorkspaceDomainRenewed(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	row := dbsqlc.TunnelDomain{
		ID:                          "dom_01",
		AccountID:                   "acct_01",
		TunnelID:                    "tun_01",
		Hostname:                    "*.example.test",
		OwnershipChallengeReference: "dns-challenge://dom_01",

		CertificateStrategy:  "managed",
		CertificateState:     "ready",
		CertificateExpiresAt: sql.NullTime{Time: now.Add(20 * 24 * time.Hour), Valid: true},
		Generation:           3,
	}
	for name, test := range map[string]struct {
		source sql.NullTime
		due    bool
	}{
		"workspace domain holds the same certificate": {row.CertificateExpiresAt, false},
		"workspace domain renewed":                    {sql.NullTime{Time: now.Add(44 * 24 * time.Hour), Valid: true}, true},
		"workspace domain has no certificate":         {sql.NullTime{}, false},
	} {
		domain, err := certificateDomainWithConfig(row, nil, now, test.source, "acme.example")
		if err != nil || domain.Issuer != "acme.example" || domain.RenewalDue != test.due {
			t.Fatalf("%s: domain = %+v, %v; want due %v", name, domain, err, test.due)
		}
	}
}

func TestCertificateWorkerDeferralRequiresPurePolicyOutcome(t *testing.T) {
	for _, err := range []error{
		tunnelcert.ErrCAABlocked,
		tunnelcert.ErrCertificateNotReady,
		fmt.Errorf("placement pending: %w", tunnelcert.ErrCertificateNotReady),
		fmt.Errorf("certificate challenge: %w", tunnelcert.ErrDNSChallengePending),
	} {
		if !expectedCertificateDeferral(err) {
			t.Fatalf("pure certificate policy deferral was classified as an operational failure: %v", err)
		}
	}
	if expectedCertificateDeferral(errors.Join(tunnelcert.ErrCertificateNotReady, syscall.EIO)) {
		t.Fatal("independent storage failure was hidden by distribution readiness")
	}
	if expectedCertificateDeferral(errors.Join(tunnelcert.ErrCAABlocked, syscall.EIO)) {
		t.Fatal("independent operational cause was hidden by CAA policy state")
	}
}

func TestCertificateDomainDistributionFailureDoesNotRequestRenewal(t *testing.T) {
	now := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	row := dbsqlc.TunnelDomain{ID: "dom_01", AccountID: "acct_01", TunnelID: "tun_01", RouteID: "route_01",
		Hostname: "app.example.test", OwnershipChallengeReference: "dns-challenge://dom_01",
		CertificateStrategy: "managed", CertificateReference: sql.NullString{String: "tcert_existing", Valid: true},
		CertificateExpiresAt: sql.NullTime{Time: now.Add(89 * 24 * time.Hour), Valid: true}, Generation: 76}
	source := row.CertificateExpiresAt
	for _, state := range []string{"ready", "renewing", "failed"} {
		row.CertificateState = state
		domain, err := certificateDomainWithConfig(row, nil, now, source, "letsencrypt")
		if err != nil || domain.RenewalDue {
			t.Fatalf("state %s: due=%v err=%v", state, domain.RenewalDue, err)
		}
	}
	row.CertificateExpiresAt.Time = now.Add(29 * 24 * time.Hour)
	domain, err := certificateDomainWithConfig(row, nil, now, source, "letsencrypt")
	if err != nil || !domain.RenewalDue {
		t.Fatalf("older copy: due=%v err=%v", domain.RenewalDue, err)
	}
	row.CertificateExpiresAt.Valid = false
	domain, err = certificateDomainWithConfig(row, nil, now, source, "letsencrypt")
	if err != nil || !domain.RenewalDue {
		t.Fatalf("missing expiry: due=%v err=%v", domain.RenewalDue, err)
	}
}

type placementPendingIssuer struct{ calls atomic.Int32 }

func (i *placementPendingIssuer) Issue(context.Context, tunnelcert.IssueRequest) (tunnelcert.CertificateBundle, error) {
	i.calls.Add(1)
	return tunnelcert.CertificateBundle{}, tunnelcert.ErrIssuerUnavailable
}

func TestCertificateWorkerSpendsNoOrderOnAnUnservedTemporaryTunnelOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	account, host := f.addAccount(t, "certificate-placement")
	ctx := context.Background()
	lease, domain := testutil.LeasedTunnel{ID: "tun_certificate_placement_" + f.suffix, Account: account, Machine: host}, "dom_certificate_placement_"+f.suffix
	lease.Host = testutil.EndpointLabel(lease.ID) + ".tunnels.example.test"
	lease.Insert(t, f.database.SQL())
	ws := strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := f.database.SQL().ExecContext(ctx, `INSERT INTO paperboat.workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, "wsd_"+ws, account, ws+".example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SQL().ExecContext(ctx, `INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,caa_state,conflict_state,workspace_domain_id) VALUES($1,$2,$3,$4,$5,'exact','dns:placement','edge.example.test','managed','issuing','ready','clear',$6)`, domain, account, lease.ID, lease.Route(), "placement-"+lease.Host, "wsd_"+ws); err != nil {
		t.Fatal(err)
	}
	issuer := &placementPendingIssuer{}
	// The coordinator must read the domain's issuance authority from the same
	// PostgreSQL rows the worker lists; an empty in-memory authority table would
	// refuse the refresh before placement is checked.
	store, err := tunnelcert.NewSQLStore(f.database)
	if err != nil {
		t.Fatal(err)
	}
	coordinator, err := tunnelcert.NewCoordinator(tunnelcert.Config{Store: store, Locks: newTestMemoryIssuanceLock(), Keys: tunnelcert.ReferenceKeySource{Keys: map[string][]byte{"master/current": make([]byte, 32)}}, Issuer: issuer, CAA: tunnelcert.MemoryCAA{Result: tunnelcert.CAAResult{State: "ready"}}, Distributor: &tunnelcert.MemoryDistributor{Targets: make(map[string]bool), Active: make(map[string]bool)}, MasterKeyReference: "master/current", OwnerID: "certificate-placement-worker"})
	if err != nil {
		t.Fatal(err)
	}
	worker, err := NewCertificateWorker(f.database, coordinator, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := worker.Reconcile(ctx, 100); err != nil || changed != 0 {
		t.Fatalf("no edge serves the tunnel: changed=%d err=%v, want nothing done", changed, err)
	}
	if issuer.calls.Load() != 0 {
		t.Fatal("a tunnel no edge serves spent a certificate authority order")
	}
}

func TestCertificateRetryAtDoublesToAnHourAndHonorsRetryAfter(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name     string
		failures int32
		err      error
		want     time.Duration
	}{
		{name: "first failure waits a minute", failures: 1, want: time.Minute},
		{name: "doubles per failure", failures: 3, want: 4 * time.Minute},
		{name: "capped at an hour", failures: 7, want: time.Hour},
		{name: "stays capped", failures: 50, want: time.Hour},
		{name: "issuer retry-after lengthens the wait", failures: 1, err: fmt.Errorf("issue: %w", &tunnelcert.RateLimitError{RetryAt: now.Add(10 * time.Minute)}), want: 10 * time.Minute},
		{name: "issuer retry-after is bounded", failures: 1, err: &tunnelcert.RateLimitError{RetryAt: now.Add(48 * time.Hour)}, want: 24 * time.Hour},
		{name: "a past retry-after adds nothing", failures: 1, err: &tunnelcert.RateLimitError{RetryAt: now.Add(-time.Hour)}, want: time.Minute},
		{name: "a longer backoff is not shortened", failures: 7, err: &tunnelcert.RateLimitError{RetryAt: now.Add(5 * time.Minute)}, want: time.Hour},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := certificateRetryAt(now, test.failures, test.err).Sub(now); got != test.want {
				t.Fatalf("retry after %d failures = %v, want %v", test.failures, got, test.want)
			}
		})
	}
}
