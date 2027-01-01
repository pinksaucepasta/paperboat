package tunnelcert

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

type fakeAddressProvider struct {
	records             []AddressRecord
	creates, deletes    int
	lists               int
	uncertainFirstWrite bool
}

type deletingFailureAddressProvider struct {
	database *db.DB
	hostname string
	cause    error
}

func (p deletingFailureAddressProvider) ListAddressRecords(ctx context.Context, _ string, _ string) ([]AddressRecord, error) {
	if _, err := p.database.Pool().Exec(ctx, `DELETE FROM edge_dns_publications WHERE hostname=$1`, p.hostname); err != nil {
		return nil, err
	}
	return nil, p.cause
}

func (deletingFailureAddressProvider) CreateAddressRecord(context.Context, AddressRecord, bool) (AddressRecord, error) {
	return AddressRecord{}, ErrInvalid
}

func (deletingFailureAddressProvider) DeleteAddressRecord(context.Context, AddressRecord) error {
	return ErrInvalid
}

func (p *fakeAddressProvider) ListAddressRecords(context.Context, string, string) ([]AddressRecord, error) {
	p.lists++
	return append([]AddressRecord(nil), p.records...), nil
}
func (p *fakeAddressProvider) CreateAddressRecord(_ context.Context, record AddressRecord, _ bool) (AddressRecord, error) {
	p.creates++
	record.ProviderID = fmt.Sprintf("new_%d", p.creates)
	p.records = append(p.records, record)
	if p.uncertainFirstWrite && p.creates == 1 {
		return AddressRecord{}, addressError(AddressPublicationPending, "provider outcome is uncertain")
	}
	return record, nil
}
func (p *fakeAddressProvider) DeleteAddressRecord(_ context.Context, record AddressRecord) error {
	p.deletes++
	for index, existing := range p.records {
		if existing.ProviderID == record.ProviderID {
			p.records = append(p.records[:index], p.records[index+1:]...)
			break
		}
	}
	return nil
}

type fakeAddressResolver struct {
	values []string
	err    error
	byHost map[string][]string
}

func (r *fakeAddressResolver) LookupHost(_ context.Context, host string) ([]string, error) {
	if values, ok := r.byHost[host]; ok {
		return append([]string(nil), values...), r.err
	}
	return append([]string(nil), r.values...), r.err
}

func TestDesiredAddressPublicationValidationAndRecordMatching(t *testing.T) {
	now := time.Now()
	desired := DesiredAddressPublication{Owner: "tunnel_1", Hostname: "*.Example.Test", ResourceGeneration: 4, ReadinessVersion: "ready-v1", ObservedAt: now, ValidUntil: now.Add(time.Minute), Addresses: []string{"8.8.8.8", "8.8.8.8", "2606:4700:4700::1111"}, IPv6ReachabilityVerified: true}
	host, addresses, err := validateDesiredAddressPublication(desired)
	if err != nil || host != "*.example.test" || len(addresses) != 2 {
		t.Fatalf("host=%q addresses=%v error=%v", host, addresses, err)
	}
	wanted := stringSet(addresses)
	records := []AddressRecord{{ProviderID: "old_a", Hostname: host, Address: addresses[0], Owner: desired.Owner, Generation: 1}, {ProviderID: "old_b", Hostname: host, Address: addresses[1], Owner: desired.Owner, Generation: 3}}
	if !addressRecordsMatch(records, desired.Owner, 4, wanted) {
		t.Fatal("healthy records from earlier publication generations were rejected")
	}
	if addressRecordsMatch(records, desired.Owner, 2, wanted) {
		t.Fatal("future provider generation was accepted")
	}
	duplicate := append(append([]AddressRecord(nil), records...), records[0])
	if addressRecordsMatch(duplicate, desired.Owner, 4, wanted) {
		t.Fatal("duplicate provider address was accepted")
	}
	desired.IPv6ReachabilityVerified = false
	if _, _, err := validateDesiredAddressPublication(desired); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unverified IPv6 error=%v", err)
	}
}

