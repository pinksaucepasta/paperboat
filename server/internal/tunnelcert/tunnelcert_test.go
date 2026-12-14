package tunnelcert

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

type testIssuer struct {
	bundle  CertificateBundle
	err     error
	seen    []IssueRequest
	onIssue func(IssueRequest)
}

func (i *testIssuer) Issue(_ context.Context, request IssueRequest) (CertificateBundle, error) {
	i.seen = append(i.seen, request)
	if i.onIssue != nil {
		i.onIssue(request)
	}
	if i.err != nil {
		return CertificateBundle{}, i.err
	}
	return cloneCertificateBundle(i.bundle), nil
}

type revokingTestIssuer struct {
	testIssuer
	revokeErr error
	revoked   int
}

func (i *revokingTestIssuer) RevokeBundle(_ context.Context, bundle CertificateBundle) error {
	if len(bundle.CertificatePEM) == 0 || len(bundle.PrivateKeyPEM) == 0 {
		return ErrCertificateInvalid
	}
	i.revoked++
	return i.revokeErr
}

type cancellationRevocationIssuer struct {
	issue  testIssuer
	cancel context.CancelFunc
	cause  error
	calls  int
}

func (i *cancellationRevocationIssuer) Issue(ctx context.Context, request IssueRequest) (CertificateBundle, error) {
	return i.issue.Issue(ctx, request)
}

func (i *cancellationRevocationIssuer) RevokeBundle(context.Context, CertificateBundle) error {
	i.calls++
	i.cancel()
	return i.cause
}

type revocationTestLedger struct {
	*MemoryStore
	pending []StoredCertificate
	marked  []string
}

func (s *revocationTestLedger) ListPendingCertificateRevocations(_ context.Context, limit int) ([]StoredCertificate, error) {
	if limit < len(s.pending) {
		return append([]StoredCertificate(nil), s.pending[:limit]...), nil
	}
	return append([]StoredCertificate(nil), s.pending...), nil
}

func (s *revocationTestLedger) MarkCertificateRevocationResult(_ context.Context, id string, _ bool, _ string, _ time.Time) error {
	s.marked = append(s.marked, id)
	return nil
}

type memoryRevocationStore struct {
	*MemoryStore
}

func (s *memoryRevocationStore) ListPendingCertificateRevocations(_ context.Context, limit int) ([]StoredCertificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]StoredCertificate, 0, limit)
	for _, value := range s.all {
		if value.State == StateRevoked && value.FailureCode == "ca_revocation_pending" {
			value.Envelope = append([]byte(nil), value.Envelope...)
			value.CertificateCiphertext = append([]byte(nil), value.CertificateCiphertext...)
			value.PrivateKeyCiphertext = append([]byte(nil), value.PrivateKeyCiphertext...)
			result = append(result, value)
			if len(result) == limit {
				break
			}
		}
	}
	return result, nil
}

func (s *memoryRevocationStore) MarkCertificateRevocationResult(_ context.Context, id string, confirmed bool, _ string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.all[id]
	if !ok || value.State != StateRevoked {
		return ErrGenerationConflict
	}
	if confirmed {
		value.FailureCode = "ca_revoked"
	} else {
		value.FailureCode = "ca_revocation_pending"
	}
	value.UpdatedAt = now
	s.all[id] = value
	return nil
}

type testFallback struct{ bundle CertificateBundle }

func (f testFallback) IssueWildcardFallback(context.Context, IssueRequest) (CertificateBundle, error) {
	return f.bundle, nil
}

func (f testFallback) IssueLeaf(context.Context, IssueRequest) (CertificateBundle, error) {
	return cloneCertificateBundle(f.bundle), nil
}

func testBundle(t *testing.T, names []string, now time.Time, lifetime time.Duration) CertificateBundle {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: names[0]}, DNSNames: names, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(lifetime), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return CertificateBundle{CertificatePEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw}), PrivateKeyPEM: pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), Issuer: "test-ca"}
}

