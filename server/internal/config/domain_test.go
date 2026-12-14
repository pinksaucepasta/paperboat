package config

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestDomainDerivesPublicNames(t *testing.T) {
	load := func(env map[string]string) Config {
		cfg, err := Load(context.Background(), LoadOptions{LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok }})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	// One domain: the preview and tunnel domain; everything else hangs off it.
	cfg := load(map[string]string{"PAPERBOAT_ENV": "production", "PAPERBOAT_DOMAIN": "example.com"})
	for _, pair := range [][2]string{
		{cfg.Preview.BaseDomain, "example.com"},
		{cfg.Tunnel.BaseDomain, "example.com"},
		{cfg.HTTP.PublicBaseURL, "https://api.example.com"},
		{cfg.HTTP.BrowserLoginOrigin, "https://app.example.com"},
		{cfg.CLIAuth.VerificationURL, "https://app.example.com/cli/authorize"},
		{cfg.CLIAuth.MachinesURL, "https://app.example.com/machines"},
		{cfg.Mail.ConsoleOrigin, "https://app.example.com"},
		{cfg.Mail.SiteURL, ""}, // the preview apex is no marketing site: mail links the console
		{cfg.Mail.From, "Paperboat <noreply@mail.example.com>"},
		{cfg.Mail.AbuseMailbox, ""}, // published to clients: never invented
		{cfg.RuntimeBaseDomain, "runtime.example.com"},
		{cfg.LocalAccessBaseDomain, "local.example.com"},
		{cfg.Certificates.ChallengeZone, "challenges.example.com"},
		{cfg.ReleaseBaseURL, DefaultReleaseBaseURL}, // the official feed in an official image
		{cfg.ReleaseDirectory, ""},
	} {
		if pair[0] != pair[1] {
			t.Errorf("derived %q, want %q", pair[0], pair[1])
		}
	}
	if !slices.Equal(cfg.HTTP.AllowedOrigins, []string{"https://app.example.com"}) {
		t.Errorf("allowed origins %v", cfg.HTTP.AllowedOrigins)
	}
	// app.<preview domain> is a reserved label, so the console may live there.
	if err := cfg.Validate(); err != nil && strings.Contains(err.Error(), "browser_login_origin") {
		t.Errorf("the derived console origin was refused: %v", err)
	}
	for _, label := range []string{"api", "app", "get", "runtime", "local", "challenges"} {
		if !slices.Contains(cfg.Tunnel.ReservedSubdomains, label) {
			t.Errorf("%s is not a reserved tunnel name", label)
		}
	}
	// Production's shape: the API and console on other domains; runtime and local access follow the API's domain.
	over := load(map[string]string{
		"PAPERBOAT_DOMAIN": "example-apps.net", "PAPERBOAT_PUBLIC_BASE_URL": "https://api.example.com",
		"PAPERBOAT_BROWSER_LOGIN_ORIGIN": "https://console.example.org,https://admin.example.com",
	})
	if over.Preview.BaseDomain != "example-apps.net" || over.Tunnel.BaseDomain != "example-apps.net" || over.RuntimeBaseDomain != "runtime.example.com" ||
		over.LocalAccessBaseDomain != "local.example.com" || over.Mail.SiteURL != "https://example.org" ||
		over.CLIAuth.VerificationURL != "https://console.example.org/cli/authorize" ||
		!slices.Equal(over.HTTP.AllowedOrigins, []string{"https://console.example.org", "https://admin.example.com", "https://example.org"}) {
		t.Errorf("overrides not kept: %+v %+v %v", over.Preview, over.Mail, over.HTTP.AllowedOrigins)
	}
	if allowed := load(map[string]string{"PAPERBOAT_DOMAIN": "example.com", "PAPERBOAT_ALLOWED_ORIGINS": "https://only.example.org"}); !slices.Equal(allowed.HTTP.AllowedOrigins, []string{"https://only.example.org"}) {
		t.Errorf("allowed origins override lost: %v", allowed.HTTP.AllowedOrigins)
	}
	// A console on a label customers can take stays refused.
	inside := load(map[string]string{"PAPERBOAT_DOMAIN": "example.com", "PAPERBOAT_BROWSER_LOGIN_ORIGIN": "https://myapp.example.com"})
	if err := inside.Validate(); err == nil || !strings.Contains(err.Error(), "browser_login_origin must not be inside") {
		t.Errorf("a console inside the preview domain was accepted: %v", err)
	}
	if dev := load(nil); dev.HTTP.PublicBaseURL != Default().HTTP.PublicBaseURL || dev.Domain != "" {
		t.Error("no domain must keep the development defaults")
	}
	if missing := load(map[string]string{"PAPERBOAT_ENV": "production"}); missing.Validate() == nil {
		t.Error("production without a domain validated")
	}
}

