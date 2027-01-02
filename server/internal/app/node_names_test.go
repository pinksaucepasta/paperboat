package app

import (
	"context"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// Global nodes are named beside the API host, never under a domain users' names live in.
func TestInfrastructureDomainIsTheAPIHostsDomain(t *testing.T) {
	for url, want := range map[string]string{
		"https://api.infra.test": "infra.test", "https://API.infra.test:8443": "infra.test", "https://infra.test": "",
		"https://127.0.0.1": "", "https://localhost:1": "", "https://api.tunnels.test": "", "https://api.runtime.test": "",
	} {
		cfg := config.Config{RuntimeBaseDomain: "runtime.test"}
		cfg.HTTP.PublicBaseURL, cfg.Tunnel.BaseDomain = url, "tunnels.test"
		if got := infrastructureDomain(cfg); got != want {
			t.Errorf("%s: %q, want %q", url, got, want)
		}
		cfg.Certificates.Enabled, cfg.Secrets.CertificateDNSSettings = true, `{"api_token":"t"}`
		if newNodeNames(nil, cfg, nil) != nil {
			t.Errorf("%s: named without ManageEdgeWildcards", url)
		}
		cfg.Certificates.ManageEdgeWildcards = true
		if names := newNodeNames(nil, cfg, nil); (names != nil) != (want != "") {
			t.Errorf("%s: names %v", url, names)
		}
	}
}

// A one-domain install (only PAPERBOAT_DOMAIN) names its global nodes beside the API host, under the domain itself:
// tunnels and runtimes live under tunnel.D and runtime.D, so D is free of users' names.
func TestOneDomainInstallPublishesNodeNamesUnderTheDomain(t *testing.T) {
	env := map[string]string{"PAPERBOAT_DOMAIN": "example.test", "PAPERBOAT_CERTIFICATES_MANAGE_EDGE_WILDCARDS": "true", "PAPERBOAT_CERTIFICATES_ENABLED": "true", "PAPERBOAT_CERTIFICATES_DNS_SETTINGS": `{"api_token":"t"}`}
	cfg, err := config.Load(context.Background(), config.LoadOptions{LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok }})
	if err != nil {
		t.Fatal(err)
	}
	if got := infrastructureDomain(cfg); got != "example.test" {
		t.Fatalf("infrastructure domain %q, want example.test (tunnels %q, runtime %q)", got, cfg.Tunnel.BaseDomain, cfg.RuntimeBaseDomain)
	}
	names := newNodeNames(nil, cfg, nil)
	if names == nil || names.Domain != "example.test" {
		t.Fatalf("node names %+v, want published under example.test", names)
	}
	if names.LocalDomain != "local.example.test" {
		t.Errorf("local-access records under %q", names.LocalDomain)
	}
	cfg.HTTP.AdminOrigin = "https://panel.elsewhere.test"
	if got := installationNames(cfg)[installation.Admin]; got != "panel.elsewhere.test" {
		t.Errorf("the admin panel's record is %q", got)
	}
	elsewhere := cfg
	elsewhere.HTTP.PublicBaseURL = "https://example.net" // nothing of ours beside it
	if got := infrastructureDomain(elsewhere); got != "example.test" {
		t.Errorf("with the API at the top of a domain the other names are under %q", got)
	}
	cfg.StorageHost = "files.elsewhere.test"
	if got := installationNames(cfg)[installation.Storage]; got != "files.elsewhere.test" {
		t.Errorf("the file storage's record is %q", got)
	}
	cfg.LocalAccessBaseDomain = "home.elsewhere.test"
	if other := newNodeNames(nil, cfg, nil); other.LocalDomain != "home.elsewhere.test" {
		t.Errorf("the owner's own local-access domain gets its records under %q", other.LocalDomain)
	}
	releases, shared := config.DefaultReleaseBaseURL, config.DefaultLocalAccessBaseDomain
	t.Cleanup(func() { config.DefaultReleaseBaseURL, config.DefaultLocalAccessBaseDomain = releases, shared })
	// The download name and the shared local-access domain belong to the installation that official images come from, not to one
	// whose owner serves releases at the same name of their own domain.
	config.DefaultLocalAccessBaseDomain = "shared-local.test"
	cfg.LocalAccessBaseDomain, cfg.ReleaseBaseURL = "shared-local.test", "https://get.example.test"
	if other := newNodeNames(nil, cfg, nil); other.ReleaseName != "" || other.LocalDomain != "" {
		t.Errorf("a self-hosted server publishes %q and %q", other.ReleaseName, other.LocalDomain)
	}
	config.DefaultReleaseBaseURL = "https://get.example.test"
	if ours := newNodeNames(nil, cfg, nil); ours.ReleaseName != "get.example.test" || ours.LocalDomain != "shared-local.test" {
		t.Errorf("download name %q, local-access records under %q", ours.ReleaseName, ours.LocalDomain)
	}
	for _, own := range []string{"api", "app", "admin", "s3", "get", "errors", "status", "www", "docs", "mail", "tunnel", "runtime", "local", "challenges"} {
		if !slices.Contains(names.Reserved, own) {
			t.Errorf("a node may take the name %s.example.test", own)
		}
	}
}
