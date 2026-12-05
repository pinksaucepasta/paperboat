//go:build !e2etest

package releaseindex

import "testing"

// Without the e2etest tag only GitHub release assets are accepted; the e2e suite's local artifact server is not.
func TestReleaseBuildAcceptsOnlyGitHubAssets(t *testing.T) {
	if DownloadHost != "github.com" {
		t.Fatalf("DownloadHost=%q", DownloadHost)
	}
	repo, version, asset := "pinksaucepasta/paperboat", "2026.12.06.2", "pb-linux-amd64"
	if !ValidDownloadURL("https://github.com/"+repo+"/releases/download/"+version+"/"+asset, repo, version, asset) {
		t.Fatal("GitHub asset refused")
	}
	for _, host := range []string{"example.test:8443", "github.com:443", "172.17.0.1:9443", "github.com.example.test"} {
		if ValidDownloadURL("https://"+host+"/"+repo+"/releases/download/"+version+"/"+asset, repo, version, asset) {
			t.Errorf("asset on %s accepted", host)
		}
	}
}