func coordinatorForTest(t *testing.T, issuer Issuer) (*Coordinator, *MemoryStore, *MemoryDistributor, *MemoryOperations) {
	t.Helper()
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	store := newMemoryStore()
	distributor := newMemoryDistributor()
	operations := &MemoryOperations{}
	coordinator, err := NewCoordinator(Config{Store: store, Locks: newMemoryLock(), Keys: ReferenceKeySource{Keys: map[string][]byte{"master/current": bytes32()}}, Issuer: issuer, CAA: MemoryCAA{Result: CAAResult{State: "ready"}}, Delegated: MemoryDelegator{Challenge: DNSChallenge{Name: "_acme-challenge.app.example.test", Type: "TXT", Value: "bounded-token", TTL: 5 * time.Minute}}, Distributor: distributor, Operations: operations, MasterKeyReference: "master/current", OwnerID: "server-a", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	return coordinator, store, distributor, operations
}

func bytes32() []byte { return bytesOf(32) }

func bytesOf(size int) []byte {
	value := make([]byte, size)
	for index := range value {
		value[index] = byte(index + 1)
	}
	return value
}

func testDomain(hostname string, strategy Strategy) Domain {
	return Domain{ID: "dom_001", AccountID: "acct_001", TunnelID: "tun_001", Hostname: hostname, Generation: 4, Strategy: strategy, CAAState: "ready", EdgeTargets: []EdgeTarget{{NodeID: "edge_b", ProcessEpoch: "epoch-0002", Generation: 9}, {NodeID: "edge_a", ProcessEpoch: "epoch-0001", Generation: 7}}}
}

func TestSealPartsOpenPartsNeverStoresPlaintextAndRejectsTampering(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	bundle := testBundle(t, []string{"app.example.test"}, now, 24*time.Hour)
	source := ReferenceKeySource{Keys: map[string][]byte{"ref/current": bytes32()}}
	certificateCiphertext, privateKeyCiphertext, err := SealParts(context.Background(), source, "ref/current", bundle)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(certificateCiphertext), "PRIVATE KEY") || strings.Contains(string(privateKeyCiphertext), "PRIVATE KEY") ||
		strings.Contains(string(certificateCiphertext), "CERTIFICATE") || strings.Contains(string(privateKeyCiphertext), "CERTIFICATE") {
		t.Fatal("ciphertext contains PEM marker")
	}
	opened, err := OpenParts(context.Background(), source, "ref/current", certificateCiphertext, privateKeyCiphertext)
	if err != nil || string(opened.PrivateKeyPEM) != string(bundle.PrivateKeyPEM) || string(opened.CertificatePEM) != string(bundle.CertificatePEM) {
		t.Fatalf("opened bundle mismatch: %v", err)
	}
	certificateCiphertext[0] ^= 1
	if _, err := OpenParts(context.Background(), source, "ref/current", certificateCiphertext, privateKeyCiphertext); !errors.Is(err, ErrMasterKeyUnavailable) {
		t.Fatalf("tampered envelope error = %v", err)
	}
	if _, err := OpenParts(context.Background(), ReferenceKeySource{Keys: map[string][]byte{"ref/current": bytesOf(32)}}, "ref/missing", certificateCiphertext, privateKeyCiphertext); !errors.Is(err, ErrMasterKeyUnavailable) {
		t.Fatalf("missing reference error = %v", err)
	}
}

func TestCertificateMasterKeyRequiresReferenceNotMaterial(t *testing.T) {
	bundle := testBundle(t, []string{"app.example.test"}, time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC), 24*time.Hour)
	if _, _, err := SealParts(context.Background(), ReferenceKeySource{Keys: map[string][]byte{"ref/current": bytes32()}}, "-----BEGIN PRIVATE KEY-----", bundle); !errors.Is(err, ErrMasterKeyUnavailable) {
		t.Fatalf("raw master key error = %v", err)
	}
	if _, err := NewCoordinator(Config{Store: newMemoryStore(), Locks: newMemoryLock(), Keys: ReferenceKeySource{Keys: map[string][]byte{"ref/current": bytes32()}}, Issuer: &testIssuer{}, CAA: MemoryCAA{Result: CAAResult{State: "ready"}}, Distributor: newMemoryDistributor(), MasterKeyReference: string(bytesOf(32)), OwnerID: "server-a"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("raw coordinator key error = %v", err)
	}
}

func TestCertificateHostnameNormalizesIDNA(t *testing.T) {
	host, wildcard, err := normalizeHostname("BÜCHER.Example.")
	if err != nil || wildcard || host != "xn--bcher-kva.example" {
		t.Fatalf("IDNA hostname = %q wildcard=%v err=%v", host, wildcard, err)
	}
	host, wildcard, err = normalizeHostname("*.BÜCHER.Example.")
	if err != nil || !wildcard || host != "*.xn--bcher-kva.example" {
		t.Fatalf("IDNA wildcard = %q wildcard=%v err=%v", host, wildcard, err)
	}
}

func TestDelegatedChallengeTargetIsStableAndBounded(t *testing.T) {
	target, err := DelegatedChallengeTarget("dom_001", "acct_001", "tun_001", "dns-challenge://dom_001", "challenge.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(target, "pb-") || !strings.HasSuffix(target, ".challenge.example.test") || len(target) > 253 {
		t.Fatalf("delegated target = %q", target)
	}
	if again, err := DelegatedChallengeTarget("dom_001", "acct_001", "tun_001", "dns-challenge://dom_001", "challenge.example.test"); err != nil || again != target {
		t.Fatalf("delegated target is not stable: %q, %v", again, err)
	}
	longLabel := strings.Repeat("a", 63)
	nearLimitZone := strings.Join([]string{longLabel, longLabel, longLabel, strings.Repeat("b", 30)}, ".")
	if _, err := DelegatedChallengeTarget("dom_001", "acct_001", "tun_001", "dns-challenge://dom_001", nearLimitZone); !errors.Is(err, ErrDNSChallengeUnavailable) {
		t.Fatalf("oversized final delegated target error = %v", err)
	}
}

func TestCertificateBundleValidationBindsHostnameKeyAndLifetime(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	bundle := testBundle(t, []string{"*.example.test"}, now, 24*time.Hour)
	identity, err := bundle.Validate("app.example.test", now, 48*time.Hour)
	if err != nil || identity.Hostname != "app.example.test" {
		t.Fatalf("wildcard validation = %+v, %v", identity, err)
	}
	if _, err := bundle.Validate("other.example.test", now, time.Hour); !errors.Is(err, ErrCertificateInvalid) {
		t.Fatalf("lifetime mismatch = %v", err)
	}
	wrongKey := testBundle(t, []string{"app.example.test"}, now, 24*time.Hour)
	wrongKey.PrivateKeyPEM = bundle.PrivateKeyPEM
	if _, err := wrongKey.Validate("app.example.test", now, 48*time.Hour); !errors.Is(err, ErrCertificateInvalid) {
		t.Fatalf("key mismatch = %v", err)
	}
}

func TestCoordinatorStagesAllEdgesBeforeActivationAndCompletesCreate(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"app.example.test"}, now, 60*24*time.Hour)}
	coordinator, store, distributor, operations := coordinatorForTest(t, issuer)
	coordinator.config.Now = func() time.Time { return now }
	result, err := coordinator.Ensure(context.Background(), testDomain("app.example.test", StrategyDelegatedDNS01))
	if err != nil {
		t.Fatal(err)
	}
	if !result.Issued || result.Fallback || result.Certificate.State != StateActive || result.Certificate.CertificateGeneration != 1 {
		t.Fatalf("result = %+v", result)
	}
	wantEvents := []string{"stage:edge_a", "stage:edge_b", "ready:edge_a", "ready:edge_b", "activate:edge_a", "activate:edge_b"}
	if joinEvents(distributor.Events) != strings.Join(wantEvents, ",") {
		t.Fatalf("events = %v, want %v", distributor.Events, wantEvents)
	}
	if len(operations.Completed) != 1 || !strings.HasSuffix(operations.Completed[0], ":1") {
		t.Fatalf("operation completion = %v", operations.Completed)
	}
	stored, ok, err := store.Current(context.Background(), "dom_001")
	if err != nil || !ok || stored.State != StateActive {
		t.Fatalf("stored = %+v, %v, %v", stored, ok, err)
	}
	if stored.View().ValidateSafe() != nil || strings.Contains(string(mustJSON(t, stored.View())), "PRIVATE KEY") {
		t.Fatal("safe view exposed key material")
	}
	if len(issuer.seen) != 1 || issuer.seen[0].Challenge.Name != "_acme-challenge.app.example.test" {
		t.Fatalf("issuer request = %+v", issuer.seen)
	}
}

