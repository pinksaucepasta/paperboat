//go:build windows

package hostinstall

import (
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// A prepared official update over a canary or dev install must carry a descriptor Validate accepts.
func TestPreparedWindowsUpdateOverCustomInstallGetsADescriptor(t *testing.T) {
	previousRelease := buildinfo.DefaultReleaseURL
	t.Cleanup(func() { buildinfo.DefaultReleaseURL = previousRelease })
	buildinfo.DefaultReleaseURL = "https://releases.example.test/downloads/"
	custom := installsource.Source{Version: "2026.12.02.1-canary", Platform: "windows", Architecture: runtime.GOARCH, Distribution: installsource.Custom}
	official := installsource.Source{Version: "2026.12.05.2", Platform: "windows", Architecture: runtime.GOARCH, Distribution: installsource.Official}
	previous := WindowsRuntimeConfig{Source: custom, StateRoot: `C:\Users\tester\.paperboat`}
	request := preparedWindowsRequest(previous, "S-1-5-21-1-2-3-1001", `C:\pb.exe`, official, false, WindowsRollbackIdentity{Source: custom})
	if err := bootstrap.VerifyArtifactTarget(request.Artifact); err != nil || request.Artifact.Platform != "windows" || request.Artifact.Version != official.Version {
		t.Fatalf("descriptor = %+v (%v)", request.Artifact, err)
	}
}
