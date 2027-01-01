package devstack

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/nodeauth"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
)

// Issuer makes every certificate of a runtime: a CA of this package, or an ACME issuer.
type Issuer interface {
	tunnelcert.Issuer
	workspacedomain.NamesIssuer
}

// CertificateRuntime is the server's certificate worker with issuer instead of a public one: the platform wildcards the edge
// needs, the durable coordinator and the authenticated distribution to the edges are the real ones. It is refused in production.
func CertificateRuntime(database *db.DB, cfg config.Config, issuer Issuer, caa tunnelcert.CAAInspector, keys tunnelcert.MasterKeySource) (*tunnelv1.CertificateRuntime, error) {
	if cfg.Environment == config.EnvironmentProduction {
		return nil, errors.New("development certificates are refused in production")
	}
	edges, err := tunnelv1.NewSQLPlatformEdgeTargetResolver(database, controlplane.ControlTunnelNodeStaleAfter(), nil)
	if err != nil {
		return nil, err
	}
	c := cfg.Certificates
	domains, err := workspacedomain.NewWorker(database, workspacedomain.Config{ChallengeZone: c.ChallengeZone, RoutingBase: cfg.Tunnel.BaseDomain, LocalDomain: cfg.LocalAccessBaseDomain}, workspacedomain.WorkerConfig{
		// Development domains have no records anywhere: no answer keeps what is stored about them.
		Lookup: func(context.Context, string, uint16) ([]string, error) {
			return nil, errors.New("no DNS in development")
		},
		Issuer: issuer, CAA: caa, Keys: keys, MasterKeyReference: c.MasterKeyReference, IssuerName: c.Issuer, OwnerID: c.OwnerID,
	})
	if err != nil {
		return nil, err
	}
	runtime, err := tunnelv1.NewCertificateRuntime(tunnelv1.CertificateRuntimeConfig{
		WorkspaceCertificates: domains,
		Database:              database, Issuer: issuer, CAA: caa, Keys: keys,
		NodeCredentials:    nodeauth.Composite{selfhost.New(database, cfg.Secrets.EncryptionKey)},
		MasterKeyReference: c.MasterKeyReference, DistributionCredential: []byte(cfg.Secrets.EdgeControlCredential),
		IssuerName: c.Issuer, OwnerID: c.OwnerID, LockTTL: c.LockTTL,
		DistributionTimeout: c.DistributionTimeout, MaxCertificateLifetime: c.MaxCertificateLifetime,
		PlatformBases:       tunnelcert.PlatformCertificateBases{TunnelBaseDomain: cfg.Tunnel.BaseDomain, RuntimeBaseDomain: cfg.RuntimeBaseDomain},
		PlatformEdgeTargets: edges.Resolve,
	})
	if err != nil {
		return nil, err
	}
	runtime.WorkspaceDomains = domains
	return runtime, nil
}