func TestCoordinatorManagedCustomerWildcardUsesDelegatedDNS01AcrossRenewal(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	wildcard := "*.user.me"
	issuer := &testIssuer{bundle: testBundle(t, []string{wildcard}, now, 24*time.Hour)}
	coordinator, store, _, _ := coordinatorForTest(t, issuer)
	coordinator.config.Delegated = MemoryDelegator{Challenge: DNSChallenge{
		Name: "_acme-challenge.user.me", Type: "TXT", Value: "wildcard-token", TTL: 5 * time.Minute,
	}}
	domain := testDomain(wildcard, StrategyDelegatedDNS01)
	first, err := coordinator.Ensure(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Issued || first.Fallback {
		t.Fatalf("managed customer wildcard = %+v", first)
	}
	if len(issuer.seen) != 1 || issuer.seen[0].Domain.Hostname != wildcard || issuer.seen[0].Strategy != StrategyDelegatedDNS01 {
		t.Fatalf("wildcard issuance request = %+v", issuer.seen)
	}

	domain.CertificateReference = first.Certificate.Reference
	domain.RenewalDue = true
	renewalNow := now.Add(time.Hour)
	coordinator.config.Now = func() time.Time { return renewalNow }
	issuer.bundle = testBundle(t, []string{wildcard}, renewalNow, 24*time.Hour)
	second, err := coordinator.Ensure(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Issued || second.Fallback || second.Certificate.CertificateGeneration != first.Certificate.CertificateGeneration+1 {
		t.Fatalf("managed customer wildcard renewal = %+v", second)
	}
	if len(issuer.seen) != 2 {
		t.Fatalf("wildcard issuer calls = %d, want 2", len(issuer.seen))
	}
	for index, request := range issuer.seen {
		if request.Domain.Hostname != wildcard || request.Domain.Strategy != StrategyDelegatedDNS01 {
			t.Fatalf("wildcard request %d = %+v", index, request)
		}
	}
	current, found, err := store.Current(context.Background(), domain.ID)
	if err != nil || !found || current.Hostname != wildcard || current.Strategy != StrategyDelegatedDNS01 || current.CertificateGeneration != second.Certificate.CertificateGeneration {
		t.Fatalf("managed customer wildcard current = %+v found=%v err=%v", current, found, err)
	}
}

func TestCoordinatorPreviewTargetUsesLeaseIdentityAndRebindsWithoutIssuance(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"*.preview.example.test"}, now, 60*24*time.Hour)}
	coordinator, store, distributor, _ := coordinatorForTest(t, issuer)
	domain := testDomain("*.preview.example.test", StrategyDelegatedDNS01)
	domain.TunnelID = ""
	domain.TargetKind = TargetPreviewLease
	domain.PreviewID = "preview_001"
	domain.PreviewGeneration = 4
	domain.PreviewState = "active"
	domain.PreviewExpiresAt = now.Add(time.Hour)
	domain = registerPreviewAuthorityForTest(store, domain)
	first, err := coordinator.Ensure(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Issued || first.Certificate.TargetKind != TargetPreviewLease || first.Certificate.PreviewID != domain.PreviewID || first.Certificate.PreviewGeneration != domain.PreviewGeneration {
		t.Fatalf("preview result = %+v", first)
	}
	if len(issuer.seen) != 1 {
		t.Fatalf("preview issuer calls = %d, want 1", len(issuer.seen))
	}
	if _, found, err := store.Current(context.Background(), domain.ID); err != nil || found {
		t.Fatalf("preview leaked into durable current: found=%v err=%v", found, err)
	}
	current, found, err := store.CurrentPreview(context.Background(), domain.AccountID, domain.ID, domain.PreviewID)
	if err != nil || !found {
		t.Fatalf("preview current = %+v found=%v err=%v", current, found, err)
	}
	rebound := domain
	rebound.PreviewGeneration++
	rebound.PreviewExpiresAt = now.Add(2 * time.Hour)
	reboundResult, err := coordinator.RebindPreviewCertificate(context.Background(), rebound, now)
	if err != nil || !reboundResult {
		t.Fatalf("preview rebind = %v err=%v", reboundResult, err)
	}
	reboundCurrent, found, err := store.CurrentPreview(context.Background(), domain.AccountID, domain.ID, domain.PreviewID)
	if err != nil || !found || reboundCurrent.CertificateGeneration != current.CertificateGeneration || reboundCurrent.ID != current.ID || reboundCurrent.PreviewGeneration != rebound.PreviewGeneration {
		t.Fatalf("preview rebound current = %+v found=%v err=%v", reboundCurrent, found, err)
	}
	if len(issuer.seen) != 1 {
		t.Fatalf("preview rebind caused issuance: %d", len(issuer.seen))
	}
	if len(distributor.Events) != 6 {
		t.Fatalf("preview rebind redistributed unexpectedly: %v", distributor.Events)
	}
}

