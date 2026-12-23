package config

import (
	"strings"
	"testing"
)

func TestTransactionalMailConfiguration(t *testing.T) {
	env := map[string]string{"PAPERBOAT_SMTP_HOST": "smtp.example.test", "PAPERBOAT_SMTP_USERNAME": "user", "PAPERBOAT_SMTP_PASSWORD_FILE": "private-key-file", "PAPERBOAT_MAIL_FROM": "Paperboat <sender@example.test>", "PAPERBOAT_MAIL_ABUSE_MAILBOX": "abuse@mail.example.test"}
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
	if cfg.Mail.AbuseMailbox != "abuse@mail.example.test" {
		t.Fatalf("abuse mailbox = %q", cfg.Mail.AbuseMailbox)
	}
	for _, bad := range []string{"not an address", "Abuse <abuse@mail.example.test>", "a@b.test, c@d.test"} {
		withBad := cfg.Mail
		withBad.AbuseMailbox = bad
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

func TestMailRecordOnlyConfiguration(t *testing.T) {
	overlay := func(env map[string]string) (Config, error) {
		cfg := Default()
		err := overlayEnv(&cfg, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, nil)
		return cfg, err
	}
	for _, value := range []string{"", "false"} {
		cfg, err := overlay(map[string]string{"PAPERBOAT_MAIL_RECORD_ONLY": value})
		if err != nil || cfg.Mail.RecordOnly || cfg.Mail.Enabled() || cfg.Mail.Validate("") != nil {
			t.Fatalf("record-only %q: err=%v mail=%+v", value, err, cfg.Mail)
		}
	}
	if _, err := overlay(map[string]string{"PAPERBOAT_MAIL_RECORD_ONLY": "yes please"}); err == nil {
		t.Fatal("non-boolean record-only accepted")
	}
	cfg, err := overlay(map[string]string{"PAPERBOAT_MAIL_RECORD_ONLY": "true"})
	if err != nil || !cfg.Mail.RecordOnly || !cfg.Mail.Enabled() {
		t.Fatalf("record-only did not enable producers: err=%v", err)
	}
	// Producers compose real messages, so the sender and links are required; no mail server is.
	if cfg.Mail.Validate("") == nil {
		t.Fatal("record-only accepted without a sender and console origin")
	}
	cfg.Mail.From, cfg.Mail.ConsoleOrigin = "Paperboat <sender@example.test>", "https://console.example.test"
	if err := cfg.Mail.Validate(""); err != nil {
		t.Fatal(err)
	}
}
