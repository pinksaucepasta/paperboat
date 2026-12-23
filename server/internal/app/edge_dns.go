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
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/server/internal/servernodes"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
)

// DNS publication is part of the existing server reconciliation lifecycle.
// Deployment-owned verified public address metadata is required before the
// first write. Registration/heartbeats cannot populate that metadata.
func newEdgeDNSReconciler(database *db.DB, cfg config.Config, zoneID string) (*tunnelcert.AddressReconciler, error) {
	admission, err := tunnelcert.NewDatabaseCloudflareAddressAdmission(database, zoneID)
	if err != nil {
		return nil, err
	}
	provider, err := tunnelcert.NewCloudflareDNSProvider(tunnelcert.CloudflareDNSConfig{
		AddressAdmission: admission, BaseURL: cfg.Certificates.CloudflareAPIURL, ZoneID: zoneID, TokenReference: cfg.Certificates.DNSTokenReference,
		TokenSource: tunnelcert.DerivedReferenceSource(cfg.Secrets.CertificateReferences),
		HTTPClient:  providerHTTPClient("cloudflare-edge-dns", 5*time.Second),
		WriteBase:   cfg.Certificates.DNSWriteBase,
	})
	if err != nil {
		return nil, err
	}
	return tunnelcert.NewAddressReconciler(database, provider, zoneResolver)
}

func newEdgeDNSWorker(database *db.DB, cfg config.Config, settling func() bool) (func(context.Context) error, error) {
	public, err := newEdgeDNSReconciler(database, cfg, cfg.Certificates.PublicDNSZoneID)
	if err != nil {
		return nil, err
	}
	runtime, err := newEdgeDNSReconciler(database, cfg, cfg.Certificates.DNSZoneID)
	if err != nil {
		return nil, err
	}
	regional, err := newRegionalDNS(database, cfg)
	if err != nil {
		return nil, err
	}
	return edgeDNSWorker(database, public, runtime, regional, newEdgeWildcards(database, cfg, public, runtime), newNodeNames(database, cfg, runtime, public), settling), nil
}

// newNodeNames names global nodes under the domain the API host lives in, which the platform DNS zone holds; nil unless
// this server already publishes edge names there (Certificates.ManageEdgeWildcards).
func newNodeNames(database *db.DB, cfg config.Config, publisher, tunnels *tunnelcert.AddressReconciler) *selfhost.NodeNames {
	domain := infrastructureDomain(cfg)
	if !cfg.Certificates.ManageEdgeWildcards || cfg.Certificates.DNSZoneID == "" || domain == "" {
		return nil
	}
	return &selfhost.NodeNames{DB: database, Publisher: publisher, Domain: domain, RuntimeBaseDomain: cfg.RuntimeBaseDomain,
		TunnelBaseDomain: cfg.Tunnel.BaseDomain, TunnelPublisher: tunnels, Served: func(ctx context.Context, name string, addresses []string) error {
			return selfhost.AuthoritativeServed(ctx, domain, name, addresses)
		}}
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
	if cfg.RegionalDomain == "" || cfg.RegionalDNSZoneID == "" {
		return nil, nil
	}
	publisher, err := newEdgeDNSReconciler(database, cfg, cfg.RegionalDNSZoneID)
	if err != nil {
		return nil, err
	}
	issuer, err := newRegionalCertificateIssuer(cfg)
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
func edgeDNSWorker(database *db.DB, public, runtime *tunnelcert.AddressReconciler, regional *servernodes.RegionalDNS, wildcards *edgeWildcards, names *selfhost.NodeNames, settling func() bool) func(context.Context) error {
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
					err = withdrawEdgeDNSOwner(ctx, database, public, runtime, owner.ID, uint64(owner.Generation))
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

func withdrawEdgeDNSOwner(ctx context.Context, database *db.DB, public, runtime *tunnelcert.AddressReconciler, owner string, generation uint64) error {
	var runtimeRoute bool
	if err := database.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.control_routes WHERE id=$1 AND kind='runtime_https_wss')`, owner).Scan(&runtimeRoute); err != nil {
		return err
	}
	reconciler := public
	if runtimeRoute {
		reconciler = runtime
	}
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