func TestCoordinatorPreviewActivityUsesInjectedClock(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"*.preview-clock.example.test"}, now, 60*24*time.Hour)}
	coordinator, store, _, _ := coordinatorForTest(t, issuer)
	domain := testDomain("*.preview-clock.example.test", StrategyDelegatedDNS01)
	domain.TunnelID = ""
	domain.TargetKind = TargetPreviewLease
	domain.PreviewID = "preview_clock_001"
	domain.PreviewGeneration = 1
	domain.PreviewState = "active"
	domain.PreviewExpiresAt = now.Add(time.Minute)
	domain = registerPreviewAuthorityForTest(store, domain)
	if _, err := coordinator.Ensure(context.Background(), domain); err != nil {
		t.Fatalf("active lease at injected clock = %v", err)
	}
	coordinator.config.Now = func() time.Time { return now.Add(2 * time.Minute) }
	if _, err := coordinator.Ensure(context.Background(), domain); !errors.Is(err, ErrCertificateRevoked) {
		t.Fatalf("expired lease error = %v, want ErrCertificateRevoked", err)
	}
}

func TestCoordinatorPreviewCurrentTargetDoesNotSuppressRenewal(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"*.preview-renew.example.test"}, now, 60*24*time.Hour)}
	coordinator, store, _, _ := coordinatorForTest(t, issuer)
	domain := testDomain("*.preview-renew.example.test", StrategyDelegatedDNS01)
	domain.TunnelID = ""
	domain.TargetKind = TargetPreviewLease
	domain.PreviewID = "preview_renew_001"
	domain.PreviewGeneration = 2
	domain.PreviewState = "active"
	domain.PreviewExpiresAt = now.Add(time.Hour)
	domain = registerPreviewAuthorityForTest(store, domain)
	first, err := coordinator.Ensure(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}
	domain.CertificateReference = first.Certificate.Reference
	domain.RenewalDue = true
	if rebound, err := coordinator.RebindPreviewCertificate(context.Background(), domain, now); err != nil || rebound {
		t.Fatalf("current-target rebind = %v, err=%v; renewal must continue through Ensure", rebound, err)
	}
	second, err := coordinator.Ensure(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Issued || second.Certificate.CertificateGeneration != first.Certificate.CertificateGeneration+1 {
		t.Fatalf("preview renewal = %+v, first=%+v", second, first)
	}
	if len(issuer.seen) != 2 {
		t.Fatalf("preview renewal issuer calls = %d, want 2", len(issuer.seen))
	}
	current, found, err := store.CurrentPreview(context.Background(), domain.AccountID, domain.ID, domain.PreviewID)
	if err != nil || !found || current.CertificateGeneration != second.Certificate.CertificateGeneration {
		t.Fatalf("preview renewed current = %+v found=%v err=%v", current, found, err)
	}
}

func TestCoordinatorRedistributesActiveCertificateToLateEdgeWithoutIssuance(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"app.example.test"}, now, 60*24*time.Hour)}
	coordinator, _, distributor, _ := coordinatorForTest(t, issuer)
	domain := testDomain("app.example.test", StrategyDelegatedDNS01)
	first, err := coordinator.Ensure(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}
	domain.CertificateReference = first.Certificate.Reference
	domain.EdgeTargets = append(domain.EdgeTargets, EdgeTarget{NodeID: "edge_c", ProcessEpoch: "epoch-0003", Generation: 11})
	second, err := coordinator.Ensure(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}
	if second.Certificate.CertificateGeneration != first.Certificate.CertificateGeneration || second.Issued {
		t.Fatalf("late edge changed certificate generation: first=%+v second=%+v", first.Certificate, second.Certificate)
	}
	if len(issuer.seen) != 1 {
		t.Fatalf("late edge caused a second issuance: %d", len(issuer.seen))
	}
	want := []string{"stage:edge_a", "stage:edge_b", "ready:edge_a", "ready:edge_b", "activate:edge_a", "activate:edge_b", "stage:edge_c", "ready:edge_c", "activate:edge_c"}
	if joinEvents(distributor.Events) != strings.Join(want, ",") {
		t.Fatalf("late edge events = %v, want %v", distributor.Events, want)
	}
}

