package app

import (
	"context"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// Global nodes are named beside the API host, never under a domain users' names live in.
func TestInfrastructureDomainIsTheAPIHostsDomain(t *testing.T) {
	for url, want := range map[string]string{
		"https://api.infra.test": "infra.test", "https://API.infra.test:8443": "infra.test", "https://infra.test": "",
		"https://127.0.0.1": "", "https://localhost:1": "", "https://api.previews.test": "", "https://api.runtime.test": "",
	} {
		cfg := config.Config{RuntimeBaseDomain: "runtime.test"}
		cfg.HTTP.PublicBaseURL, cfg.Preview.BaseDomain = url, "previews.test"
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
// previews and runtimes live under preview.D and runtime.D, so D is free of users' names.
func TestOneDomainInstallPublishesNodeNamesUnderTheDomain(t *testing.T) {
	env := map[string]string{"PAPERBOAT_DOMAIN": "example.test", "PAPERBOAT_CERTIFICATES_MANAGE_EDGE_WILDCARDS": "true", "PAPERBOAT_CERTIFICATES_ENABLED": "true", "PAPERBOAT_CERTIFICATES_DNS_SETTINGS": `{"api_token":"t"}`}
	cfg, err := config.Load(context.Background(), config.LoadOptions{LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok }})
	if err != nil {
		t.Fatal(err)
	}
	if got := infrastructureDomain(cfg); got != "example.test" {
		t.Fatalf("infrastructure domain %q, want example.test (previews %q, runtime %q)", got, cfg.Preview.BaseDomain, cfg.RuntimeBaseDomain)
	}
	names := newNodeNames(nil, cfg, nil)
	if names == nil || names.Domain != "example.test" {
		t.Fatalf("node names %+v, want published under example.test", names)
	}
}
