package app

import (
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

// A server connects GitHub in one way: through its app, or with access tokens.
func TestGitHubFeatures(t *testing.T) {
	has := func(cfg config.Config) [2]bool {
		features := connected(cfg, false)
		return [2]bool{slices.Contains(features, serverfeature.GitHub), slices.Contains(features, serverfeature.GitHubToken)}
	}
	cfg := config.Default()
	if got := has(cfg); got != [2]bool{false, true} {
		t.Fatalf("without an app = %v", got)
	}
	cfg.GitHub.AppID, cfg.Secrets.GitHubClientID = "1", "client"
	if got := has(cfg); got != [2]bool{true, false} {
		t.Fatalf("with an app = %v", got)
	}
}
