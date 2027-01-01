package config

import "testing"

func TestTransactionalMailConfiguration(t *testing.T) {
	env := map[string]string{"PAPERBOAT_SMTP_IDEMPOTENCY_HEADER": "Example-Idempotency-Key"}
	cfg := Default()
	err := overlayEnv(&cfg, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, nil)
	if err != nil || cfg.Mail.Validate() != nil || cfg.Mail.SMTPIdempotencyHeader != "Example-Idempotency-Key" {
		t.Fatalf("mail = %+v, %v", cfg.Mail, err)
	}
	cfg.Mail.SMTPIdempotencyHeader = "Bcc"
	if cfg.Mail.Validate() == nil {
		t.Fatal("a header every mail has was accepted")
	}
}