func TestCoordinatorCAAAndLockDiagnosticsAreTyped(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"app.example.test"}, now, 24*time.Hour)}
	store := newMemoryStore()
	locks := newMemoryLock()
	lockHeld, err := locks.Acquire(context.Background(), "dom_001", "other", 4, now, now.Add(time.Minute))
	if err != nil || !lockHeld {
		t.Fatal(err)
	}
	coordinator, err := NewCoordinator(Config{Store: store, Locks: locks, Keys: ReferenceKeySource{Keys: map[string][]byte{"master/current": bytes32()}}, Issuer: issuer, CAA: MemoryCAA{Result: CAAResult{State: "blocked", FailureCode: "caa_forbidden"}}, Distributor: newMemoryDistributor(), MasterKeyReference: "master/current", OwnerID: "server-a", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	domain := testDomain("app.example.test", StrategyDelegatedDNS01)
	if _, err := coordinator.Ensure(context.Background(), domain); !errors.Is(err, ErrCAABlocked) {
		t.Fatalf("CAA error = %v", err)
	}
	coordinator.config.CAA = MemoryCAA{Result: CAAResult{State: "ready"}}
	if _, err := coordinator.Ensure(context.Background(), domain); !errors.Is(err, ErrIssuanceLocked) {
		t.Fatalf("lock error = %v", err)
	}
}

func TestMemoryIssuanceLockFencesOlderGenerationsAfterExpiry(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	lock := newMemoryLock()
	if ok, err := lock.Acquire(context.Background(), "dom_001", "issuer-a", 4, now, now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("initial lock = %v, %v", ok, err)
	}
	if ok, err := lock.Acquire(context.Background(), "dom_001", "issuer-b", 3, now.Add(2*time.Minute), now.Add(3*time.Minute)); err != nil || ok {
		t.Fatalf("older generation acquired after expiry = %v, %v", ok, err)
	}
	if err := lock.ReleaseGeneration(context.Background(), "dom_001", "issuer-b", 3); err != nil {
		t.Fatal(err)
	}
	if ok, err := lock.Acquire(context.Background(), "dom_001", "issuer-b", 5, now.Add(2*time.Minute), now.Add(3*time.Minute)); err != nil || !ok {
		t.Fatalf("newer generation lock = %v, %v", ok, err)
	}
	// A stale generation-aware release must not remove the newer lease.
	if err := lock.ReleaseGeneration(context.Background(), "dom_001", "issuer-b", 4); err != nil {
		t.Fatal(err)
	}
	if ok, err := lock.Acquire(context.Background(), "dom_001", "issuer-c", 5, now.Add(2*time.Minute), now.Add(3*time.Minute)); err != nil || ok {
		t.Fatalf("stale release removed newer lock = %v, %v", ok, err)
	}
}

func TestCoordinatorOnDemandLeafUsesBoundedExactFallback(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{err: ErrIssuerRateLimited}
	fallback := testFallback{bundle: testBundle(t, []string{"app.example.test"}, now, 24*time.Hour)}
	coordinator, _, _, _ := coordinatorForTest(t, issuer)
	coordinator.config.Fallback = fallback
	coordinator.config.Delegated = MemoryDelegator{Challenge: DNSChallenge{Name: "_acme-challenge.example.test", Type: "TXT", Value: "bounded-token", TTL: 5 * time.Minute}}
	domain := testDomain("*.example.test", StrategyOnDemandLeaf)
	domain.LeafHostname = "app.example.test"
	domain.AllowOnDemandFallback = true
	result, err := coordinator.Ensure(context.Background(), domain)
	if err != nil || !result.Fallback || result.Certificate.State != StateActive {
		t.Fatalf("fallback result = %+v, %v", result, err)
	}
	if result.Certificate.Issuer != "test-ca" {
		t.Fatalf("fallback issuer = %q", result.Certificate.Issuer)
	}
}

func TestCoordinatorReplacementRetiresOldOnlyAfterNewReady(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"app.example.test"}, now, 24*time.Hour)}
	coordinator, store, distributor, _ := coordinatorForTest(t, issuer)
	domain := testDomain("app.example.test", StrategyDelegatedDNS01)
	first, err := coordinator.Ensure(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}
	domain.CertificateReference = first.Certificate.Reference
	coordinator.config.Now = func() time.Time { return now.Add(1 * time.Hour) }
	domain.RenewalDue = true
	issuer.bundle = testBundle(t, []string{"app.example.test"}, now.Add(time.Hour), 24*time.Hour)
	second, err := coordinator.Ensure(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}
	if second.Certificate.CertificateGeneration != first.Certificate.CertificateGeneration+1 {
		t.Fatalf("generation = %d, want %d", second.Certificate.CertificateGeneration, first.Certificate.CertificateGeneration+1)
	}
	last := distributor.Events[len(distributor.Events)-1]
	if !strings.HasPrefix(last, "retire:") || !strings.Contains(last, first.Certificate.Reference) {
		t.Fatalf("replacement events = %v", distributor.Events)
	}
	current, ok, err := store.Current(context.Background(), domain.ID)
	if err != nil || !ok || current.CertificateGeneration != second.Certificate.CertificateGeneration {
		t.Fatalf("current = %+v, %v, %v", current, ok, err)
	}
}

func TestCoordinatorRetriesFailedStagedCertificateWithExactBinding(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"app.example.test"}, now, 24*time.Hour)}
	coordinator, store, distributor, _ := coordinatorForTest(t, issuer)
	domain := testDomain("app.example.test", StrategyDelegatedDNS01)
	distributor.FailAt = "stage"
	if _, err := coordinator.Ensure(context.Background(), domain); !errors.Is(err, ErrDistributionUnavailable) {
		t.Fatalf("first issuance error = %v", err)
	}
	distributor.FailAt = ""
	result, err := coordinator.Ensure(context.Background(), domain)
	if err != nil || result.Certificate.State != StateActive {
		t.Fatalf("retry result = %+v, %v", result, err)
	}
	stored, found, err := store.Current(context.Background(), domain.ID)
	if err != nil || !found || stored.State != StateActive || stored.CertificateGeneration != 2 {
		t.Fatalf("retry stored = %+v found=%v err=%v", stored, found, err)
	}
}

func TestCoordinatorGenerationSourceSkipsFailedStagedGeneration(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"app.example.test"}, now, 24*time.Hour)}
	coordinator, store, _, _ := coordinatorForTest(t, issuer)
	domain := testDomain("app.example.test", StrategyDelegatedDNS01)
	first, err := coordinator.Ensure(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}

	active, found, err := store.Current(context.Background(), domain.ID)
	if err != nil || !found {
		t.Fatalf("active certificate = %+v found=%v err=%v", active, found, err)
	}
	failed := active
	failed.ID = "tcert_dom_001_failed_2"
	failed.CertificateReference = "ref_failed_2"
	failed.CertificateGeneration = 2
	failed.State = StateStaged
	failed.UpdatedAt = now
	if err := store.PutStaged(context.Background(), failed); err != nil {
		t.Fatalf("put staged generation 2 = %v", err)
	}
	if err := store.MarkFailed(context.Background(), failed.ID, "edge_stage_failed", now); err != nil {
		t.Fatalf("mark generation 2 failed = %v", err)
	}

	issuer.bundle = testBundle(t, []string{"app.example.test"}, now, 24*time.Hour)
	domain.CertificateReference = first.Certificate.Reference
	domain.RenewalDue = true
	retry, err := coordinator.Ensure(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}
	if !retry.Issued || retry.Certificate.CertificateGeneration != 3 {
		t.Fatalf("retry generation = %+v, want issued generation 3", retry)
	}
	if retry.Certificate.Reference == failed.CertificateReference {
		t.Fatal("retry reused failed generation 2 certificate reference")
	}
}

