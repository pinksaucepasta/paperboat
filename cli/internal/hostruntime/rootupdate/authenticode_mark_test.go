package rootupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/releasepolicy"
)

// The signed index's Authenticode mark must survive to the native verifier: signed index -> Release
// (releaseFromIndex, tuf.go) -> the verifier stage() calls with the whole Release (its production
// default, verifyNative at rootupdate.go, forwards release.AuthenticodeSigned to the native signature
// check). A dropped mark silently mis-verifies Windows binaries.
func TestAuthenticodeMarkTravelsFromTheSignedIndexToTheVerifier(t *testing.T) {
	body := []byte("12345")
	sum := sha256.Sum256(body)
	for _, marked := range []bool{false, true} {
		index := releaseindex.Index{
			Version: "2026.11.09.1", ManifestSHA256: strings.Repeat("b", 64), DeploymentPlan: &releasepolicy.Plan{},
			Targets: []releaseindex.Target{{Component: "pb", SHA256: hex.EncodeToString(sum[:]), Length: int64(len(body)), Platform: "windows", Architecture: "amd64", AuthenticodeSigned: marked}},
		}
		release, ok := releaseFromIndex(index)
		if !ok || release.AuthenticodeSigned != marked {
			t.Fatalf("marked=%v: release = %#v ok=%v", marked, release, ok)
		}
		var verified Release
		updater := New(Deps{
			Validate: func(string, string, string) error { return nil },
			Verify: func(_ context.Context, _ string, got Release) error {
				verified = got
				return nil
			},
		})
		staged, err := updater.stage(context.Background(), func() (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(string(body))), nil
		}, release, t.TempDir())
		if err != nil {
			t.Fatalf("marked=%v: stage: %v", marked, err)
		}
		_ = os.Remove(staged)
		if verified != release || verified.AuthenticodeSigned != marked {
			t.Fatalf("marked=%v: verifier saw %#v, want the release from the signed index", marked, verified)
		}
	}
}

// Fetch re-checks that the signed index still names exactly the resolved release (selected != release,
// tuf.go). A mark added after resolve must make that re-check fail, not silently skip the signature
// check the mark would have required.
func TestMarkedAfterResolveFailsTheFetchInsteadOfSkippingTheSignatureCheck(t *testing.T) {
	index := releaseindex.Index{
		Version: "2026.11.09.1", ManifestSHA256: strings.Repeat("b", 64), DeploymentPlan: &releasepolicy.Plan{},
		Targets: []releaseindex.Target{{Component: "pb", SHA256: strings.Repeat("a", 64), Length: 10, Platform: "windows", Architecture: "amd64"}},
	}
	resolved, ok := releaseFromIndex(index)
	if !ok {
		t.Fatal("unmarked index did not resolve")
	}
	index.Targets[0].AuthenticodeSigned = true
	fresh, ok := releaseFromIndex(index)
	if !ok {
		t.Fatal("marked index did not resolve")
	}
	if fresh == resolved {
		t.Fatal("a mark added after resolve was not detected: Fetch would not fail its re-check")
	}
	again, ok := releaseFromIndex(index)
	if !ok || again != fresh {
		t.Fatalf("an unchanged marked release no longer matches itself: %#v vs %#v ok=%v", again, fresh, ok)
	}
}
