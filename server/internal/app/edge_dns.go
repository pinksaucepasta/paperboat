package app

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/installation"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/server/internal/servernodes"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
	parts "github.com/pinksaucepasta/paperboat/shared/installation"
)

// NewDNSRecords makes this server's records at its DNS company, in the domains it publishes names or answers certificate
// challenges under.
func NewDNSRecords(database *db.DB, cfg config.Config) (*tunnelcert.DNSRecords, error) {
	settings, err := cfg.DNSSettings()
	if err != nil {
		return nil, err
	}
	var bases []string
	for _, base := range []string{cfg.Preview.BaseDomain, cfg.Tunnel.BaseDomain, cfg.RuntimeBaseDomain, cfg.Certificates.ChallengeZone, infrastructureDomain(cfg), cfg.RegionalDomain, cfg.TestFixtures.Domain} {
		if base != "" {
			bases = append(bases, base)
		}
	}
	return tunnelcert.NewDNSRecords(tunnelcert.DNSRecordsConfig{
		Company: cfg.Certificates.DNSProvider, Settings: settings, Database: database, Bases: bases,
		NameServers: net.DefaultResolver.LookupNS, Resolver: zoneResolver,
		HTTPClient: ProviderHTTPClient("dns", cfg.HTTP.RequestTimeout), WriteBase: cfg.Certificates.DNSWriteBase,
	})
}

func newEdgeDNSReconciler(database *db.DB, cfg config.Config) (*tunnelcert.AddressReconciler, error) {
	records, err := NewDNSRecords(database, cfg)
	if err != nil {
		return nil, err
	}
	return tunnelcert.NewAddressReconciler(database, records, zoneResolver)
}

func newEdgeDNSWorker(database *db.DB, cfg config.Config, settling func() bool) (func(context.Context) error, error) {
	publisher, err := newEdgeDNSReconciler(database, cfg)
	if err != nil {
		return nil, err
	}
	regional, err := newRegionalDNS(database, cfg)
	if err != nil {
		return nil, err
	}
	return edgeDNSWorker(database, publisher, regional, newEdgeWildcards(database, cfg, publisher), newNodeNames(database, cfg, publisher), settling), nil
}

// newNodeNames names global nodes under the domain the API host lives in; nil unless
// this server already publishes edge names there (Certificates.ManageEdgeWildcards).
func newNodeNames(database *db.DB, cfg config.Config, publisher *tunnelcert.AddressReconciler) *selfhost.NodeNames {
	domain := infrastructureDomain(cfg)
	if !cfg.Certificates.ManageEdgeWildcards || !cfg.UsesDNS() || domain == "" {
		return nil
	}
	return &selfhost.NodeNames{DB: database, Publisher: publisher, Domain: domain, RuntimeBaseDomain: cfg.RuntimeBaseDomain,
		TunnelBaseDomain: cfg.Tunnel.BaseDomain, PartNames: installationNames(cfg), Served: func(ctx context.Context, name string, addresses []string) error {
			return selfhost.AuthoritativeServed(ctx, domain, name, addresses)
		}}
}

// installationNames are the names of the installation's parts that people and machines open.
func installationNames(cfg config.Config) installation.Names {
	host := func(origin string) string {
		u, err := url.Parse(origin)
		if err != nil {
			return ""
		}
		return strings.ToLower(u.Hostname())
	}
	domain := infrastructureDomain(cfg)
	return installation.Names{parts.Server: host(cfg.HTTP.PublicBaseURL), parts.Console: host(cfg.HTTP.BrowserLoginOrigin),
		parts.Admin: "admin." + domain, parts.Storage: "files." + domain}
}

// newInstallationCertificates is nil when this server cannot prove names over DNS.
func newInstallationCertificates(cfg config.Config, machines *installation.Machines) (*installation.Certificates, error) {
	if !cfg.UsesDNS() || cfg.Certificates.ChallengeType() != config.CertificateChallengeDNS01 || infrastructureDomain(cfg) == "" {
		return nil, nil
	}
	issuer, _, _, err := newPublicCertificateIssuer(machines.Store, cfg)
	if err != nil {
		return nil, err
	}
	return &installation.Certificates{Store: machines.Store, Machines: machines, Names: installationNames(cfg), Issuer: issuer, Renewals: certificateRenewals(cfg)}, nil
}

// infrastructureDomain is the API host without its first label; "" when that is no domain of ours or one users' names
// are published under.
func infrastructureDomain(cfg config.Config) string {
	base, err := url.Parse(cfg.HTTP.PublicBaseURL)
	if err != nil || net.ParseIP(base.Hostname()) != nil {
		return ""
	}
	_, domain, _ := strings.Cut(strings.ToLower(base.Hostname()), ".")
	if !strings.Contains(domain, ".") || domain == cfg.Preview.BaseDomain || domain == cfg.Tunnel.BaseDomain || domain == cfg.RuntimeBaseDomain {
		return ""
	}
	return domain
}