func TestDesiredAddressPublicationCapsTheAddressesOfAKind(t *testing.T) {
	now := time.Now()
	desired := DesiredAddressPublication{Owner: "tunnel_1", Hostname: "*.example.test", ResourceGeneration: 1, ReadinessVersion: "ready-v1", ObservedAt: now, ValidUntil: now.Add(time.Minute)}
	for i := range MaxDesiredAddressRecords {
		desired.Addresses = append(desired.Addresses, fmt.Sprintf("8.8.8.%d", i+1))
	}
	if _, addresses, err := validateDesiredAddressPublication(desired); err != nil || len(addresses) != MaxDesiredAddressRecords {
		t.Fatalf("a full set of IPv4: %d %v", len(addresses), err)
	}
	desired.IPv6ReachabilityVerified = true
	for i := range MaxDesiredAddressRecords {
		desired.Addresses = append(desired.Addresses, fmt.Sprintf("2606:4700::%d", i+1))
	}
	if _, addresses, err := validateDesiredAddressPublication(desired); err != nil || len(addresses) != 2*MaxDesiredAddressRecords {
		t.Fatalf("a full set of each kind: %d %v", len(addresses), err)
	}
	desired.Addresses = append(desired.Addresses, fmt.Sprintf("8.8.8.%d", MaxDesiredAddressRecords+1))
	if _, _, err := validateDesiredAddressPublication(desired); !errors.Is(err, ErrInvalid) {
		t.Fatalf("one IPv4 address too many: %v", err)
	}
}

func TestAddressLookupHostnameUsesOneLabelWildcardProbe(t *testing.T) {
	host := addressLookupHostname("*.example.test")
	if !strings.HasPrefix(host, "pb-") || !strings.HasSuffix(host, ".example.test") || strings.Count(host, ".") != 2 {
		t.Fatalf("lookup hostname=%q", host)
	}
	if !isDNSNotFound(&net.DNSError{IsNotFound: true}) {
		t.Fatal("NXDOMAIN was not recognized")
	}
	if isDNSNotFound(errors.Join(&net.DNSError{IsNotFound: true}, errors.New("independent resolver failure"))) {
		t.Fatal("mixed NXDOMAIN and operational failure was treated as pure not-found")
	}
}

