package rootupdate

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/releasepolicy"
)

// Ported from the deleted workerupdate package: the same eligibility rules now live in TUFSource here.

type deferralFunc func(context.Context) (releasepolicy.Deferral, bool, error)

func (f deferralFunc) CurrentDeferral(ctx context.Context) (releasepolicy.Deferral, bool, error) {
	return f(ctx)
}

func noDeferral(context.Context) (releasepolicy.Deferral, bool, error) {
	return releasepolicy.Deferral{}, false, nil
}

func TestActiveVersionPermittedEnforcesSignedRevocations(t *testing.T) {
	index := releaseindex.Index{Version: "2026.08.27.56"}
	if !activeVersionPermitted(index, "2026.08.27.55") {
		t.Fatal("unrevoked previous release was rejected")
	}
	index.RevokedVersions = []string{"2026.08.27.55"}
	if activeVersionPermitted(index, "2026.08.27.55") {
		t.Fatal("explicitly revoked release was accepted")
	}
	index.RevokedVersions = nil
	index.MinimumVersion = "2026.08.27.56"
	if activeVersionPermitted(index, "2026.08.27.55") {
		t.Fatal("release below signed minimum was accepted")
	}
	index.MinimumVersion = ""
	index.Revoked = true
	if activeVersionPermitted(index, index.Version) {
		t.Fatal("revoked current release was accepted")
	}
}

func TestCurrentRevokedReleaseRemainsIdentifiableButNotActivatable(t *testing.T) {
	plan, err := releasepolicy.Default("2026.08.27.56", strings.Repeat("b", 64), 1, "security", "revoked-test", []releasepolicy.PlatformTarget{{Platform: "linux", Architecture: "amd64"}})
	if err != nil {
		t.Fatal(err)
	}
	index := releaseindex.Index{
		Version: "2026.08.27.56", Revoked: true, ManifestSHA256: strings.Repeat("b", 64),
		DeploymentPlan: &plan,
		Targets:        []releaseindex.Target{{Component: "pb", SHA256: strings.Repeat("a", 64), Length: 10, Platform: "linux", Architecture: "amd64"}},
		HostdAPIMin:    1, HostdAPIMax: 1, RuntimeAPIMin: 1, RuntimeAPIMax: 1,
	}
	release, ok := releaseFromIndex(index)
	if !ok || release.Version != index.Version {
		t.Fatalf("release=%+v ok=%v", release, ok)
	}
	if activeVersionPermitted(index, release.Version) {
		t.Fatal("revoked current release was activatable")
	}
}

func TestTUFSourceRequiresADeferralSource(t *testing.T) {
	index, now := validEligibilityIndex(t)
	source := TUFSource{MachineID: "machine_1"}
	if _, err := source.eligible(context.Background(), index, now, true); !errors.Is(err, ErrDeferralUnavailable) {
		t.Fatalf("missing durable deferral err=%v", err)
	}
	source.Deferral = deferralFunc(noDeferral)
	if _, err := source.eligible(context.Background(), index, now, true); err != nil {
		t.Fatalf("no deferral err=%v", err)
	}
}

// A deferral store that cannot be read or trusted (another account's file, a failed ownership check) is not "no
// deferral": the release is not eligible and the error says why (audit C #9).
func TestTUFSourceFailsClosedWhenTheDeferralStoreErrors(t *testing.T) {
	index, now := validEligibilityIndex(t)
	unsafe := errors.New("release eligibility path is unsafe")
	source := TUFSource{
		MachineID: "machine_1",
		Deferral: deferralFunc(func(context.Context) (releasepolicy.Deferral, bool, error) {
			return releasepolicy.Deferral{}, false, unsafe
		}),
	}
	eligible, err := source.eligible(context.Background(), index, now, true)
	if eligible || !errors.Is(err, ErrDeferralUnavailable) || !errors.Is(err, unsafe) {
		t.Fatalf("eligible=%v err=%v, want not eligible with the store's error", eligible, err)
	}
}

