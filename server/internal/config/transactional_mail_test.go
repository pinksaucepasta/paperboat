package config

import (
	"strings"
	"testing"
)

func TestTransactionalMailConfiguration(t *testing.T) {
	env := map[string]string{"PAPERBOAT_SMTP_HOST": "smtp.example.test", "PAPERBOAT_SMTP_USERNAME": "user", "PAPERBOAT_SMTP_PASSWORD_FILE": "private-key-file", "PAPERBOAT_MAIL_FROM": "Paperboat <sender@example.test>", "PAPERBOAT_SUPPORT_EMAIL": "contact@mail.example.test"}
	cfg := Default()
	err := overlayEnv(&cfg, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, func(path string) ([]byte, error) {
		if path != "private-key-file" {
			t.Fatal("unexpected key path")
		}
		return []byte("private-test-key\n"), nil
	})
	cfg.Mail.ConsoleOrigin = "https://console.example.test"
	if err != nil || cfg.Mail.Validate(cfg.Secrets.SMTPPassword) != nil || cfg.Secrets.SMTPPassword != "private-test-key" || strings.Contains(cfg.RedactedJSON(), "private-test-key") {
		t.Fatal("mail configuration or redaction failed")
	}
	if cfg.Mail.SupportEmail != "contact@mail.example.test" {
		t.Fatalf("abuse mailbox = %q", cfg.Mail.SupportEmail)
	}
	for _, bad := range []string{"not an address", "Abuse <contact@mail.example.test>", "a@b.test, c@d.test"} {
		withBad := cfg.Mail
		withBad.SupportEmail = bad
		if withBad.Validate(cfg.Secrets.SMTPPassword) == nil {
			t.Fatalf("abuse mailbox %q accepted", bad)
		}
	}
	if cfg.Mail.SMTPPort != 587 {
		t.Fatalf("default mail port = %d", cfg.Mail.SMTPPort)
	}
	for name, change := range map[string]func(*TransactionalMail){
		"PAPERBOAT_SMTP_HOST must":               func(m *TransactionalMail) { m.SMTPHost = "smtps://smtp.example.test" },
		"PAPERBOAT_SMTP_HOST is missing":         func(m *TransactionalMail) { m.SMTPHost = "" },
		"PAPERBOAT_SMTP_PORT":                    func(m *TransactionalMail) { m.SMTPPort = 25 },
		"PAPERBOAT_SMTP_USERNAME":                func(m *TransactionalMail) { m.SMTPUsername = "" },
		"PAPERBOAT_SMTP_IDEMPOTENCY_HEADER must": func(m *TransactionalMail) { m.SMTPIdempotencyHeader = "Bcc" },
	} {
		withBad := cfg.Mail
		change(&withBad)
		if err := withBad.Validate(cfg.Secrets.SMTPPassword); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if cfg.Mail.Validate("") == nil {
		t.Fatal("a mail server without a password accepted")
	}
	cfg.Mail.SMTPIdempotencyHeader = "Example-Idempotency-Key"
	if err := cfg.Mail.Validate(cfg.Secrets.SMTPPassword); err != nil {
		t.Fatal(err)
	}
	cfg.Mail.ConsoleOrigin += "?token=private"
	if cfg.Mail.Validate(cfg.Secrets.SMTPPassword) == nil {
		t.Fatal("token-bearing link accepted")
	}
}

func TestWithoutAMailServerMailIsOff(t *testing.T) {
	cfg := Default()
	if cfg.Mail.Enabled() || cfg.Mail.Validate("") != nil {
		t.Fatalf("mail = %+v", cfg.Mail)
	}
}

func TestPrivacyURLIsCheckedEvenWhenMailIsOff(t *testing.T) {
	env := map[string]string{"PAPERBOAT_PRIVACY_URL": "https://site.example.test/legal/privacy/"}
	cfg := Default()
	if err := overlayEnv(&cfg, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, nil); err != nil {
		t.Fatal(err)
	}
	if cfg.Mail.PrivacyURL != env["PAPERBOAT_PRIVACY_URL"] {
		t.Fatalf("privacy_url = %q", cfg.Mail.PrivacyURL)
	}
	if err := cfg.Mail.Validate(""); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"not-a-url", "http://site.example.test/privacy", "https://user:pass@site.example.test/privacy", "https://user@site.example.test/privacy", "https:///privacy"} {
		withBad := cfg.Mail
		withBad.PrivacyURL = bad
		if err := withBad.Validate(""); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_PRIVACY_URL") {
			t.Errorf("privacy URL %q: %v", bad, err)
		}
	}
}