func TestParentDomainStopsAtPublicSuffixes(t *testing.T) {
	for host, want := range map[string]string{
		"app.example.com":     "example.com",
		"app.example.co.uk":   "example.co.uk",
		"example.co.uk":       "", // the parent is the suffix co.uk
		"x.vercel.app":        "", // a private-section suffix
		"app.example.test":    "example.test",
		"localhost":           "",
		"example.com":         "",
		"deep.app.example.io": "app.example.io",
	} {
		if got := parentDomain(host); got != want {
			t.Errorf("parentDomain(%q) = %q, want %q", host, got, want)
		}
	}
	cfg, err := Load(context.Background(), LoadOptions{LookupEnv: func(k string) (string, bool) {
		v, ok := map[string]string{"PAPERBOAT_ENV": "production", "PAPERBOAT_DOMAIN": "apps-example.test",
			"PAPERBOAT_BROWSER_LOGIN_ORIGIN": "https://example.co.uk"}[k]
		return v, ok
	}})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(cfg.HTTP.AllowedOrigins, "https://co.uk") || cfg.Mail.SiteURL != "" || strings.Contains(cfg.Mail.From, "@mail.co.uk") {
		t.Fatalf("a console under a public suffix leaked the suffix: origins %v, site %q, from %q", cfg.HTTP.AllowedOrigins, cfg.Mail.SiteURL, cfg.Mail.From)
	}
}

func TestParentOriginKeepsPortAndNormalizesHost(t *testing.T) {
	for in, want := range map[string]string{
		"https://app.example.com:8443": "https://example.com:8443",
		"https://App.Example.CO.UK":    "https://example.co.uk",
		"https://app.example.com.":     "https://example.com",
		"http://192.0.2.1":             "http://192.0.2.1",
	} {
		if got := parentOrigin(in); got != want {
			t.Errorf("parentOrigin(%q) = %q, want %q", in, got, want)
		}
	}
}

// The preview and tunnel domains can be set by environment, as production does with its own names; they win over the
// derivation from PAPERBOAT_DOMAIN.
func TestPreviewAndTunnelDomainsCanBeSetByEnvironment(t *testing.T) {
	cfg := loadFixture(t, map[string]string{"PAPERBOAT_DOMAIN": "example.com", "PAPERBOAT_PREVIEW_BASE_DOMAIN": "p.example.net", "PAPERBOAT_TUNNEL_BASE_DOMAIN": "t.example.net"}, nil)
	if cfg.Preview.BaseDomain != "p.example.net" || cfg.Tunnel.BaseDomain != "t.example.net" {
		t.Fatalf("preview %q tunnel %q", cfg.Preview.BaseDomain, cfg.Tunnel.BaseDomain)
	}
	if cfg.HTTP.PublicBaseURL != "https://api.example.com" {
		t.Fatalf("the API name no longer follows PAPERBOAT_DOMAIN: %q", cfg.HTTP.PublicBaseURL)
	}
	cfg = loadFixture(t, map[string]string{"PAPERBOAT_DOMAIN": "example.com", "PAPERBOAT_PREVIEW_BASE_DOMAIN": "p.example.net"}, nil)
	if cfg.Tunnel.BaseDomain != "p.example.net" {
		t.Fatalf("an unset tunnel domain follows the preview domain: %q", cfg.Tunnel.BaseDomain)
	}
}
