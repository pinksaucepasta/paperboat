package app

import (
	"cmp"
	"context"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/installation"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
	parts "github.com/pinksaucepasta/paperboat/shared/installation"
)

// NewDNSRecords makes this server's records at its DNS company, in the domains it publishes names or answers certificate
// challenges under, and in domains.
func NewDNSRecords(database *db.DB, cfg config.Config, domains ...string) (*tunnelcert.DNSRecords, error) {
	settings, err := cfg.DNSSettings()
	if err != nil {
		return nil, err
	}
	names := installationNames(cfg)
	_, local := downloadAndLocalNames(cfg)
	var bases []string
	for _, base := range append(domains, cfg.Tunnel.BaseDomain, cfg.RuntimeBaseDomain, cfg.Certificates.ChallengeZone, infrastructureDomain(cfg), names[parts.Console], names[parts.Admin], local, cfg.TestFixtures.Domain) {
		if base != "" {
			bases = append(bases, base)
		}
	}
	return tunnelcert.NewDNSRecords(tunnelcert.DNSRecordsConfig{
		Company: cfg.Certificates.DNSProvider, Settings: settings, Database: database, Bases: bases,
		NameServers: net.DefaultResolver.LookupNS, Resolver: ZoneResolver,
		HTTPClient: ProviderHTTPClient("dns", cfg.HTTP.RequestTimeout), WriteBase: cfg.Certificates.DNSWriteBase,
	})
}

// NewEdgeDNSReconciler keeps address records under the server's domains and domains. DNS publication is part of the existing
// server reconciliation lifecycle. Deployment-owned verified public address metadata is required before the first
// write. Registration/heartbeats cannot populate that metadata.
func NewEdgeDNSReconciler(database *db.DB, cfg config.Config, domains ...string) (*tunnelcert.AddressReconciler, error) {
	records, err := NewDNSRecords(database, cfg, domains...)
	if err != nil {
		return nil, err
	}
	return tunnelcert.NewAddressReconciler(database, records, ZoneResolver)
}

func newEdgeDNSWorker(database *db.DB, cfg config.Config, settling func() bool) (func(context.Context) error, error) {
	publisher, err := NewEdgeDNSReconciler(database, cfg)
	if err != nil {
		return nil, err
	}
	return edgeDNSWorker(database, publisher, newEdgeWildcards(database, cfg, publisher), newNodeNames(database, cfg, publisher), settling), nil
}

// newNodeNames names global nodes under the domain the API host lives in; nil unless
// this server already publishes edge names there (Certificates.ManageEdgeWildcards).
func newNodeNames(database *db.DB, cfg config.Config, publisher *tunnelcert.AddressReconciler) *selfhost.NodeNames {
	domain := infrastructureDomain(cfg)
	if !cfg.Certificates.ManageEdgeWildcards || !cfg.UsesDNS() || domain == "" {
		return nil
	}
	releases, local := downloadAndLocalNames(cfg)
	return &selfhost.NodeNames{LocalDomain: local, ReleaseName: releases, DB: database, Publisher: publisher, Domain: domain, RuntimeBaseDomain: cfg.RuntimeBaseDomain,
		TunnelBaseDomain: cfg.Tunnel.BaseDomain, PartNames: installationNames(cfg), Reserved: reservedNodeIDs(cfg, domain), Served: func(ctx context.Context, name string, addresses []string) error {
			return selfhost.AuthoritativeServed(ctx, domain, name, addresses)
		}}
}

// downloadAndLocalNames are the name official installers and releases are downloaded at and the local-access domain, each "" when its
// records are not this server's to make. Only the installation that official images come from has the first, and the shared
// local-access domain of those images; a domain that an owner chose is theirs, like the one of their tunnels.
func downloadAndLocalNames(cfg config.Config) (releases, local string) {
	domain := infrastructureDomain(cfg)
	if domain == "" {
		return "", ""
	}
	// Built into the image: an owner may set a release address, this one not.
	if name := "get." + domain; urlHost(config.DefaultReleaseBaseURL) == name {
		return name, cfg.LocalAccessBaseDomain
	}
	if cfg.LocalAccessBaseDomain == config.DefaultLocalAccessBaseDomain {
		return "", ""
	}
	return "", cfg.LocalAccessBaseDomain
}

// reservedNodeIDs are the labels under domain that are Paperboat's own: those no tunnel takes either, and those this server is set up with.
func reservedNodeIDs(cfg config.Config, domain string) []string {
	labels := append([]string{"errors", "tunnel"}, cfg.Tunnel.ReservedSubdomains...)
	hosts := []string{cfg.Tunnel.BaseDomain, cfg.RuntimeBaseDomain, cfg.LocalAccessBaseDomain, cfg.Certificates.ChallengeZone}
	for _, host := range installationNames(cfg) {
		hosts = append(hosts, host)
	}
	for _, host := range hosts {
		if under, ok := strings.CutSuffix(strings.ToLower(host), "."+domain); ok {
			labels = append(labels, under[strings.LastIndex(under, ".")+1:])
		}
	}
	return labels
}

// installationNames are the names of the installation's parts that people and machines open.
func installationNames(cfg config.Config) installation.Names {
	domain := infrastructureDomain(cfg)
	return installation.Names{parts.Server: urlHost(cfg.HTTP.PublicBaseURL), parts.Console: urlHost(cfg.HTTP.BrowserLoginOrigin),
		parts.Admin: cmp.Or(urlHost(cfg.HTTP.AdminOrigin), "admin."+domain), parts.Storage: "s3." + domain,
		parts.Tracker: strings.ToLower(cfg.Reporting.TrackerHost)}
}

func urlHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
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
	return &installation.Certificates{Store: machines.Store, Machines: machines, Names: installationNames(cfg), Issuer: issuer, Renewals: CertificateRenewals(cfg)}, nil
}

// infrastructureDomain is the API host without its first label; "" when that is no domain of ours or one users' names
// are published under.
func infrastructureDomain(cfg config.Config) string {
	base, err := url.Parse(cfg.HTTP.PublicBaseURL)
	if err != nil || net.ParseIP(base.Hostname()) != nil {
		return ""
	}
	_, domain, _ := strings.Cut(strings.ToLower(base.Hostname()), ".")
	if !strings.Contains(domain, ".") || domain == cfg.Tunnel.BaseDomain || domain == cfg.RuntimeBaseDomain {
		return ""
	}
	return domain
}

// edgeDNSWorker withdraws the per-hostname DNS records edges used to get, then idles on an empty list: managed
// tunnel, tunnel and runtime names are covered by DNS-only wildcards on every managed edge (the apex and runtime
// wildcards), and a custom domain's CNAME points at the resource's own managed name, so nothing is
// published any more. Each publication row that still holds records, or is not verified, has its provider records
// deleted by exact provider id and ends up verified with none.
// The same leader loop also points, when configured, the tunnel and runtime wildcard names at every ready managed
// edge, every 10 s.
func edgeDNSWorker(database *db.DB, publisher *tunnelcert.AddressReconciler, wildcards *edgeWildcards, names *selfhost.NodeNames, settling func() bool) func(context.Context) error {
	return func(ctx context.Context) error {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		cursor := ""
		var wildcardsAt, namesAt time.Time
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
