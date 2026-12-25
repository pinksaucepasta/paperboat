package tunnelcert

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type workspaceSource struct {
	bundle CertificateBundle
	err    error
	calls  int
}

func (s *workspaceSource) WorkspaceCertificate(context.Context, string, string) (CertificateBundle, error) {
	s.calls++
	if s.err != nil {
		return CertificateBundle{}, s.err
	}
	return cloneCertificateBundle(s.bundle), nil
}

// A hostname under a workspace domain stores and distributes the domain's wildcard certificate instead of
// ordering its own; a renewal waits until the domain holds a newer certificate.
func TestCoordinatorHostnameUnderWorkspaceDomainReusesItsCertificate(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"app.example.test"}, now, 60*24*time.Hour)}
	coordinator, store, distributor, _ := coordinatorForTest(t, issuer)
	source := &workspaceSource{err: ErrWorkspaceCertificatePending}
	coordinator.config.WorkspaceCertificates = source
	domain := testDomain("app.example.test", StrategyDelegatedDNS01)
	domain.WorkspaceDomainID = "wsd_0123456789ab"

	if _, err := coordinator.Ensure(context.Background(), domain); !errors.Is(err, ErrWorkspaceCertificatePending) || !errors.Is(err, ErrCertificateNotReady) {
		t.Fatalf("before the domain's certificate exists: %v", err)
	}
	wildcard := testBundle(t, []string{"*.example.test", "example.test"}, now, 60*24*time.Hour)
	source.bundle, source.err = wildcard, nil
	first, err := coordinator.Ensure(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}
	if len(issuer.seen) != 0 || source.calls != 2 || first.Certificate.State != StateActive || len(distributor.Events) == 0 {
		t.Fatalf("issuer calls=%d source calls=%d result=%+v events=%v", len(issuer.seen), source.calls, first, distributor.Events)
	}
	stored, ok, err := store.Current(context.Background(), domain.ID)
	if err != nil || !ok || stored.Hostname != "app.example.test" {
		t.Fatalf("stored = %+v %v %v", stored, ok, err)
	}

	// Renewal due, but the domain still holds the same certificate: wait instead of re-staging it.
	domain.CertificateReference, domain.RenewalDue = first.Certificate.Reference, true
	if _, err := coordinator.Ensure(context.Background(), domain); !errors.Is(err, ErrWorkspaceCertificatePending) {
		t.Fatalf("renewal without a newer domain certificate: %v", err)
	}
	source.bundle = testBundle(t, []string{"*.example.test", "example.test"}, now, 80*24*time.Hour)
	second, err := coordinator.Ensure(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}
	if second.Certificate.CertificateGeneration != first.Certificate.CertificateGeneration+1 || len(issuer.seen) != 0 {
		t.Fatalf("renewal = %+v issuer calls=%d", second, len(issuer.seen))
	}
}

// A workspace-backed domain whose first certificate (the workspace wildcard) was activated but never recorded is
// adopted on the next pass, and re-staged after a generation bump, instead of waiting as pending for the next
// wildcard renewal weeks later.
func TestCoordinatorWorkspaceDomainRecoversUnrecordedFirstCertificate(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"app.example.test"}, now, 60*24*time.Hour)}
	coordinator, _, _, _ := coordinatorForTest(t, issuer)
	coordinator.config.WorkspaceCertificates = &workspaceSource{bundle: testBundle(t, []string{"*.example.test", "example.test"}, now, 60*24*time.Hour)}
	domain := testDomain("app.example.test", StrategyDelegatedDNS01)
	domain.WorkspaceDomainID = "wsd_0123456789ab"
	first, err := coordinator.Ensure(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}
	adopted, err := coordinator.Ensure(context.Background(), domain)
	if err != nil || !adopted.Issued || adopted.Certificate.Reference != first.Certificate.Reference {
		t.Fatalf("next pass for the unrecorded wildcard = %+v, %v; want it adopted", adopted, err)
	}
	domain.Generation++
	restaged, err := coordinator.Ensure(context.Background(), domain)
	if err != nil || !restaged.Issued || restaged.Certificate.Reference == first.Certificate.Reference || len(issuer.seen) != 0 {
		t.Fatalf("after a generation bump = %+v, %v, issuer calls %d; want the wildcard re-staged, no order", restaged, err, len(issuer.seen))
	}
}

// A hostname that moved to another route while its certificate was being staged leaves that attempt under the former
// route; the next pass finishes with the same certificate instead of refusing it for good.
func TestCoordinatorFinishesTheAttemptOfAHostnameThatChangedRoute(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	issuer := &testIssuer{bundle: testBundle(t, []string{"app.example.test"}, now, 60*24*time.Hour)}
	coordinator, _, distributor, _ := coordinatorForTest(t, issuer)
	domain := testDomain("app.example.test", StrategyDelegatedDNS01)
	domain.RouteID = "rte_former"
	distributor.FailAt = "stage"
	if _, err := coordinator.Ensure(context.Background(), domain); err == nil {
		t.Fatal("staging was meant to fail")
	}
	distributor.FailAt = ""
	domain.RouteID = "rte_next"
	domain.Generation++
	result, err := coordinator.Ensure(context.Background(), domain)
	if err != nil || !result.Issued || len(issuer.seen) != 1 {
		t.Fatalf("after the move = %+v, %v, issuer calls %d; want the same certificate finished", result, err, len(issuer.seen))
	}
}

func TestWorkspaceChallengeTargetDependsOnWorkspaceAndHostnameOnly(t *testing.T) {
	a, err := WorkspaceChallengeTarget("account:usr_1", "dev.example.com", "challenges.example.test")
	if err != nil {
		t.Fatal(err)
	}
	again, _ := WorkspaceChallengeTarget("account:usr_1", "dev.example.com", "challenges.example.test")
	other, _ := WorkspaceChallengeTarget("team:acme", "dev.example.com", "challenges.example.test")
	if a != again || a == other || !strings.HasPrefix(a, "dev.example.com.") || len(a) != len("dev.example.com.")+20+len(".challenges.example.test") {
		t.Fatalf("targets %q %q %q", a, again, other)
	}
	otherHost, _ := WorkspaceChallengeTarget("account:usr_1", "web.example.com", "challenges.example.test")
	if strings.TrimPrefix(otherHost, "web.example.com.") == strings.TrimPrefix(a, "dev.example.com.") {
		t.Fatalf("hash label does not depend on the hostname: %q %q", a, otherHost)
	}
	// A hostname too long to sit before the hash keeps only the hash label, still within 253.
	long := strings.Repeat(strings.Repeat("a", 60)+".", 3) + strings.Repeat("b", 48) + ".example.com"
	short, err := WorkspaceChallengeTarget("account:usr_1", long, "challenges.example.test")
	if err != nil || len(short) != 20+len(".challenges.example.test") {
		t.Fatalf("long hostname target %q, %v", short, err)
	}
	viaDomain, err := DelegatedChallengeTargetForDomain(Domain{ID: "wsd_x", AccountID: "usr_1", TargetKind: TargetWorkspaceDomain, Hostname: "*.dev.example.com", ChallengeReference: "account:usr_1"}, "challenges.example.test")
	if err != nil || viaDomain != a {
		t.Fatalf("issuance target %q (%v), want the shown record %q", viaDomain, err, a)
	}
}