type stagedFailureDistributor struct {
	mu             sync.Mutex
	stageCount     int
	readyCount     int
	failStageAt    int
	failReadyAt    int
	activateCount  int
	failActivateAt int
	rollbackErr    error
	staged         map[string]bool
	rolledBack     []string
}

func newStagedFailureDistributor() *stagedFailureDistributor {
	return &stagedFailureDistributor{staged: make(map[string]bool)}
}

func (d *stagedFailureDistributor) Stage(_ context.Context, request DistributionRequest) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stageCount++
	if d.failStageAt > 0 && d.stageCount == d.failStageAt {
		return ErrDistributionUnavailable
	}
	d.staged[request.Target.NodeID] = true
	return nil
}

func (d *stagedFailureDistributor) WaitReady(_ context.Context, request DistributionRequest) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.readyCount++
	if d.failReadyAt > 0 && d.readyCount == d.failReadyAt {
		return ErrCertificateNotReady
	}
	return nil
}

func (d *stagedFailureDistributor) Activate(_ context.Context, request DistributionRequest) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.activateCount++
	if d.failActivateAt > 0 && d.activateCount == d.failActivateAt {
		return ErrDistributionUnavailable
	}
	if !d.staged[request.Target.NodeID] {
		return ErrCertificateNotReady
	}
	return nil
}

func (d *stagedFailureDistributor) Retire(_ context.Context, _ StoredCertificate, target DistributionTarget) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.staged, target.NodeID)
	return nil
}

func (d *stagedFailureDistributor) Revoke(_ context.Context, _ StoredCertificate, target DistributionTarget) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rolledBack = append(d.rolledBack, target.NodeID)
	delete(d.staged, target.NodeID)
	return d.rollbackErr
}

func TestCoordinatorCleansEverySuccessfullyStagedEdgeBeforeActivation(t *testing.T) {
	for _, test := range []struct {
		name         string
		failStageAt  int
		failReadyAt  int
		oneEdge      bool // a single target: its readiness failing leaves no ready edge
		wantRollback []string
	}{
		{name: "second stage", failStageAt: 2, wantRollback: []string{"edge_a"}},
		{name: "only edge not ready", failReadyAt: 1, oneEdge: true, wantRollback: []string{"edge_b"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
			issuer := &testIssuer{bundle: testBundle(t, []string{"app.example.test"}, now, 24*time.Hour)}
			coordinator, store, _, _ := coordinatorForTest(t, issuer)
			distributor := newStagedFailureDistributor()
			distributor.failStageAt = test.failStageAt
			distributor.failReadyAt = test.failReadyAt
			coordinator.config.Distributor = distributor
			domain := testDomain("app.example.test", StrategyDelegatedDNS01)
			if test.oneEdge {
				domain.EdgeTargets = domain.EdgeTargets[:1]
			}
			_, err := coordinator.Ensure(context.Background(), domain)
			if err == nil {
				t.Fatal("failed pre-activation transition unexpectedly succeeded")
			}
			distributor.mu.Lock()
			gotRollback := append([]string(nil), distributor.rolledBack...)
			remaining := len(distributor.staged)
			distributor.mu.Unlock()
			if strings.Join(gotRollback, ",") != strings.Join(test.wantRollback, ",") {
				t.Fatalf("rollback targets = %v, want %v (err=%v)", gotRollback, test.wantRollback, err)
			}
			if remaining != 0 {
				t.Fatalf("staged targets remain after failure: %d", remaining)
			}
			store.mu.Lock()
			var stored StoredCertificate
			found := false
			for _, candidate := range store.all {
				stored, found = candidate, true
				break
			}
			store.mu.Unlock()
			if !found || stored.State != StateFailed {
				t.Fatalf("failed certificate state = %+v found=%v", stored, found)
			}
		})
	}
}

func TestCoordinatorJoinsPreActivationCompensationFailure(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"app.example.test"}, now, 24*time.Hour)}
	coordinator, _, _, _ := coordinatorForTest(t, issuer)
	distributor := newStagedFailureDistributor()
	distributor.failReadyAt = 1
	distributor.rollbackErr = errors.New("edge cleanup unavailable")
	coordinator.config.Distributor = distributor
	domain := testDomain("app.example.test", StrategyDelegatedDNS01)
	domain.EdgeTargets = domain.EdgeTargets[:1] // no ready edge: the issuance fails and its staged copy is cleaned up
	_, err := coordinator.Ensure(context.Background(), domain)
	if err == nil || !errors.Is(err, ErrCertificateNotReady) || !errors.Is(err, ErrDistributionUnavailable) || !strings.Contains(err.Error(), "edge cleanup unavailable") {
		t.Fatalf("compensation error was not joined: %v", err)
	}
}

