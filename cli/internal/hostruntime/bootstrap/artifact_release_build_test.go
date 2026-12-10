//go:build !e2etest

package bootstrap

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"testing"
)

// A build without the e2etest tag downloads only from GitHub: the end-to-end suite's local artifact server is refused
// before any request is sent. (It verifies against tufroot.TrustedRoot, the committed root: tufroot's own tests.)
func TestReleaseBuildRefusesE2ESeam(t *testing.T) {
	digest := sha256.Sum256([]byte("x"))
	sent := false
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { sent = true; return nil, errors.New("sent") })}
	for _, raw := range []string{"https://example.test:8443/owner/repo/releases/download/2026.12.06.2/pb-linux-amd64", "https://172.17.0.1:9443/owner/repo/releases/download/2026.12.06.2/pb-linux-amd64"} {
		if _, err := downloadVerifiedGitHubAsset(context.Background(), client, raw, t.TempDir(), "pb-linux-amd64", 1, digest[:]); !errors.Is(err, ErrArtifactMismatch) {
			t.Errorf("%s: err=%v, want ErrArtifactMismatch", raw, err)
		}
	}
	if sent {
		t.Fatal("a request reached a non-GitHub artifact host")
	}
}
