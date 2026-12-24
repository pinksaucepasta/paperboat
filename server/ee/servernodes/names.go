package servernodes

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
)

// NewRegionalDNS is the regional server-name loop (certificate and DNS), nil when not configured. A server with
// regional names on refuses to start without what it takes to issue their certificate.
func NewRegionalDNS(store *db.DB, cfg config.Config, regional Regional) (*RegionalDNS, error) {
	if regional.Domain == "" || cfg.Secrets.CertificateDNSSettings == "" {
		return nil, nil
	}
	publisher, err := app.NewEdgeDNSReconciler(store, cfg, regional.Domain)
	if err != nil {
		return nil, err
	}
	issuer, err := newIssuer(store, cfg, regional)
	if err != nil {
		return nil, fmt.Errorf("regional certificate issuer: %w", err)
	}
	return &RegionalDNS{DB: store, Publisher: publisher, Domain: regional.Domain, Issuer: issuer, Renewals: app.CertificateRenewals(cfg), Key: cfg.Secrets.EncryptionKey, Logger: slog.Default()}, nil
}

// newIssuer issues the server wildcard *.<regional domain> with DNS-01, so a server without
// edges (no preview or runtime domain) can issue it too.
func newIssuer(store *db.DB, cfg config.Config, regional Regional) (*tunnelcert.ACMEIssuer, error) {
	secrets := tunnelcert.DerivedReferenceSource(cfg.Secrets.CertificateReferences)
	if err := checkCertificateSecrets(cfg, secrets); err != nil {
		return nil, err
	}
	records, err := app.NewDNSRecords(store, cfg, regional.Domain)
	if err != nil {
		return nil, fmt.Errorf("regional DNS company: %w", err)
	}
	issuerConfig := app.ACMEIssuerConfig(cfg, secrets)
	issuerConfig.DNS = records
	return tunnelcert.NewACMEIssuer(issuerConfig)
}

// checkCertificateSecrets refuses to start a regional server whose ACME account key is not configured or
// does not resolve, naming the setting, instead of failing every issuance later.
func checkCertificateSecrets(cfg config.Config, secrets tunnelcert.EnvironmentReferenceSource) error {
	c := cfg.Certificates
	for _, setting := range []struct{ name, reference string }{
		{"certificates.account_key_reference (PAPERBOAT_CERTIFICATES_ACCOUNT_KEY_REFERENCE)", c.AccountKeyReference},
		{"certificates.directory_url (PAPERBOAT_CERTIFICATES_DIRECTORY_URL)", c.DirectoryURL},
	} {
		if strings.TrimSpace(setting.reference) == "" {
			return fmt.Errorf("regional_domain is set but %s is not: the regional certificate cannot be issued", setting.name)
		}
	}
	ctx := context.Background()
	if _, err := (tunnelcert.EnvironmentSignerSource{EnvironmentReferenceSource: secrets}).ResolveSigner(ctx, c.AccountKeyReference); err != nil {
		name, _ := tunnelcert.EnvironmentReferenceName(secrets.Prefix, c.AccountKeyReference)
		return fmt.Errorf("regional_domain is set but the ACME account key %s does not resolve to a usable private key: set %s", c.AccountKeyReference, name)
	}
	return nil
}