func TestCoordinatorRevokesAuthorityAndRetriesDurably(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &revokingTestIssuer{testIssuer: testIssuer{bundle: testBundle(t, []string{"app.example.test"}, now, 24*time.Hour)}}
	coordinator, baseStore, _, _ := coordinatorForTest(t, &issuer.testIssuer)
	// The issuer is swapped after construction so Ensure still uses the
	// ordinary issue implementation while Revoke sees the authority method.
	coordinator.config.Issuer = issuer
	result, err := coordinator.Ensure(context.Background(), testDomain("app.example.test", StrategyDelegatedDNS01))
	if err != nil {
		t.Fatal(err)
	}
	store := &memoryRevocationStore{MemoryStore: baseStore}
	coordinator.config.Store = store
	issuer.revokeErr = errors.New("authority unavailable")
	if _, err := coordinator.Revoke(context.Background(), "dom_001", "operator_requested"); !errors.Is(err, ErrCertificateRevocationUnavailable) {
		t.Fatalf("revocation error = %v", err)
	}
	if issuer.revoked != 1 {
		t.Fatalf("authority revoke calls = %d, want 1", issuer.revoked)
	}
	store.mu.Lock()
	if got := store.all[result.Certificate.Reference[len("tcert_"):]].FailureCode; got != "ca_revocation_pending" {
		t.Fatalf("pending marker = %q", got)
	}
	store.mu.Unlock()
	issuer.revokeErr = nil
	completed, err := coordinator.ReconcileRevocations(context.Background(), 10)
	if err != nil || completed != 1 {
		t.Fatalf("revocation retry = completed %d err %v", completed, err)
	}
	if issuer.revoked != 2 {
		t.Fatalf("authority retry calls = %d, want 2", issuer.revoked)
	}
}

func TestCoordinatorRevocationCancellationPreservesEarlierFailure(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"first.example.test"}, now, 24*time.Hour)}
	coordinator, store, _, _ := coordinatorForTest(t, issuer)
	first, err := coordinator.Ensure(context.Background(), testDomain("first.example.test", StrategyDelegatedDNS01))
	if err != nil {
		t.Fatal(err)
	}
	issuer.bundle = testBundle(t, []string{"second.example.test"}, now, 24*time.Hour)
	secondDomain := testDomain("second.example.test", StrategyDelegatedDNS01)
	secondDomain.ID = "dom_002"
	second, err := coordinator.Ensure(context.Background(), secondDomain)
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	firstCertificate := store.all[first.Certificate.Reference[len("tcert_"):]]
	secondCertificate := store.all[second.Certificate.Reference[len("tcert_"):]]
	store.mu.Unlock()
	firstCertificate.State, secondCertificate.State = StateRevoked, StateRevoked
	firstCertificate.FailureCode, secondCertificate.FailureCode = "ca_revocation_pending", "ca_revocation_pending"
	ledger := &revocationTestLedger{MemoryStore: store, pending: []StoredCertificate{firstCertificate, secondCertificate}}
	coordinator.config.Store = ledger

	ctx, cancel := context.WithCancel(context.Background())
	cause := errors.New("private authority failure")
	revoker := &cancellationRevocationIssuer{cancel: cancel, cause: cause}
	coordinator.config.Issuer = revoker
	completed, err := coordinator.ReconcileRevocations(ctx, 2)
	if completed != 0 || !errors.Is(err, cause) || !errors.Is(err, context.Canceled) {
		t.Fatalf("reconciliation completed=%d err=%v, want original failure and cancellation", completed, err)
	}
	if revoker.calls != 1 || len(ledger.marked) != 1 {
		t.Fatalf("reconciliation continued after cancellation: revoke calls=%d persisted markers=%d", revoker.calls, len(ledger.marked))
	}
}

type failingMarkStore struct {
	*MemoryStore
	err error
}

func (s failingMarkStore) MarkFailed(context.Context, string, string, time.Time) error { return s.err }

func TestCoordinatorDoesNotHideFailurePersistenceErrors(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"app.example.test"}, now, 24*time.Hour)}
	coordinator, store, distributor, _ := coordinatorForTest(t, issuer)
	persistenceErr := errors.New("failure journal unavailable")
	coordinator.config.Store = failingMarkStore{MemoryStore: store, err: persistenceErr}
	distributor.FailAt = "stage"
	_, err := coordinator.Ensure(context.Background(), testDomain("app.example.test", StrategyDelegatedDNS01))
	if !errors.Is(err, ErrDistributionUnavailable) || !errors.Is(err, persistenceErr) {
		t.Fatalf("failure persistence error = %v", err)
	}
}

