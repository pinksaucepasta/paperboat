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
	// The fixture names sit under smoke.<domain>, at the DNS company the server uses for certificates.
	ok := set(map[string]string{"PAPERBOAT_TEST_FIXTURES_TOKEN": token, "PAPERBOAT_DOMAIN": "example.test"})
	if err := ok.validateOperatorIntegrations(); err != nil || ok.Secrets.TestFixturesToken != token || ok.TestFixtures.Domain != "smoke.example.test" {
		t.Fatalf("complete test fixtures config: %v %+v", err, ok.TestFixtures)
	}
	if err := set(map[string]string{"PAPERBOAT_TEST_FIXTURES_TOKEN": token}).validateOperatorIntegrations(); err != nil {
		t.Fatalf("team fixtures alone (no DNS) must be valid: %v", err)
	}
	for name, env := range map[string]map[string]string{
		"short token": {"PAPERBOAT_TEST_FIXTURES_TOKEN": "short"},
	} {
		if err := set(env).validateOperatorIntegrations(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, fixtures := range map[string]TestFixtures{"invalid domain": {Domain: "not a domain"}} {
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
