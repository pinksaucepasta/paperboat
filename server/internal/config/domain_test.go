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
	// One domain D: tunnels on tunnel.D, everything else beside it.
	cfg := load(map[string]string{"PAPERBOAT_ENV": "production", "PAPERBOAT_DOMAIN": "example.com"})
	for _, pair := range [][2]string{
		{cfg.Tunnel.BaseDomain, "tunnel.example.com"},
		{cfg.HTTP.PublicBaseURL, "https://api.example.com"},
		{cfg.HTTP.BrowserLoginOrigin, "https://app.example.com"},
		{cfg.CLIAuth.VerificationURL, "https://app.example.com/cli/authorize"},
		{cfg.CLIAuth.MachinesURL, "https://app.example.com/machines"},
		{cfg.Mail.ConsoleOrigin, "https://app.example.com"},
		{cfg.HTTP.AdminOrigin, "https://admin.example.com"},
		{cfg.Mail.SiteURL, ""}, // the apex is the operator's own site, never derived into a marketing site: mail links the console
		{cfg.Mail.From, "Paperboat <noreply@mail.example.com>"},
		{cfg.Mail.SupportEmail, ""}, // published to clients: never invented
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
	if !slices.Equal(cfg.HTTP.AllowedOrigins, []string{"https://app.example.com", "https://admin.example.com"}) {
		t.Errorf("allowed origins %v", cfg.HTTP.AllowedOrigins)
	}
	// Nothing derived overlaps: the console and the runtime domain sit outside the tunnel domain.
	if err := cfg.Validate(); err != nil && strings.Contains(err.Error(), "browser_login_origin") {
		t.Errorf("the derived console origin was refused: %v", err)
	}
	for _, label := range []string{"api", "app", "get", "runtime", "local", "challenges"} {
		if !slices.Contains(cfg.Tunnel.ReservedSubdomains, label) {
			t.Errorf("%s is not a reserved tunnel name", label)
		}
	}
	// An official image brings its own local-access domain; the operator's setting still wins.
	DefaultLocalAccessBaseDomain = "shared-local.test"
	defer func() { DefaultLocalAccessBaseDomain = "" }()
	for own, want := range map[string]string{"": "shared-local.test", "home.example.org": "home.example.org"} {
		official := load(map[string]string{"PAPERBOAT_ENV": "production", "PAPERBOAT_DOMAIN": "example.com", "PAPERBOAT_LOCAL_ACCESS_BASE_DOMAIN": own})
		if official.LocalAccessBaseDomain != want || !slices.Equal(official.PublishedSSHEndings(), []string{want}) {
			t.Errorf("official image, setting %q: local access %q, ssh endings %q", own, official.LocalAccessBaseDomain, official.PublishedSSHEndings())
		}
	}
	// It brings its SSH endings too, and no setting takes them away: the operator's own come before them.
	DefaultSSHEndings = "box.test,exampleboat"
	defer func() { DefaultSSHEndings = "" }()
	for own, want := range map[string][]string{"": {"box.test", "exampleboat", "shared-local.test"}, "own.test": {"own.test", "box.test", "exampleboat", "shared-local.test"}, "exampleboat": {"exampleboat", "box.test", "shared-local.test"}} {
		official := load(map[string]string{"PAPERBOAT_ENV": "production", "PAPERBOAT_DOMAIN": "example.com", "PAPERBOAT_SSH_ENDINGS": own})
		if got := official.PublishedSSHEndings(); !slices.Equal(got, want) {
			t.Errorf("official image, setting %q: ssh endings %q, want %q", own, got, want)
		}
	}
	DefaultLocalAccessBaseDomain, DefaultSSHEndings = "", ""
	// Production's shape: the API and console on other domains; runtime and local access follow the API's domain.
	over := load(map[string]string{
		"PAPERBOAT_DOMAIN": "example-apps.net", "PAPERBOAT_PUBLIC_BASE_URL": "https://api.example.com",
		"PAPERBOAT_BROWSER_LOGIN_ORIGIN": "https://console.example.org,https://admin.example.com",
	})
	if over.Tunnel.BaseDomain != "tunnel.example-apps.net" || over.RuntimeBaseDomain != "runtime.example.com" ||
		over.LocalAccessBaseDomain != "local.example.com" || over.Mail.SiteURL != "" ||
		over.CLIAuth.VerificationURL != "https://console.example.org/cli/authorize" ||
		!slices.Equal(over.HTTP.AllowedOrigins, []string{"https://console.example.org", "https://admin.example.com"}) {
		t.Errorf("overrides not kept: %+v %+v %v", over.Tunnel, over.Mail, over.HTTP.AllowedOrigins)
	}
	if allowed := load(map[string]string{"PAPERBOAT_DOMAIN": "example.com", "PAPERBOAT_ALLOWED_ORIGINS": "https://only.example.org"}); !slices.Equal(allowed.HTTP.AllowedOrigins, []string{"https://only.example.org"}) {
		t.Errorf("allowed origins override lost: %v", allowed.HTTP.AllowedOrigins)
	}
	// A console on a label customers can take stays refused.
	inside := load(map[string]string{"PAPERBOAT_DOMAIN": "example.com", "PAPERBOAT_BROWSER_LOGIN_ORIGIN": "https://myapp.tunnel.example.com"})
	if err := inside.Validate(); err == nil || !strings.Contains(err.Error(), "browser_login_origin must not be inside") {
		t.Errorf("a console inside the tunnel domain was accepted: %v", err)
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

// The tunnel domain can be set by environment, as production does with its own name; it wins over the
// derivation from PAPERBOAT_DOMAIN.
func TestTunnelDomainCanBeSetByEnvironment(t *testing.T) {
	cfg := loadFixture(t, map[string]string{"PAPERBOAT_DOMAIN": "example.com", "PAPERBOAT_TUNNEL_BASE_DOMAIN": "t.example.net"}, nil)
	if cfg.Tunnel.BaseDomain != "t.example.net" {
		t.Fatalf("tunnel domain %q", cfg.Tunnel.BaseDomain)
	}
	if cfg.HTTP.PublicBaseURL != "https://api.example.com" {
		t.Fatalf("the API name no longer follows PAPERBOAT_DOMAIN: %q", cfg.HTTP.PublicBaseURL)
	}
}

// A marketing site exists only when the operator sets it: the apex of a self-hoster is their own site.
func TestMarketingSiteIsOnlyEverExplicit(t *testing.T) {
	cfg := loadFixture(t, map[string]string{"PAPERBOAT_DOMAIN": "example.com", "PAPERBOAT_MAIL_SITE_URL": "https://www.example.org", "PAPERBOAT_ALLOWED_ORIGINS": "https://app.example.com,https://www.example.org"}, nil)
	if cfg.Mail.SiteURL != "https://www.example.org" || !slices.Contains(cfg.HTTP.AllowedOrigins, "https://www.example.org") {
		t.Fatalf("site %q origins %v", cfg.Mail.SiteURL, cfg.HTTP.AllowedOrigins)
	}
	derived := loadFixture(t, map[string]string{"PAPERBOAT_DOMAIN": "example.com"}, nil)
	if derived.Mail.SiteURL != "" || slices.Contains(derived.HTTP.AllowedOrigins, "https://example.com") {
		t.Fatalf("the apex was taken for a marketing site: %q %v", derived.Mail.SiteURL, derived.HTTP.AllowedOrigins)
	}
}

// The SSH endings keep their configured order (the first is shown), always include the local access domain, and an unsafe
// one stops the server: clients would hand its hosts to the managed SSH configuration.
func TestSSHEndingsAreOrderedAndChecked(t *testing.T) {
	base := map[string]string{"PAPERBOAT_ENV": "production", "PAPERBOAT_DOMAIN": "example.com"}
	with := func(endings string) Config {
		env := map[string]string{"PAPERBOAT_SSH_ENDINGS": endings}
		for name, value := range base {
			env[name] = value
		}
		return loadFixture(t, env, nil)
	}
	refused := func(c Config) bool { return strings.Contains(c.Validate().Error(), "ssh_endings") }
	for endings, want := range map[string][]string{
		"":                           {"local.example.com"},
		"box.test, exampleboat":      {"box.test", "exampleboat", "local.example.com"},
		"local.example.com,box.test": {"local.example.com", "box.test"},
	} {
		cfg := with(endings)
		if got := cfg.PublishedSSHEndings(); !slices.Equal(got, want) || refused(cfg) {
			t.Errorf("%q: published %q, want %q (%v)", endings, got, want, cfg.Validate())
		}
	}
	for _, endings := range []string{"com", "co.uk", "local", "Box.test", "example.com", "a.local.example.com", "*.test", "box.test,box.test"} {
		cfg := with(endings)
		if !refused(cfg) || cfg.ValidateClientDiscovery() == nil {
			t.Errorf("%q was accepted", endings)
		}
	}
}

// Both addresses stand in the install lines people paste into a shell.
func TestAnAddressThatIsNotSafeInAnInstallLineIsRefused(t *testing.T) {
	for _, bad := range []string{"https://a.example.com;id", "https://a$(id).example.com", "https://a.example.com\u2019"} {
		cfg := Default()
		cfg.HTTP.PublicBaseURL, cfg.ReleaseBaseURL = bad, bad
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "http.public_base_url") || !strings.Contains(err.Error(), "release_base_url") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	cfg := Default()
	cfg.HTTP.PublicBaseURL, cfg.ReleaseBaseURL = "https://[2001:db8::1]:8443", "https://get.example.com:8443"
	if err := cfg.Validate(); err != nil && (strings.Contains(err.Error(), "public_base_url") || strings.Contains(err.Error(), "release_base_url")) {
		t.Error(err)
	}
}
