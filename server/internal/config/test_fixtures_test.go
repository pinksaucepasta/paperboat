package config

import (
	"context"
	"strings"
	"testing"
)

func TestTestFixturesConfig(t *testing.T) {
	token := strings.Repeat("k", 40)
	set := func(env map[string]string) Config {
		c, err := Load(context.Background(), LoadOptions{LookupEnv: func(name string) (string, bool) { v, ok := env[name]; return v, ok }})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if err := set(nil).validateOperatorIntegrations(); err != nil {
		t.Fatalf("no test fixtures configured must be valid: %v", err)
	}
	// The fixture names sit under smoke.<domain>, in the zone the certificate DNS token already writes.
	ok := set(map[string]string{"PAPERBOAT_TEST_FIXTURES_TOKEN": token, "PAPERBOAT_DOMAIN": "example.test", "PAPERBOAT_CERTIFICATES_DNS_ZONE_ID": "zone123"})
	if err := ok.validateOperatorIntegrations(); err != nil || ok.Secrets.TestFixturesToken != token || ok.TestFixtures.Domain != "smoke.example.test" || ok.TestFixtures.ZoneID != "zone123" {
		t.Fatalf("complete test fixtures config: %v %+v", err, ok.TestFixtures)
	}
	if err := set(map[string]string{"PAPERBOAT_TEST_FIXTURES_TOKEN": token}).validateOperatorIntegrations(); err != nil {
		t.Fatalf("team fixtures alone (no DNS) must be valid: %v", err)
	}
	for name, env := range map[string]map[string]string{
		"short token":    {"PAPERBOAT_TEST_FIXTURES_TOKEN": "short"},
		"domain no zone": {"PAPERBOAT_TEST_FIXTURES_TOKEN": token, "PAPERBOAT_DOMAIN": "example.test"},
	} {
		if err := set(env).validateOperatorIntegrations(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, fixtures := range map[string]TestFixtures{"zone no domain": {ZoneID: "z"}, "invalid domain": {Domain: "not a domain", ZoneID: "z"}} {
		c := ok
		c.TestFixtures = fixtures
		if err := c.validateOperatorIntegrations(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if out := ok.RedactedJSON(); strings.Contains(out, token) || !strings.Contains(out, "[redacted]") {
		t.Errorf("the test fixtures token must be redacted in the logged configuration")
	}
}