func TestCoordinatorExpiryAlertsAreIdempotentPerCertificate(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	coordinator, _, _, _ := coordinatorForTest(t, &testIssuer{})
	alerts := &MemoryAlerts{}
	coordinator.config.Alerts = alerts
	domain := testDomain("app.example.test", StrategyDelegatedDNS01)
	certificate := StoredCertificate{DomainID: domain.ID, Hostname: domain.Hostname, State: StateActive, CertificateReference: "tcert_alert_01", CertificateGeneration: 3, ExpiresAt: now.Add(time.Hour)}
	if err := coordinator.alertExpiry(context.Background(), domain, certificate, now); err != nil {
		t.Fatal(err)
	}
	if err := coordinator.alertExpiry(context.Background(), domain, certificate, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	alerts.mu.Lock()
	count := len(alerts.Alerts)
	alerts.mu.Unlock()
	if count != 1 {
		t.Fatalf("expiry alert count = %d, want 1", count)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func registerPreviewAuthorityForTest(store *MemoryStore, domain Domain) Domain {
	domain.PreviewOwnerMachineID = "machine_preview_owner"
	domain.PreviewOwnerSessionID = "session_preview_owner"
	store.mu.Lock()
	store.previewAuthorities[domain.ID] = domain
	store.mu.Unlock()
	return domain
}

func TestPreviewIssuanceSurvivesHeartbeatAndRejectsChangedAuthority(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	for _, kind := range []string{"renewal", "owner_transfer", "domain_change"} {
		t.Run(kind, func(t *testing.T) {
			issuer := &testIssuer{bundle: testBundle(t, []string{"preview-race.example.test"}, now, 60*24*time.Hour)}
			coordinator, store, distributor, _ := coordinatorForTest(t, issuer)
			domain := testDomain("preview-race.example.test", StrategyDelegatedDNS01)
			domain.TunnelID = ""
			domain.TargetKind = TargetPreviewLease
			domain.PreviewID = "preview_race"
			domain.PreviewGeneration = 2
			domain.PreviewState = "active"
			domain.PreviewExpiresAt = now.Add(time.Hour)
			domain = registerPreviewAuthorityForTest(store, domain)
			issuer.onIssue = func(IssueRequest) {
				current := domain
				current.PreviewGeneration++
				current.PreviewExpiresAt = now.Add(2 * time.Hour)
				if kind == "owner_transfer" {
					current.PreviewOwnerSessionID = "session_new_owner"
				}
				if kind == "domain_change" {
					current.Generation++
				}
				store.mu.Lock()
				store.previewAuthorities[domain.ID] = current
				store.mu.Unlock()
			}
			result, err := coordinator.Ensure(context.Background(), domain)
			if len(issuer.seen) != 1 {
				t.Fatalf("CA issuance calls=%d, want1", len(issuer.seen))
			}
			if kind != "renewal" {
				if !errors.Is(err, ErrGenerationConflict) {
					t.Fatalf("changed authority=%v", err)
				}
				if len(store.all) != 0 || len(distributor.Events) != 0 {
					t.Fatal("changed authority persisted or distributed certificate")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !result.Issued || result.Certificate.PreviewGeneration != 3 {
				t.Fatalf("renewed certificate=%+v", result)
			}
			certificate, found, err := store.CurrentPreview(context.Background(), domain.AccountID, domain.ID, domain.PreviewID)
			if err != nil || !found || certificate.PreviewGeneration != 3 || certificate.State != StateActive || !certificate.PreviewExpiresAt.Equal(now.Add(2*time.Hour)) {
				t.Fatalf("authoritative retained certificate=%+v found=%v err=%v", certificate, found, err)
			}
		})
	}
}

// An edge cut off from control times a preview renewal out before activation. The rollback must retire only the staged
// copy: the edge reads a revoke of a preview generation as "the preview ended" and also drops the older generation it is
// serving, leaving the hostname without a certificate (F21-17 recovery, staging 2026-11-13).
func TestPreviewRenewalThatFailsBeforeActivationRetiresInsteadOfRevoking(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"*.preview.example.test"}, now, 60*24*time.Hour)}
	coordinator, store, _, _ := coordinatorForTest(t, issuer)
	distributor := newStagedFailureDistributor()
	distributor.failReadyAt = 1
	coordinator.config.Distributor = distributor
	domain := testDomain("*.preview.example.test", StrategyDelegatedDNS01)
	domain.TunnelID, domain.TargetKind, domain.PreviewID, domain.PreviewGeneration = "", TargetPreviewLease, "preview_001", 6
	domain.PreviewState, domain.PreviewExpiresAt = "active", now.Add(time.Hour)
	domain = registerPreviewAuthorityForTest(store, domain)
	if _, err := coordinator.Ensure(context.Background(), domain); !errors.Is(err, ErrCertificateNotReady) {
		t.Fatalf("ensure error = %v, want not ready", err)
	}
	distributor.mu.Lock()
	defer distributor.mu.Unlock()
	if len(distributor.rolledBack) != 0 {
		t.Fatalf("a failed preview renewal revoked %v; revoke also drops the served older generation", distributor.rolledBack)
	}
	if len(distributor.staged) != 0 {
		t.Fatalf("the staged copy was not retired: %v", distributor.staged)
	}
}

// With two edges, one activated the renewal and the other failed to: only the activated copy is revoked. Revoking the
// edge that still holds the staged copy would also drop the older preview generation it is serving.
func TestPreviewRenewalRevokesOnlyTheEdgesThatActivated(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"*.preview.example.test"}, now, 60*24*time.Hour)}
	coordinator, store, _, _ := coordinatorForTest(t, issuer)
	distributor := newStagedFailureDistributor()
	distributor.failActivateAt = 2
	coordinator.config.Distributor = distributor
	domain := testDomain("*.preview.example.test", StrategyDelegatedDNS01)
	domain.TunnelID, domain.TargetKind, domain.PreviewID, domain.PreviewGeneration = "", TargetPreviewLease, "preview_001", 6
	domain.PreviewState, domain.PreviewExpiresAt = "active", now.Add(time.Hour)
	domain = registerPreviewAuthorityForTest(store, domain)
	if _, err := coordinator.Ensure(context.Background(), domain); !errors.Is(err, ErrDistributionUnavailable) {
		t.Fatalf("ensure error = %v, want distribution unavailable", err)
	}
	distributor.mu.Lock()
	defer distributor.mu.Unlock()
	if strings.Join(distributor.rolledBack, ",") != "edge_a" || len(distributor.staged) != 0 {
		t.Fatalf("revoked=%v staged=%v, want only edge_a (activated) revoked and edge_b's staged copy retired", distributor.rolledBack, distributor.staged)
	}
}

// joinEvents joins distributor events with each run of "ready:" events sorted: edges are waited for in parallel,
// so their order within the run is not defined (every stage precedes it, every activation follows it).
func joinEvents(events []string) string {
	out := append([]string(nil), events...)
	for i := 0; i < len(out); {
		j := i
		for j < len(out) && strings.HasPrefix(out[j], "ready:") {
			j++
		}
		sort.Strings(out[i:j])
		i = max(j, i+1)
	}
	return strings.Join(out, ",")
}
