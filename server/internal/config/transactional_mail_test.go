package config

import (
	"strings"
	"testing"
)

func TestTransactionalMailConfiguration(t *testing.T) {
	env := map[string]string{"PAPERBOAT_SMTP_IDEMPOTENCY_HEADER": "Example-Idempotency-Key", "PAPERBOAT_SUPPORT_EMAIL": "contact@mail.example.test"}
	cfg := Default()
	err := overlayEnv(&cfg, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, nil)
	if err != nil || cfg.Mail.Validate() != nil || cfg.Mail.SMTPIdempotencyHeader != "Example-Idempotency-Key" || cfg.Mail.SupportEmail != "contact@mail.example.test" {
		t.Fatalf("mail = %+v, %v", cfg.Mail, err)
	}
	for _, bad := range []string{"not an address", "Abuse <contact@mail.example.test>", "a@b.test, c@d.test"} {
		withBad := cfg.Mail
		withBad.SupportEmail = bad
		if withBad.Validate() == nil {
			t.Fatalf("abuse mailbox %q accepted", bad)
		}
	}
	cfg.Mail.SMTPIdempotencyHeader = "Bcc"
	if cfg.Mail.Validate() == nil {
		t.Fatal("a header every mail has was accepted")
	}
}

func TestPrivacyURLIsChecked(t *testing.T) {
	env := map[string]string{"PAPERBOAT_PRIVACY_URL": "https://site.example.test/legal/privacy/"}
	cfg := Default()
	if err := overlayEnv(&cfg, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, nil); err != nil {
		t.Fatal(err)
	}
	if cfg.Mail.PrivacyURL != env["PAPERBOAT_PRIVACY_URL"] {
		t.Fatalf("privacy_url = %q", cfg.Mail.PrivacyURL)
	}
	if err := cfg.Mail.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"not-a-url", "http://site.example.test/privacy", "https://user:pass@site.example.test/privacy", "https://user@site.example.test/privacy", "https:///privacy"} {
		withBad := cfg.Mail
		withBad.PrivacyURL = bad
		if err := withBad.Validate(); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_PRIVACY_URL") {
			t.Errorf("privacy URL %q: %v", bad, err)
		}
	}
}