func validEligibilityIndex(t *testing.T) (releaseindex.Index, time.Time) {
	t.Helper()
	now := time.Date(2026, 8, 31, 15, 0, 0, 0, time.UTC)
	manifest := strings.Repeat("a", 64)
	plan, err := releasepolicy.Default("2026.08.31.1", manifest, 1, "routine", "worker-test-seed", []releasepolicy.PlatformTarget{{Platform: "linux", Architecture: "amd64"}})
	if err != nil {
		t.Fatal(err)
	}
	planDigest, err := plan.PlanSHA256()
	if err != nil {
		t.Fatal(err)
	}
	asset := releaseindex.AssetName("linux", "amd64")
	return releaseindex.Index{
		Schema: releaseindex.SchemaV1, ReleaseID: "rel_" + plan.Version, Version: plan.Version, Channel: "stable", Severity: "routine",
		CreatedAt: now.Add(-3 * time.Hour), Platform: "linux", Architecture: "amd64", BinaryFormat: "elf",
		Targets:     []releaseindex.Target{{Component: "pb", TargetPath: asset, AssetName: asset, Repository: "example/paperboat-cli", DownloadURL: "https://github.com/example/paperboat-cli/releases/download/" + plan.Version + "/" + asset, SHA256: strings.Repeat("b", 64), Length: 1, Platform: "linux", Architecture: "amd64", BinaryFormat: "elf"}},
		HostdAPIMin: 1, HostdAPIMax: 2, RuntimeAPIMin: 1, RuntimeAPIMax: 2, RolloutPolicyRevision: plan.PolicyRevision,
		ManifestSHA256: manifest, DeploymentPlanSHA256: planDigest, DeploymentPlan: &plan,
	}, now
}

// A deferral granted for release N is not an error for release N+1: `pb update check` and the automatic check judge the new release
// on its own (F14-09). A deferral for the same version bound to another plan still fails closed.
func TestTUFSourceIgnoresADeferralGrantedForAnOlderRelease(t *testing.T) {
	index, now := validEligibilityIndex(t)
	older, err := releasepolicy.Default("2026.08.30.1", strings.Repeat("d", 64), 1, "routine", "worker-test-seed", []releasepolicy.PlatformTarget{{Platform: "linux", Architecture: "amd64"}})
	if err != nil {
		t.Fatal(err)
	}
	granted, err := older.GrantDeferral(releasepolicy.DeferralRequest{Version: older.Version, RequestedSecs: 3600, Reason: "maintenance"}, now.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	source := TUFSource{
		MachineID: "machine_1",
		Deferral:  deferralFunc(func(context.Context) (releasepolicy.Deferral, bool, error) { return granted, true, nil }),
	}
	if _, err := source.eligible(context.Background(), index, now, true); err != nil {
		t.Fatalf("a deferral for an older release failed the check of the new one: %v", err)
	}
	sameVersion := granted
	sameVersion.Version = index.Version
	source.Deferral = deferralFunc(func(context.Context) (releasepolicy.Deferral, bool, error) { return sameVersion, true, nil })
	if _, err := source.eligible(context.Background(), index, now, true); !errors.Is(err, ErrDeferralUnavailable) {
		t.Fatalf("a grant bound to another plan of this version must fail closed: %v", err)
	}
}

// A machine whose clock is four hours behind a release created three hours before the real clock sees that release as
// created in its future. The release is refused as invalid, so nothing is selected to stage or install.
func TestTUFSourceRefusesReleaseWhenMachineClockIsFarBehind(t *testing.T) {
	index, now := validEligibilityIndex(t)
	behind := now.Add(-4 * time.Hour)
	source := TUFSource{MachineID: "machine_1", Now: func() time.Time { return behind }, Deferral: deferralFunc(noDeferral)}
	for _, bypassCohort := range []bool{false, true} {
		eligible, err := source.eligible(context.Background(), index, source.now(), bypassCohort)
		if eligible || !errors.Is(err, ErrInvalidRelease) {
			t.Fatalf("bypassCohort=%v: eligible=%v err=%v", bypassCohort, eligible, err)
		}
	}
}
