package settings

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/installation"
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
	s.Secrets = Secrets{WorkOSClientID: "client_test", WorkOSAPIKey: "sk_test_configured", WorkOSActionsSecret: "actions_test", StripeAPIKey: "sk_test_stripe", StripeWebhookSecret: "whsec_test"}
	for name, secret := range map[string]*string{
		"PAPERBOAT_WORKOS_CLIENT_ID": &s.Secrets.WorkOSClientID, "PAPERBOAT_WORKOS_API_KEY": &s.Secrets.WorkOSAPIKey,
		"PAPERBOAT_WORKOS_ACTIONS_SECRET": &s.Secrets.WorkOSActionsSecret,
		"PAPERBOAT_STRIPE_API_KEY":        &s.Secrets.StripeAPIKey, "PAPERBOAT_STRIPE_WEBHOOK_SECRET": &s.Secrets.StripeWebhookSecret,
	} {
		kept := *secret
		*secret = ""
		refused(name + " is required in production")
		*secret = kept
	}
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

// The names of several server regions are this edition's: read from the one file and environment, checked, and part of
// what an enrolled server receives.
func TestRegionalNamesAreReadCheckedAndHandedToANewServer(t *testing.T) {
	cfg, err := load(t, `{"environment":"test"}`,
		map[string]string{"PAPERBOAT_REGIONAL_DOMAIN": "regions.example.test", "PAPERBOAT_REGIONAL_HTTPS_ADDRESS": ":8443"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := Of(cfg)
	if s.RegionalDomain != "regions.example.test" || s.RegionalHTTPSAddress != ":8443" {
		t.Fatalf("regional settings = %+v", s)
	}
	bundle, err := json.Marshal(cfg)
	if err != nil || !strings.Contains(string(bundle), `"regional_domain":"regions.example.test"`) {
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

// The example settings file lists exactly what an owner may set: everything the server reads that pbh does not set
// itself, and beside it only pbh's own names.
func TestExampleSettingsFileNamesWhatIsRead(t *testing.T) {
	internal := []string{
		"PAPERBOAT_CERTIFICATES_CHALLENGE", // staging only
		"PAPERBOAT_TEST_FIXTURES_TOKEN",    // tests only
	}
	names, err := config.Names(New())
	if err != nil {
		t.Fatal(err)
	}
	owners := slices.DeleteFunc(slices.Concat(names.Plain, names.Secrets), func(name string) bool {
		return slices.Contains(internal, name) || slices.Contains(installation.SetByPbh, name)
	})
	example, err := os.ReadFile("../../deploy/.env.example")
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, line := range regexp.MustCompile(`(?m)^(?:# )?(PAPERBOAT_[A-Z0-9_]+?)(?:_FILE)?=`).FindAllStringSubmatch(string(example), -1) {
		listed = append(listed, line[1])
		if !slices.Contains(owners, line[1]) && !installation.PbhReads(line[1]) {
			t.Errorf(".env.example lists %s, which an owner cannot set", line[1])
		}
	}
	for _, name := range owners {
		if !slices.Contains(listed, name) {
			t.Errorf(".env.example lacks %s", name)
		}
	}
}
