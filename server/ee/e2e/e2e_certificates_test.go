package e2e

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/nodeauth"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
)

// Pebble skips external authorization validation (PEBBLE_VA_ALWAYS_VALID).
// DNS-01 permits the platform wildcard certificates used by managed access;
// HTTP-01 intentionally disables that worker. Everything after the DNS boundary
// is the real ACME issuer, durable coordinator and authenticated edge distribution.
func e2eCertificateRuntime(t *testing.T, database *db.DB, cfg config.Config) *tunnelv1.CertificateRuntime {
	t.Helper()
	secrets := tunnelcert.EnvironmentReferenceSource{Prefix: "PAPERBOAT_CERT_SECRET_", LookupEnv: os.LookupEnv}
	issuerConfig := app.ACMEIssuerConfig(cfg, secrets)
	issuerConfig.DNS = e2ePebbleDNS{}
	issuer, err := tunnelcert.NewACMEIssuer(issuerConfig)
	if err != nil {
		t.Fatal(err)
	}
	caa, err := tunnelcert.NewDNSCAAInspector(tunnelcert.DNSCAAInspectorConfig{Server: cfg.Certificates.CAAResolver, Timeout: cfg.HTTP.RequestTimeout})
	if err != nil {
		t.Fatal(err)
	}
	edges, err := tunnelv1.NewSQLPlatformEdgeTargetResolver(database, controlplane.ControlTunnelNodeStaleAfter(), nil)
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Certificates
	domains, err := workspacedomain.NewWorker(database, workspacedomain.Config{ChallengeZone: c.ChallengeZone, RoutingBase: cfg.Tunnel.BaseDomain, LocalDomain: cfg.LocalAccessBaseDomain}, workspacedomain.WorkerConfig{
		// The tests' domains have no records anywhere: no answer keeps what a test stored about them.
		Lookup: func(context.Context, string, uint16) ([]string, error) { return nil, errors.New("no DNS in this test") },
		Issuer: issuer, CAA: caa, Keys: secrets, MasterKeyReference: c.MasterKeyReference, IssuerName: c.Issuer, OwnerID: c.OwnerID,
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := tunnelv1.NewCertificateRuntime(tunnelv1.CertificateRuntimeConfig{
		WorkspaceCertificates: domains,
		Database:              database, Issuer: issuer, CAA: caa, Keys: secrets,
		NodeCredentials:    nodeauth.Composite{selfhost.New(database, cfg.Secrets.EncryptionKey)},
		MasterKeyReference: c.MasterKeyReference, DistributionCredential: []byte(cfg.Secrets.EdgeControlCredential),
		IssuerName: c.Issuer, OwnerID: c.OwnerID, LockTTL: c.LockTTL,
		DistributionTimeout: c.DistributionTimeout, MaxCertificateLifetime: c.MaxCertificateLifetime,
		PlatformBases:       tunnelcert.PlatformCertificateBases{PreviewBaseDomain: cfg.Preview.BaseDomain, TunnelBaseDomain: cfg.Tunnel.BaseDomain, RuntimeBaseDomain: cfg.RuntimeBaseDomain},
		PlatformEdgeTargets: edges.Resolve,
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime.WorkspaceDomains = domains
	return runtime
}

type e2ePebbleDNS struct{}

func (e2ePebbleDNS) Present(ctx context.Context, record tunnelcert.DNS01Record) (tunnelcert.DNS01Record, error) {
	record.ProviderID = record.Name
	return record, ctx.Err()
}
func (e2ePebbleDNS) Wait(ctx context.Context, _ tunnelcert.DNS01Record) error    { return ctx.Err() }
func (e2ePebbleDNS) Cleanup(ctx context.Context, _ tunnelcert.DNS01Record) error { return ctx.Err() }