func TestAddressReconcilerPersistsUncertainWriteAndRetainsHealthyRecordOnPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run address publication PostgreSQL acceptance")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(dsn), "_test") {
		t.Fatal("PAPERBOAT_TEST_DATABASE_DSN must name an isolated *_test database")
	}
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(context.Background(), database); err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	host, owner := "dns-"+suffix+".example.test", "tunnel_"+suffix
	failureHost := "dns-failure-" + suffix + ".example.test"
	t.Cleanup(func() {
		_, _ = database.Pool().Exec(context.Background(), `DELETE FROM edge_dns_publications WHERE hostname=$1`, host)
		_, _ = database.Pool().Exec(context.Background(), `DELETE FROM edge_dns_publications WHERE hostname=$1`, failureHost)
	})
	provider := &fakeAddressProvider{uncertainFirstWrite: true}
	resolver := &fakeAddressResolver{values: []string{"8.8.8.8"}}
	reconciler, err := NewAddressReconciler(database, provider, resolver)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	desired := DesiredAddressPublication{Owner: owner, Hostname: host, ResourceGeneration: 1, ReadinessVersion: "ready_1", ObservedAt: now, ValidUntil: now.Add(time.Minute), Addresses: []string{"8.8.8.8"}}
	if err := reconciler.Reconcile(context.Background(), desired); err == nil {
		t.Fatal("uncertain creation was reported ready")
	}
	if err := reconciler.Reconcile(context.Background(), desired); err != nil {
		t.Fatalf("uncertain creation did not reconcile by list: %v", err)
	}
	if provider.creates != 1 {
		t.Fatalf("uncertain POST replayed: creates=%d", provider.creates)
	}
	desired.ReadinessVersion, desired.ObservedAt = "ready_2", now.Add(time.Second)
	if err := reconciler.Reconcile(context.Background(), desired); err != nil {
		t.Fatalf("healthy record was not retained: %v", err)
	}
	if provider.creates != 1 || provider.deletes != 0 {
		t.Fatalf("healthy address churned: creates=%d deletes=%d", provider.creates, provider.deletes)
	}
	var state string
	if err := database.Pool().QueryRow(context.Background(), `SELECT state FROM edge_dns_publications WHERE hostname=$1`, host).Scan(&state); err != nil || state != "verified" {
		t.Fatalf("state=%q error=%v", state, err)
	}
	stale := desired
	stale.ReadinessVersion, stale.ObservedAt = "stale", now.Add(-time.Second)
	if err := reconciler.Reconcile(context.Background(), stale); !isAddressErrorKind(err, AddressPublicationConflict) {
		t.Fatalf("stale observation error=%v", err)
	}
	stale.ResourceGeneration, stale.ObservedAt = 0, now.Add(2*time.Second)
	if err := reconciler.Reconcile(context.Background(), stale); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid resource generation error=%v", err)
	}

	withdraw := DesiredAddressPublication{Owner: owner, Hostname: host, ResourceGeneration: 2, ObservedAt: now.Add(2 * time.Second)}
	if err := reconciler.Reconcile(context.Background(), withdraw); !isAddressErrorKind(err, AddressPublicationPending) {
		t.Fatalf("withdraw mutation error=%v", err)
	}
	resolver.values, resolver.err = nil, &net.DNSError{IsNotFound: true}
	if err := reconciler.Reconcile(context.Background(), withdraw); err != nil {
		t.Fatalf("NXDOMAIN withdrawal verification: %v", err)
	}
	// Deleting an exact tunnel record exposes its parent wildcard. That is a
	// completed withdrawal, not an endless provider retry consuming DNS budget.
	resolver.values, resolver.err = []string{"8.8.4.4"}, nil
	withdraw.ReadinessVersion, withdraw.ObservedAt = "withdraw_wildcard", now.Add(2500*time.Millisecond)
	resolver.byHost = map[string][]string{host: {"8.8.8.8"}}
	if err := reconciler.Reconcile(context.Background(), withdraw); !isAddressErrorKind(err, AddressPublicationPending) {
		t.Fatalf("unrelated cached address accepted as wildcard: %v", err)
	}
	delete(resolver.byHost, host)
	if err := reconciler.Reconcile(context.Background(), withdraw); err != nil {
		t.Fatalf("parent wildcard prevented exact withdrawal: %v", err)
	}
	if err := database.Pool().QueryRow(context.Background(), `SELECT state FROM edge_dns_publications WHERE hostname=$1`, host).Scan(&state); err != nil || state != "verified" {
		t.Fatalf("wildcard withdrawal remained queued: %v", err)
	}
	mixedLookupCause := errors.New("private resolver failure")
	resolver.err = errors.Join(&net.DNSError{IsNotFound: true}, mixedLookupCause)
	withdraw.ReadinessVersion, withdraw.ObservedAt = "withdraw_mixed_lookup", now.Add(3*time.Second)
	if err := reconciler.Reconcile(context.Background(), withdraw); err == nil || !errors.Is(err, mixedLookupCause) || strings.Contains(err.Error(), mixedLookupCause.Error()) {
		t.Fatalf("mixed NXDOMAIN and resolver failure was hidden or exposed: %v", err)
	}
	staleGeneration := desired
	staleGeneration.ObservedAt = now.Add(4 * time.Second)
	if err := reconciler.Reconcile(context.Background(), staleGeneration); !isAddressErrorKind(err, AddressPublicationConflict) {
		t.Fatalf("stale resource generation error=%v", err)
	}
	hostnames, err := reconciler.OwnedHostnames(context.Background(), owner)
	if err != nil || len(hostnames) != 1 || hostnames[0] != host {
		t.Fatalf("owned hostnames=%v error=%v", hostnames, err)
	}

	recoverDesired := DesiredAddressPublication{Owner: owner, Hostname: host, ResourceGeneration: 3, ReadinessVersion: "ready_3", ObservedAt: now.Add(3 * time.Second), ValidUntil: now.Add(time.Minute), Addresses: []string{"8.8.8.8"}}
	resolver.values, resolver.err = []string{"8.8.8.8"}, nil
	if err := reconciler.Reconcile(context.Background(), recoverDesired); !isAddressErrorKind(err, AddressPublicationPending) {
		t.Fatalf("recovery mutation error=%v", err)
	}
	if err := reconciler.Reconcile(context.Background(), recoverDesired); err != nil {
		t.Fatalf("recovery verification error=%v", err)
	}

	failureOwner := "tunnel_failure_" + suffix
	providerCause := errors.New("private provider failure")
	failingProvider := deletingFailureAddressProvider{database: database, hostname: failureHost, cause: providerCause}
	failureReconciler, err := NewAddressReconciler(database, failingProvider, resolver)
	if err != nil {
		t.Fatal(err)
	}
	markerFailure := DesiredAddressPublication{Owner: failureOwner, Hostname: failureHost, ResourceGeneration: 1, ObservedAt: now.Add(5 * time.Second)}
	err = failureReconciler.Reconcile(context.Background(), markerFailure)
	var recordedFailure *AddressPublicationError
	if err == nil || !errors.Is(err, providerCause) || !errors.As(err, &recordedFailure) || recordedFailure.Detail != "provider failure could not be recorded" || strings.Contains(err.Error(), providerCause.Error()) {
		t.Fatalf("retry-state persistence failure lost its causes or exposed private text: %v", err)
	}
}

