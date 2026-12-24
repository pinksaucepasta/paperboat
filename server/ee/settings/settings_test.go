package settings

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

func load(t *testing.T, file string, env, files map[string]string) (config.Config, error) {
	t.Helper()
	path := ""
	if file != "" {
		path = "config.json"
	}
	return config.Load(t.Context(), config.LoadOptions{
		FilePath:  path,
		LookupEnv: func(name string) (string, bool) { v, ok := env[name]; return v, ok },
		ReadFile: func(name string) ([]byte, error) {
			if name == "config.json" {
				return []byte(file), nil
			}
			if v, ok := files[name]; ok {
				return []byte(v), nil
			}
			return nil, errors.New("no such file: " + name)
		},
		Extension: New(),
	})
}

func TestSettingsComeFromTheOneFileAndEnvironment(t *testing.T) {
	file := `{"environment":"test","business":{"sso_exempt_max":3,"stripe_tax":true},"providers":{"github":{"base_url":"https://github.example.test"}},"secrets":{"stripe_api_key":"from-file"}}`
	cfg, err := load(t, file, map[string]string{
		"PAPERBOAT_WORKOS_API_KEY_FILE": "/run/key", "PAPERBOAT_WORKOS_CLIENT_ID": "client_test", "PAPERBOAT_WORKOS_ACTIONS_SECRET": "actions",
		"PAPERBOAT_STRIPE_WEBHOOK_SECRET":                   "whsec",
		"PAPERBOAT_STRIPE_PERSONAL_PORTAL_CONFIGURATION_ID": "bpc_personal", "PAPERBOAT_STRIPE_TEAM_PORTAL_CONFIGURATION_ID": "bpc_team",
	}, map[string]string{"/run/key": "sk_file\n"})
	if err != nil {
		t.Fatal(err)
	}
	s := Of(cfg)
	want := Secrets{WorkOSAPIKey: "sk_file", WorkOSClientID: "client_test", WorkOSActionsSecret: "actions", StripeAPIKey: "from-file", StripeWebhookSecret: "whsec"}
	if s.Secrets != want || !s.Business.StripeTax || s.Billing != (Billing{"bpc_personal", "bpc_team"}) || s.Business.WorkOSEventPoll != New().Business.WorkOSEventPoll || s.Providers != New().Providers {
		t.Fatalf("settings = %+v", s)
	}
	if cfg.Business.SSOExemptMax != 3 {
		t.Fatalf("the core's part of a shared section was lost: %+v", cfg.Business)
	}
	// An enrolled server node gets the configuration as this document and loads it again.
	document, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	again, err := load(t, string(document), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again, cfg) {
		t.Fatalf("the written configuration does not load back:\n%s", document)
	}
}

func TestStripeTaxSwitchFromEnvironment(t *testing.T) {
	for value, ok := range map[string]bool{"true": true, "maybe": false, "": false} {
		if _, err := load(t, "", map[string]string{"PAPERBOAT_BILLING_STRIPE_TAX": value}, nil); (err == nil) != ok {
			t.Errorf("%q: %v", value, err)
		}
	}
}

func TestWorkOSCredentialsFailClosed(t *testing.T) {
	cfg, s := config.Default(), New()
	refused := func(want string) {
		t.Helper()
		if err := s.Validate(cfg); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("validation = %v, want %q", err, want)
		}
	}
	s.Secrets.WorkOSClientID = "client_test"
	refused("configured together")
	s.Secrets.WorkOSAPIKey = "sk_test_configured"
	s.Providers.WorkOS.BaseURL = "http://untrusted.example"
	refused("WorkOS base URL")
	s = New()
	cfg.MCP.AuthorizationServer = "https://auth.example.test"
	refused("needs the WorkOS API key")
	cfg.MCP.AuthorizationServer = ""
	if err := s.Validate(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Environment = config.EnvironmentProduction
	refused("production provider secrets")
	s.Secrets.WorkOSClientID, s.Secrets.WorkOSAPIKey = "client_test", "sk_test_configured"
	cfg.Extension = s
	if err := s.Validate(cfg); err != nil {
		t.Fatal(err)
	}
}

func TestRedactedJSONDoesNotExposeProviderSecrets(t *testing.T) {
	cfg, s := config.Default(), New()
	s.Secrets = Secrets{WorkOSAPIKey: "workos-api-key-secret", WorkOSClientID: "workos-client-id-secret", WorkOSActionsSecret: "workos-actions-secret", StripeAPIKey: "stripe-test-key-secret", StripeWebhookSecret: "stripe-webhook-secret"}
	cfg.Extension = s
	kept := s.Secrets
	out := cfg.RedactedJSON()
	for _, secret := range []string{"workos-api-key-secret", "workos-client-id-secret", "workos-actions-secret", "stripe-test-key-secret", "stripe-webhook-secret"} {
		if strings.Contains(out, secret) {
			t.Errorf("the dump shows %s", secret)
		}
	}
	if !strings.Contains(out, `"workos_api_key": "work********cret"`) || !strings.Contains(out, "\n  \"") {
		t.Errorf("the dump lost the provider settings:\n%s", out)
	}
	if s.Secrets != kept {
		t.Error("redacting changed the settings")
	}
}

// The core does not know the regions' names, so its settings file refuses them.
func TestOnlyThisEditionReadsTheRegionalNames(t *testing.T) {
	for _, extension := range []config.Extension{nil, New()} {
		names, err := config.Names(extension)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(names.Plain, "PAPERBOAT_REGIONAL_DNS_ZONE_ID"); got != (extension != nil) {
			t.Errorf("extension %T: names the regional DNS zone = %v", extension, got)
		}
	}
}

// The names of several server regions are this edition's: read from the one file and environment, checked, and part of
// what an enrolled server receives.
func TestRegionalNamesAreReadCheckedAndHandedToANewServer(t *testing.T) {
	cfg, err := load(t, `{"environment":"test","regional_dns_zone_id":"zone-from-file"}`,
		map[string]string{"PAPERBOAT_REGIONAL_DOMAIN": "regions.example.test", "PAPERBOAT_REGIONAL_HTTPS_ADDRESS": ":8443"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := Of(cfg)
	if s.RegionalDomain != "regions.example.test" || s.RegionalDNSZoneID != "zone-from-file" || s.RegionalHTTPSAddress != ":8443" {
		t.Fatalf("regional settings = %+v", s)
	}
	bundle, err := json.Marshal(cfg)
	if err != nil || !strings.Contains(string(bundle), `"regional_domain":"regions.example.test"`) || !strings.Contains(string(bundle), `"regional_dns_zone_id":"zone-from-file"`) {
		t.Fatalf("a new server's configuration lacks the regional names: %v", err)
	}
	for domain, ok := range map[string]bool{"": true, "regions.example.test": true, "192.0.2.1": false, "Regions.example.test": false, "one-label": false} {
		s.RegionalDomain = domain
		err := s.Validate(cfg)
		if refused := err != nil && strings.Contains(err.Error(), "regional_domain"); refused == ok {
			t.Errorf("regional domain %q: %v", domain, err)
		}
	}
}