// newRegionalDNS is the regional server-node name loop (certificate + DNS), nil when not configured.
func newRegionalDNS(database *db.DB, cfg config.Config) (*servernodes.RegionalDNS, error) {
	if cfg.RegionalDomain == "" || cfg.Secrets.CertificateDNSSettings == "" {
		return nil, nil
	}
	publisher, err := newEdgeDNSReconciler(database, cfg)
	if err != nil {
		return nil, err
	}
	issuer, err := newRegionalCertificateIssuer(database, cfg)
	if err != nil {
		return nil, fmt.Errorf("regional certificate issuer: %w", err)
	}
	return &servernodes.RegionalDNS{DB: database, Publisher: publisher, Domain: cfg.RegionalDomain, Issuer: issuer, Renewals: certificateRenewals(cfg), Key: cfg.Secrets.EncryptionKey, Logger: slog.Default()}, nil
}

// newRegionalDNSWorker runs only the regional loop every 10 s, for nodes without the edge certificate runtime.
func newRegionalDNSWorker(database *db.DB, cfg config.Config) (func(context.Context) error, error) {
	regional, err := newRegionalDNS(database, cfg)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			finishProgress := workers.BeginIteration(ctx, 10*time.Second)
			if err := regional.Sync(ctx); err != nil {
				workers.IterationFailure(ctx, "edge_dns_publication", "edge_dns_reconcile_failed", err)
			}
			finishProgress(nil)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
	}, nil
}

// edgeDNSWorker withdraws the per-hostname DNS records edges used to get, then idles on an empty list: managed
// tunnel, preview and runtime names are covered by DNS-only wildcards on every managed edge (the apex and runtime
// wildcards), and a custom domain's CNAME points at the resource's own managed name, so nothing is
// published any more. Each publication row that still holds records, or is not verified, has its provider records
// deleted by exact provider id and ends up verified with none.
// The same leader loop also points each server-node region's name at its serving nodes and, when configured, the
// preview and runtime wildcard names at every ready managed edge, every 10 s.
func edgeDNSWorker(database *db.DB, publisher *tunnelcert.AddressReconciler, regional *servernodes.RegionalDNS, wildcards *edgeWildcards, names *selfhost.NodeNames, settling func() bool) func(context.Context) error {
	return func(ctx context.Context) error {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		cursor := ""
		var regionalAt, wildcardsAt, namesAt time.Time
		for {
			finishProgress := workers.BeginIteration(ctx, time.Second)
			cycleErr := func() error {
				rows, err := database.Queries().ListEdgeDNSPublicationResourcesV1(ctx, dbsqlc.ListEdgeDNSPublicationResourcesV1Params{AfterID: cursor, BatchSize: 1})
				if err == nil && len(rows) == 0 {
					cursor = ""
				}
				for _, owner := range rows {
					cursor = owner.ID
					err = withdrawEdgeDNSOwner(ctx, publisher, owner.ID, uint64(owner.Generation))
					if err != nil {
						break
					}
				}
				if !tunnelcert.WaitingForDNS(err) {
					workers.IterationFailure(ctx, "edge_dns_publication", "edge_dns_reconcile_failed", err)
				}
				if regional != nil && time.Since(regionalAt) >= 10*time.Second {
					regionalAt = time.Now()
					if err := regional.Sync(ctx); err != nil {
						workers.IterationFailure(ctx, "edge_dns_publication", "edge_dns_reconcile_failed", err)
					}
				}
				if settling() { // maintenance: every edge is silent, and its names must keep pointing at it
					return nil
				}
				if wildcards != nil && time.Since(wildcardsAt) >= 10*time.Second {
					wildcardsAt = time.Now()
					if err := wildcards.Sync(ctx); err != nil {
						workers.IterationFailure(ctx, "edge_dns_publication", "edge_dns_reconcile_failed", err)
					}
				}
				if names != nil && time.Since(namesAt) >= 10*time.Second {
					namesAt = time.Now()
					if err := names.Sync(ctx); err != nil {
						workers.IterationFailure(ctx, "edge_dns_publication", "edge_dns_reconcile_failed", err)
					}
				}
				return nil
			}()
			finishProgress(cycleErr)
			if cycleErr != nil {
				return cycleErr
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
	}
}

func withdrawEdgeDNSOwner(ctx context.Context, reconciler *tunnelcert.AddressReconciler, owner string, generation uint64) error {
	hosts, err := reconciler.OwnedHostnames(ctx, owner)
	if err != nil {
		return err
	}
	for _, host := range hosts {
		attempt, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = reconciler.Reconcile(attempt, tunnelcert.DesiredAddressPublication{Owner: owner, Hostname: host, ResourceGeneration: generation, ObservedAt: time.Now().UTC()})
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}