func TestDatabaseAddressAdmissionSharedOnPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run shared DNS admission PostgreSQL acceptance")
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
	zone := fmt.Sprintf("zone_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = database.Pool().Exec(context.Background(), `DELETE FROM edge_dns_provider_budgets WHERE zone_id=$1`, zone)
	})
	first, err := NewDatabaseAddressAdmission(database, zone)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewDatabaseAddressAdmission(database, zone)
	if err != nil {
		t.Fatal(err)
	}
	releaseFirst, err := first.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var firstTokens float64
	var firstRefilled time.Time
	if err := database.Pool().QueryRow(context.Background(), `SELECT tokens,refilled_at FROM edge_dns_provider_budgets WHERE zone_id=$1`, zone).Scan(&firstTokens, &firstRefilled); err != nil {
		releaseFirst()
		t.Fatal(err)
	}
	releaseSecond, err := second.Acquire(context.Background())
	if err != nil {
		releaseFirst()
		t.Fatal(err)
	}
	third := make(chan error, 1)
	thirdCtx, thirdCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer thirdCancel()
	go func() {
		release, err := first.Acquire(thirdCtx)
		if err == nil {
			release()
		}
		third <- err
	}()
	select {
	case err := <-third:
		releaseFirst()
		releaseSecond()
		t.Fatalf("third call passed two shared slots: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	releaseFirst()
	select {
	case err := <-third:
		if err != nil {
			releaseSecond()
			t.Fatalf("third call did not recover after release: %v", err)
		}
	case <-time.After(2 * time.Second):
		releaseSecond()
		t.Fatal("third call stayed blocked after a slot was released")
	}
	releaseSecond()
	var tokens float64
	var lastRefilled time.Time
	if err := database.Pool().QueryRow(context.Background(), `SELECT tokens,refilled_at FROM edge_dns_provider_budgets WHERE zone_id=$1`, zone).Scan(&tokens, &lastRefilled); err != nil {
		t.Fatal(err)
	}
	// Include database-clock refill during remote round trips. Exactly two
	// further admissions must consume the same persisted bucket.
	wantTokens := firstTokens - 2 + lastRefilled.Sub(firstRefilled).Seconds()/addressRefillSeconds
	if math.Abs(tokens-wantTokens) > 0.00001 {
		t.Fatalf("shared tokens=%v want=%v", tokens, wantTokens)
	}

	if _, err := database.Pool().Exec(context.Background(), `UPDATE edge_dns_provider_budgets SET tokens=0,refilled_at=statement_timestamp()-interval '6 seconds',blocked_until=statement_timestamp() WHERE zone_id=$1`, zone); err != nil {
		t.Fatal(err)
	}
	refillCtx, refillCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer refillCancel()
	refillRelease, err := second.Acquire(refillCtx)
	if err != nil {
		t.Fatalf("shared refill did not recover: %v", err)
	}
	refillRelease()

	first.Block(context.Background(), "5")
	var blockedFor float64
	if err := database.Pool().QueryRow(context.Background(), `SELECT EXTRACT(EPOCH FROM (blocked_until-statement_timestamp())) FROM edge_dns_provider_budgets WHERE zone_id=$1`, zone).Scan(&blockedFor); err != nil || blockedFor <= 0 {
		t.Fatalf("Retry-After was not persisted: seconds=%v error=%v", blockedFor, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if release, err := second.Acquire(ctx); err == nil {
		release()
		t.Fatal("second instance ignored shared Retry-After")
	}
	if _, err := database.Pool().Exec(context.Background(), `UPDATE edge_dns_provider_budgets SET tokens=1,refilled_at=statement_timestamp(),blocked_until=statement_timestamp() WHERE zone_id=$1`, zone); err != nil {
		t.Fatal(err)
	}
	recoveryCtx, recoveryCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer recoveryCancel()
	recoveryRelease, err := second.Acquire(recoveryCtx)
	if err != nil {
		t.Fatalf("Retry-After recovery failed: %v", err)
	}
	recoveryRelease()
}

func isAddressErrorKind(err error, kind AddressPublicationErrorKind) bool {
	var typed *AddressPublicationError
	return errors.As(err, &typed) && typed.Kind == kind
}

func TestAddressReconcilerReservedWithdrawalOnPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := db.Migrate(context.Background(), database); err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	host, owner, zone := "withdraw-"+suffix+".example.test", "owner_"+suffix, "zone_"+suffix
	defer func() {
		_, _ = database.Pool().Exec(context.Background(), `DELETE FROM edge_dns_publications WHERE hostname=$1`, host)
		_, _ = database.Pool().Exec(context.Background(), `DELETE FROM edge_dns_provider_budgets WHERE zone_id=$1`, zone)
	}()
	company := testutil.NewFakeCloudflare()
	provider := newTestDNSRecords(t, database, company)
	provider.admission = func(string) (AddressAdmission, error) { return NewDatabaseAddressAdmission(database, zone) }
	made := AddressRecord{Hostname: host, Address: "8.8.8.8", Owner: owner, Generation: 1}
	if _, err := provider.CreateAddressRecord(context.Background(), made, false); err != nil {
		t.Fatal(err)
	}
	company.ForgetRequests()
	reconciler, err := NewAddressReconciler(database, provider, &fakeAddressResolver{})
	if err != nil {
		t.Fatal(err)
	}
	desired := DesiredAddressPublication{Owner: owner, Hostname: host, ResourceGeneration: 1, ObservedAt: time.Now().UTC()}
	var creditedAt time.Time
	credit := func(n int) {
		t.Helper()
		err := database.Pool().QueryRow(context.Background(), `INSERT INTO edge_dns_provider_budgets(zone_id,tokens,refilled_at,blocked_until) VALUES($1,$2,statement_timestamp(),statement_timestamp()) ON CONFLICT(zone_id) DO UPDATE SET tokens=$2,refilled_at=statement_timestamp(),blocked_until=statement_timestamp() RETURNING refilled_at`, zone, n).Scan(&creditedAt)
		if err != nil {
			t.Fatal(err)
		}
	}
	for n := 0; n < addressStepCalls; n++ {
		credit(n)
		if err := reconciler.Reconcile(context.Background(), desired); !isAddressErrorKind(err, AddressPublicationPending) {
			t.Fatalf("partial budget result: %v", err)
		}
		if company.Sent("") != 0 {
			t.Fatal("partial budget was consumed by restarting reads")
		}
	}
	credit(addressStepCalls)
	if err := reconciler.Reconcile(context.Background(), desired); !isAddressErrorKind(err, AddressPublicationPending) {
		t.Fatalf("mutation must await readback: %v", err)
	}
	if company.Sent("DELETE") != 1 || company.Sent("") != 3 { // the zone id is known by now
		t.Fatalf("withdrawal never progressed: calls=%d deletes=%d", company.Sent(""), company.Sent("DELETE"))
	}
	credit(addressStepCalls)
	if err := reconciler.Reconcile(context.Background(), desired); err != nil {
		t.Fatal(err)
	}
	before := company.Sent("")
	if err := reconciler.Reconcile(context.Background(), desired); err != nil {
		t.Fatal(err)
	}
	if company.Sent("") != before {
		t.Fatal("unchanged verified publication consumed another provider call")
	}
	var tokens float64
	var refilledAt time.Time
	if err := database.Pool().QueryRow(context.Background(), `SELECT tokens,refilled_at FROM edge_dns_provider_budgets WHERE zone_id=$1`, zone).Scan(&tokens, &refilledAt); err != nil {
		t.Fatal(err)
	}
	if math.Abs(tokens-(addressStepCalls-1+refilledAt.Sub(creditedAt).Seconds()/addressRefillSeconds)) > 0.00001 {
		t.Fatalf("unused reservation credits not returned: %f", tokens)
	}
}

func TestAddressPublishWritesEveryAddressWithoutWaitingForResolverOnPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run address publication PostgreSQL acceptance")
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
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	host, owner := "publish-"+suffix+".example.test", "tunnel_"+suffix
	t.Cleanup(func() {
		_, _ = database.Pool().Exec(context.Background(), `DELETE FROM edge_dns_publications WHERE hostname=$1`, host)
	})
	provider := &fakeAddressProvider{}
	// A resolver that has not seen the new records yet: publication must not wait for it.
	resolver := &fakeAddressResolver{err: &net.DNSError{IsNotFound: true}}
	reconciler, err := NewAddressReconciler(database, provider, resolver)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	desired := DesiredAddressPublication{Owner: owner, Hostname: host, ResourceGeneration: 1, ReadinessVersion: "ready_1", ObservedAt: now, ValidUntil: now.Add(time.Minute), Addresses: []string{"8.8.8.8", "8.8.4.4"}}
	if err := reconciler.Publish(context.Background(), desired); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if provider.creates != 2 || len(provider.records) != 2 {
		t.Fatalf("both edge addresses must be written in one call: creates=%d records=%v", provider.creates, provider.records)
	}
	var state string
	if err := database.Pool().QueryRow(context.Background(), `SELECT state FROM edge_dns_publications WHERE hostname=$1`, host).Scan(&state); err != nil || state != "submitted" {
		t.Fatalf("state after publish = %q, %v", state, err)
	}
	if err := reconciler.Publish(context.Background(), desired); err != nil || provider.creates != 2 || provider.deletes != 0 || provider.lists != 2 {
		t.Fatalf("an unchanged publication touched the provider again: creates=%d deletes=%d lists=%d err=%v", provider.creates, provider.deletes, provider.lists, err)
	}
	// One edge is dropped: the other record stays, the dropped one is deleted.
	desired.ReadinessVersion, desired.ObservedAt, desired.Addresses = "ready_2", now.Add(time.Second), []string{"8.8.8.8"}
	if err := reconciler.Publish(context.Background(), desired); err != nil || provider.deletes != 1 || len(provider.records) != 1 || provider.records[0].Address != "8.8.8.8" {
		t.Fatalf("dropping an edge: deletes=%d records=%v err=%v", provider.deletes, provider.records, err)
	}
	// The periodic reconcile verifies later; until the resolver agrees it is pending, not failed.
	if err := reconciler.Reconcile(context.Background(), desired); !isAddressErrorKind(err, AddressPublicationPending) {
		t.Fatalf("verification before the resolver agrees = %v", err)
	}
	resolver.err, resolver.values = nil, []string{"8.8.8.8"}
	if err := reconciler.Reconcile(context.Background(), desired); err != nil {
		t.Fatalf("verification: %v", err)
	}
	if err := database.Pool().QueryRow(context.Background(), `SELECT state FROM edge_dns_publications WHERE hostname=$1`, host).Scan(&state); err != nil || state != "verified" {
		t.Fatalf("state after verification = %q, %v", state, err)
	}
}

// Nine addresses are written, then replaced address by address, each within one Publish.
func TestAddressPublishWritesNineAddressesOnPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run address publication PostgreSQL acceptance")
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
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	host, owner := "nine-"+suffix+".example.test", "edge_wildcard:nine-"+suffix+".example.test"
	t.Cleanup(func() {
		_, _ = database.Pool().Exec(context.Background(), `DELETE FROM edge_dns_publications WHERE hostname=$1`, host)
	})
	provider := &fakeAddressProvider{}
	reconciler, err := NewAddressReconciler(database, provider, &fakeAddressResolver{err: &net.DNSError{IsNotFound: true}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	desired := DesiredAddressPublication{Owner: owner, Hostname: host, ResourceGeneration: 1, ReadinessVersion: "ready_1", ObservedAt: now, ValidUntil: now.Add(time.Minute)}
	for i := range 9 {
		desired.Addresses = append(desired.Addresses, fmt.Sprintf("8.8.8.%d", i+1))
	}
	if err := reconciler.Publish(context.Background(), desired); err != nil || provider.creates != 9 || len(provider.records) != 9 {
		t.Fatalf("nine addresses: creates=%d records=%d err=%v", provider.creates, len(provider.records), err)
	}
	desired.ReadinessVersion, desired.ObservedAt, desired.Addresses = "ready_2", now.Add(time.Second), nil
	for i := range 9 {
		desired.Addresses = append(desired.Addresses, fmt.Sprintf("1.1.1.%d", i+1))
	}
	if err := reconciler.Publish(context.Background(), desired); err != nil || provider.deletes != 9 || provider.creates != 18 || len(provider.records) != 9 {
		t.Fatalf("replacing all nine: deletes=%d creates=%d records=%d err=%v", provider.deletes, provider.creates, len(provider.records), err)
	}
}

func TestWaitingForDNSIsOnlyThePropagationWait(t *testing.T) {
	for detail, want := range map[string]bool{
		readbackRequiredDetail: true, notConvergedDetail: true, resolverWaitDetail: true,
		"authoritative address lookup failed": false, "provider step budget unavailable": true, "provider concurrency unavailable": true,
	} {
		if got := WaitingForDNS(addressError(AddressPublicationPending, detail)); got != want {
			t.Fatalf("WaitingForDNS(%q) = %v, want %v", detail, got, want)
		}
	}
	if !WaitingForDNS(addressErrorWithCauses(AddressPublicationPending, lookupFailedDetail, 0, &net.DNSError{IsNotFound: true})) {
		t.Fatal("a name that is not published yet did not count as waiting")
	}
	if WaitingForDNS(addressError(AddressPublicationConflict, readbackRequiredDetail)) || WaitingForDNS(errors.New("boom")) || WaitingForDNS(nil) {
		t.Fatal("a conflict, a plain error or no error counted as waiting")
	}
}

// cancelingAddressProvider runs out the caller's budget while it lists the provider's records.
type cancelingAddressProvider struct{ cancel context.CancelFunc }

func (p cancelingAddressProvider) ListAddressRecords(ctx context.Context, _ string, _ string) ([]AddressRecord, error) {
	p.cancel()
	return nil, ctx.Err()
}
func (cancelingAddressProvider) CreateAddressRecord(context.Context, AddressRecord, bool) (AddressRecord, error) {
	return AddressRecord{}, ErrInvalid
}
func (cancelingAddressProvider) DeleteAddressRecord(context.Context, AddressRecord) error {
	return ErrInvalid
}

// A publish whose budget expires mid-way still records the failed attempt.
func TestAddressPublishRecordsAFailureAfterItsBudgetExpiredOnPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run address publication PostgreSQL acceptance")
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
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	host, owner := "budget-"+suffix+".example.test", "tunnel_"+suffix
	t.Cleanup(func() {
		_, _ = database.Pool().Exec(context.Background(), `DELETE FROM edge_dns_publications WHERE hostname=$1`, host)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reconciler, err := NewAddressReconciler(database, cancelingAddressProvider{cancel: cancel}, &fakeAddressResolver{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	desired := DesiredAddressPublication{Owner: owner, Hostname: host, ResourceGeneration: 1, ReadinessVersion: "ready_1", ObservedAt: now, ValidUntil: now.Add(time.Minute), Addresses: []string{"8.8.8.8"}}
	if err := reconciler.Publish(ctx, desired); err == nil {
		t.Fatal("publish succeeded although its budget ran out")
	}
	var state string
	if err := database.Pool().QueryRow(context.Background(), `SELECT state FROM edge_dns_publications WHERE hostname=$1`, host).Scan(&state); err != nil || state != "failed" {
		t.Fatalf("state after the failed attempt = %q, %v; want failed", state, err)
	}
}

// replacementFixture is a wildcard-style hostname whose provider holds seeded records.
func replacementFixture(t *testing.T, seeded ...string) (*AddressReconciler, *fakeAddressProvider, DesiredAddressPublication) {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run address publication PostgreSQL acceptance")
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
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	host, owner := "swap-"+suffix+".example.test", "edge_wildcard:swap-"+suffix+".example.test"
	t.Cleanup(func() {
		_, _ = database.Pool().Exec(context.Background(), `DELETE FROM edge_dns_publications WHERE hostname=$1`, host)
	})
	provider := &fakeAddressProvider{}
	for i, address := range seeded {
		provider.records = append(provider.records, AddressRecord{Hostname: host, Address: address, Owner: owner, Generation: 1, ProviderID: fmt.Sprintf("seed_%d", i)})
	}
	reconciler, err := NewAddressReconciler(database, provider, &fakeAddressResolver{err: &net.DNSError{IsNotFound: true}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	return reconciler, provider, DesiredAddressPublication{Owner: owner, Hostname: host, ResourceGeneration: 1, ReadinessVersion: "ready_1", ObservedAt: now, ValidUntil: now.Add(time.Minute)}
}

func providerAddresses(provider *fakeAddressProvider) []string {
	addresses := []string{}
	for _, record := range provider.records {
		addresses = append(addresses, record.Address)
	}
	sort.Strings(addresses)
	return addresses
}

func reconcilePass(t *testing.T, reconciler *AddressReconciler, desired DesiredAddressPublication) {
	t.Helper()
	if err := reconciler.reconcile(context.Background(), desired, false, &addressFailures{writes: map[string]bool{}}); !isAddressErrorKind(err, AddressPublicationPending) {
		t.Fatalf("a changing pass must end pending on readback: %v", err)
	}
}

func TestReconcileCreatesTheReplacementBeforeDeletingTheOldAddress(t *testing.T) {
	reconciler, provider, desired := replacementFixture(t, "8.8.8.8")
	desired.Addresses = []string{"8.8.4.4"}
	reconcilePass(t, reconciler, desired)
	if got := providerAddresses(provider); strings.Join(got, ",") != "8.8.4.4,8.8.8.8" || provider.deletes != 0 {
		t.Fatalf("after the first pass both addresses must serve: %v deletes=%d", got, provider.deletes)
	}
	reconcilePass(t, reconciler, desired)
	if got := providerAddresses(provider); strings.Join(got, ",") != "8.8.4.4" || provider.creates != 1 || provider.deletes != 1 {
		t.Fatalf("after the second pass only the new address remains: %v creates=%d deletes=%d", got, provider.creates, provider.deletes)
	}
}

func TestReconcileShrinkingSetStillDeletes(t *testing.T) {
	reconciler, provider, desired := replacementFixture(t, "8.8.8.8", "8.8.4.4")
	desired.Addresses = []string{"8.8.8.8"}
	reconcilePass(t, reconciler, desired)
	if got := providerAddresses(provider); strings.Join(got, ",") != "8.8.8.8" || provider.creates != 0 || provider.deletes != 1 {
		t.Fatalf("a shrinking set must delete without creating: %v creates=%d deletes=%d", got, provider.creates, provider.deletes)
	}
}

func TestReconcileNeverLeavesTheProviderEmptyWhileAnAddressIsMissing(t *testing.T) {
	reconciler, provider, desired := replacementFixture(t, "8.8.8.8", "8.8.4.4")
	desired.Addresses = []string{"1.1.1.1"}
	for pass := 0; pass < 3; pass++ {
		reconcilePass(t, reconciler, desired)
		if len(provider.records) == 0 {
			t.Fatalf("pass %d left the provider with no record", pass+1)
		}
	}
	if got := providerAddresses(provider); strings.Join(got, ",") != "1.1.1.1" || provider.creates != 1 || provider.deletes != 2 {
		t.Fatalf("final records %v creates=%d deletes=%d", got, provider.creates, provider.deletes)
	}
}

// refusingAddressProvider refuses one address and notes how many dead ones were left at each creation.
type refusingAddressProvider struct {
	fakeAddressProvider
	refused string
	dead    []int
}

func (p *refusingAddressProvider) CreateAddressRecord(ctx context.Context, record AddressRecord, verified bool) (AddressRecord, error) {
	dead := 0
	for _, r := range p.records {
		if r.Generation == 1 {
			dead++
		}
	}
	p.dead = append(p.dead, dead)
	if record.Address == p.refused {
		return AddressRecord{}, addressErrorWithCauses(AddressPublicationPending, "refused", 400)
	}
	return p.fakeAddressProvider.CreateAddressRecord(ctx, record, verified)
}

// A full set of both kinds is replaced in one run: the dead ones go as soon as one address of their kind is there, and one address
// the provider refuses stops neither that nor the others.
func TestAFullSetIsReplacedAlthoughOneAddressIsRefused(t *testing.T) {
	var old, now []string
	for i := range MaxDesiredAddressRecords {
		old = append(old, fmt.Sprintf("8.8.8.%d", i+1), fmt.Sprintf("2606:4700::%d", i+1))
		now = append(now, fmt.Sprintf("1.1.1.%d", i+1), fmt.Sprintf("2620:fe::%d", i+1))
	}
	reconciler, seeded, desired := replacementFixture(t, old...)
	provider := &refusingAddressProvider{fakeAddressProvider: *seeded, refused: "1.1.1.5"}
	reconciler.provider = provider
	desired.IPv6ReachabilityVerified = true
	// The first publication makes generation 1, which the seeded records are of; this one is the second.
	desired.Addresses = old
	if err := reconciler.Publish(context.Background(), desired); err != nil {
		t.Fatal(err)
	}
	desired.Addresses, desired.ReadinessVersion, desired.ObservedAt = now, "ready_2", desired.ObservedAt.Add(time.Second)
	if err := reconciler.Reconcile(context.Background(), desired); err == nil || WaitingForDNS(err) {
		t.Fatalf("the refused address was not reported: %v", err)
	}
	want := slices.DeleteFunc(slices.Clone(now), func(address string) bool { return address == provider.refused })
	sort.Strings(want)
	if got := providerAddresses(&provider.fakeAddressProvider); !slices.Equal(got, want) {
		t.Fatalf("after one run %v, want %v", got, want)
	}
	if provider.dead[0] != 2*MaxDesiredAddressRecords || provider.dead[1] != MaxDesiredAddressRecords || provider.dead[2] != 0 {
		t.Fatalf("dead addresses left at each creation: %v, want them gone after the first of each kind", provider.dead)
	}
	provider.refused = ""
	desired.ObservedAt = desired.ObservedAt.Add(time.Second)
	if err := reconciler.Reconcile(context.Background(), desired); !WaitingForDNS(err) || len(provider.records) != 2*MaxDesiredAddressRecords {
		t.Fatalf("once it is accepted: %d records, %v", len(provider.records), err)
	}
}

func TestAWaitForAStepIsReportedOnceAfterTenMinutes(t *testing.T) {
	at := time.Unix(0, 0)
	reconciler := &AddressReconciler{now: func() time.Time { return at }}
	wait := addressError(AddressPublicationPending, stepSlotDetail)
	waits := func() bool { return WaitingForDNS(reconciler.overdue("a.example.test", wait)) }
	if !waits() {
		t.Fatal("a first wait is a failure")
	}
	if at = at.Add(9 * time.Minute); !waits() {
		t.Fatal("a wait of nine minutes is a failure")
	}
	if at = at.Add(2 * time.Minute); waits() {
		t.Fatal("a wait of eleven minutes was not reported")
	}
	if !waits() {
		t.Fatal("one wait was reported twice")
	}
	_ = reconciler.overdue("a.example.test", nil) // a step got through: the next wait starts anew
	if !waits() {
		t.Fatal("a new wait is a failure at once")
	}
	if at = at.Add(11 * time.Minute); waits() {
		t.Fatal("the next long wait was not reported")
	}
}
