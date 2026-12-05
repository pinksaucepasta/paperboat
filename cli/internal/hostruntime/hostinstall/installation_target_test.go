//go:build linux || darwin || windows

package hostinstall

import (
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

func TestInstallationUpdateOriginIsIndependentAndCustomHasNoSource(t *testing.T) {
	previousServer, previousRelease := buildinfo.DefaultServerURL, buildinfo.DefaultReleaseURL
	t.Cleanup(func() { buildinfo.DefaultServerURL, buildinfo.DefaultReleaseURL = previousServer, previousRelease })
	buildinfo.DefaultServerURL = "https://private-control.example.test"
	buildinfo.DefaultReleaseURL = "https://releases.example.test/downloads/"
	source := installsource.Source{Version: "2026.10.14.1", Platform: runtime.GOOS, Architecture: runtime.GOARCH, Distribution: installsource.Official}
	target := InstallationTarget(source)
	if target.RepositoryURL != "https://releases.example.test/downloads/tuf" || bootstrap.VerifyArtifactTarget(target) != nil {
		t.Fatalf("official update target=%+v", target)
	}
	source.Distribution = installsource.Custom
	if target := InstallationTarget(source); target != (bootstrap.ArtifactTarget{}) {
		t.Fatalf("custom build retained an update target: %+v", target)
	}
}

// An Official build installed over a Custom one (which stored an empty target) must carry its own verifiable target:
// reusing the stored one with only the version filled in is what failed on Windows test machine (2026-11-19).
func TestInstallationTargetOfOfficialSourceVerifiesWhereTheCustomOneDoesNot(t *testing.T) {
	previousServer, previousRelease := buildinfo.DefaultServerURL, buildinfo.DefaultReleaseURL
	t.Cleanup(func() { buildinfo.DefaultServerURL, buildinfo.DefaultReleaseURL = previousServer, previousRelease })
	buildinfo.DefaultServerURL = "https://private-control.example.test"
	buildinfo.DefaultReleaseURL = "https://releases.example.test/downloads/"
	custom := bootstrap.ArtifactTarget{Version: "2026.11.19.0"}
	if bootstrap.VerifyArtifactTarget(custom) == nil {
		t.Fatal("an artifact rebuilt from a custom install's empty target verified")
	}
	official := installsource.Source{Version: "2026.11.19.0", Platform: runtime.GOOS, Architecture: runtime.GOARCH, Distribution: installsource.Official}
	if err := bootstrap.VerifyArtifactTarget(InstallationTarget(official)); err != nil {
		t.Fatalf("official target: %v", err)
	}
}

// An official build over a canary or dev install (no descriptor) gets its own; over an official one only the version moves.
func TestRetargetInstallationGivesOfficialBuildsADescriptor(t *testing.T) {
	previousRelease := buildinfo.DefaultReleaseURL
	t.Cleanup(func() { buildinfo.DefaultReleaseURL = previousRelease })
	buildinfo.DefaultReleaseURL = "https://releases.example.test/downloads/"
	official := installsource.Source{Version: "2026.12.05.2", Platform: runtime.GOOS, Architecture: runtime.GOARCH, Distribution: installsource.Official}
	fresh := RetargetInstallation(bootstrap.ArtifactTarget{}, official)
	if err := bootstrap.VerifyArtifactTarget(fresh); err != nil || fresh.Platform != runtime.GOOS || fresh.Version != official.Version {
		t.Fatalf("over a custom install: %+v (%v)", fresh, err)
	}
	kept := fresh
	kept.RepositoryURL = "https://other.example.test/releases/"
	official.Version = "2026.12.06.1"
	moved := RetargetInstallation(kept, official)
	if moved.RepositoryURL != kept.RepositoryURL || moved.Version != official.Version || bootstrap.VerifyArtifactTarget(moved) != nil {
		t.Fatalf("over an official install: %+v", moved)
	}
}
