package config

import (
	"context"
	"slices"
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
	cfg := load(map[string]string{"PAPERBOAT_ENV": "production", "PAPERBOAT_DOMAIN": "example.com"})
	for _, pair := range [][2]string{
		{cfg.HTTP.PublicBaseURL, "https://api.example.com"},
		{cfg.HTTP.BrowserLoginOrigin, "https://app.example.com"},
		{cfg.CLIAuth.VerificationURL, "https://app.example.com/cli/authorize"},
		{cfg.CLIAuth.MachinesURL, "https://app.example.com/machines"},
		{cfg.Mail.ConsoleOrigin, "https://app.example.com"},
		{cfg.Mail.SiteURL, "https://example.com"},
		{cfg.Mail.From, "Paperboat <noreply@mail.example.com>"},
		{cfg.Mail.AbuseMailbox, ""}, // published to clients: never invented
		{cfg.RuntimeBaseDomain, "runtime.example.com"},
		{cfg.ReleaseBaseURL, "https://get.example.com"},
		{cfg.ReleaseDirectory, "/srv/paperboat-releases/current"},
		{cfg.Preview.BaseDomain, "apps.example.com"},
		{cfg.Tunnel.BaseDomain, "apps.example.com"},
		{cfg.LocalAccessBaseDomain, "local.example.com"},
		{cfg.Certificates.ChallengeZone, "challenges.example.com"},
	} {
		if pair[0] != pair[1] {
			t.Errorf("derived %q, want %q", pair[0], pair[1])
		}
	}
	if !slices.Equal(cfg.HTTP.AllowedOrigins, []string{"https://app.example.com", "https://example.com"}) {
		t.Errorf("allowed origins %v", cfg.HTTP.AllowedOrigins)
	}
	over := load(map[string]string{
		"PAPERBOAT_DOMAIN": "example.com", "PAPERBOAT_PREVIEW_BASE_DOMAIN": "example-apps.net",
		"PAPERBOAT_BROWSER_LOGIN_ORIGIN": "https://console.example.org,https://admin.example.com",
	})
	if over.Preview.BaseDomain != "example-apps.net" || over.Tunnel.BaseDomain != "example-apps.net" || over.Mail.SiteURL != "https://example.org" ||
		over.CLIAuth.VerificationURL != "https://console.example.org/cli/authorize" || over.ReleaseDirectory != "" ||
		!slices.Equal(over.HTTP.AllowedOrigins, []string{"https://console.example.org", "https://admin.example.com", "https://example.org"}) {
		t.Errorf("overrides not kept: %+v %+v %v", over.Preview, over.Mail, over.HTTP.AllowedOrigins)
	}
	if dev := load(nil); dev.HTTP.PublicBaseURL != Default().HTTP.PublicBaseURL || dev.Domain != "" {
		t.Error("no domain must keep the development defaults")
	}
	if missing := load(map[string]string{"PAPERBOAT_ENV": "production"}); missing.Validate() == nil {
		t.Error("production without a domain validated")
	}
}
