package tunnelv1

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/publicationdns"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
	sharedtunnel "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// NormalizeLeaseDomains is the canonical form of the hostnames a temporary tunnel is created with.
func NormalizeLeaseDomains(hostnames []string) ([]string, error) {
	if limit := limits.Teams().DomainsPerTemporaryTunnel; len(hostnames) > limit {
		return nil, fmt.Errorf("%w: at most %d domains are allowed", ErrInvalidInput, limit)
	}
	out := make([]string, 0, len(hostnames))
	seen := make(map[string]bool, len(hostnames))
	for _, raw := range hostnames {
		hostname, _, err := normalizeBindingHostname(raw)
		if err != nil {
			return nil, err
		}
		if seen[hostname] {
			return nil, fmt.Errorf("%w: duplicate domain", ErrInvalidInput)
		}
		seen[hostname] = true
		out = append(out, hostname)
	}
	sort.Strings(out) // the request hash and the order rows are claimed in
	return out, nil
}

// CreateLeaseDomainsTx gives a temporary tunnel its custom hostnames in the transaction that creates it. That creation's
// operation and audit event stand for them too.
func (r *SQLRepository) CreateLeaseDomainsTx(ctx context.Context, tx *db.Tx, input tunnelstore.LeaseDomainsInput) error {
	hostnames, err := NormalizeLeaseDomains(input.Hostnames)
	if err != nil {
		return err
	}
	target, err := publicationdns.ResolveTargetTx(ctx, tx, input.TunnelID, input.StableEndpoint)
	if err != nil {
		return err
	}
	q := tx.Queries()
	for _, hostname := range hostnames {
		_, matchType, err := normalizeBindingHostname(hostname)
		if err != nil {
			return err
		}
		var allowed bool
		if err := tx.QueryRow(ctx, `SELECT paperboat.workspace_edge_mode($1,$2)='managed-only' OR paperboat.selfhost_publication_hostname_allowed($3)`, input.AccountID, input.OwnerTeamID, hostname).Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return fmt.Errorf("%w: self-hosted publications require a customer domain outside Paperboat-managed namespaces", ErrInvalidInput)
		}
		workspaceDomain, err := workspacedomain.Covering(ctx, tx, input.AccountID, input.OwnerTeamID, hostname)
		if err != nil {
			return err
		}
		if err := claimableHostnameTx(ctx, q, hostname, workspaceDomain.ID, input.Now); err != nil {
			return err
		}
		records, err := json.Marshal(publicationdns.Records(target, hostname, "generic"))
		if err != nil {
			return err
		}
		id, err := randomID("domain")
		if err != nil {
			return err
		}
		challenge, err := randomID("challenge")
		if err != nil {
			return err
		}
		if _, err := q.CreateTunnelDomainV1(ctx, dbsqlc.CreateTunnelDomainV1Params{ID: id, AccountID: input.AccountID, TunnelID: input.TunnelID, RouteID: input.RouteID,
			Hostname: hostname, MatchType: matchType, OwnershipChallengeReference: "dns-challenge://" + challenge, DnsTarget: target,
			ObservedRecords: []byte("[]"), CertificateStrategy: "managed", DnsProvider: "generic", ExpectedRecords: records, Now: input.Now,
			WorkspaceDomainID: sql.NullString{String: workspaceDomain.ID, Valid: true}}); err != nil {
			return translate(err)
		}
	}
	return nil
}

// leaseDomains describes the custom hostnames of temporary tunnels, by tunnel id.
func (r *SQLRepository) leaseDomains(ctx context.Context, tunnelIDs []string) (map[string][]DomainView, error) {
	rows, err := r.db.Queries().ListLeaseDomainsV1(ctx, tunnelIDs)
	if err != nil {
		return nil, translate(err)
	}
	verified, err := r.VerifiedWorkspaceDomains(ctx, workspaceDomainIDs(rows))
	if err != nil {
		return nil, err
	}
	out := make(map[string][]DomainView)
	for _, row := range rows {
		out[row.TunnelID] = append(out[row.TunnelID], DomainViewFromRow(row, verified[row.WorkspaceDomainID.String]))
	}
	return out, nil
}

// leaseFacts is what keeps a temporary tunnel, and whether it can be opened now.
type leaseFacts struct {
	OwnerSessionID   string     `json:"owner_session_id"`
	OwnerSessionKind string     `json:"owner_session_kind"`
	Deadline         time.Time  `json:"deadline"`
	LastRenewedAt    time.Time  `json:"last_renewed_at"`
	EndReason        string     `json:"end_reason"`
	EndedAt          *time.Time `json:"ended_at"`
	HostHeader       string     `json:"host_header"`
	// Served: every edge a visitor may reach serves the route.
	Served bool `json:"served"`
	// Domains: it has, or had, custom domains.
	Domains bool `json:"domains"`
}

// describe adds the lease to the view of its tunnel, whose summary becomes the lease's state.
func (l leaseFacts) describe(view *TunnelView, domains []DomainView) {
	lease := &sharedtunnel.Lease{OwnerSessionID: l.OwnerSessionID, OwnerSessionKind: l.OwnerSessionKind, Deadline: l.Deadline.UTC(), LastRenewedAt: l.LastRenewedAt.UTC(),
		State: "connecting", EndpointState: "ready", RouteID: newRouteID(view.ID)}
	switch {
	case l.EndReason != "":
		lease.State, lease.EndpointState = "stopped", "ended"
		if l.EndReason == "expired" {
			lease.State = "expired"
		} else if l.EndReason == "owner_lost" {
			lease.State = "owner_disconnected"
		}
		if l.EndedAt != nil {
			ended := l.EndedAt.UTC()
			lease.EndedAt = &ended
		}
	case view.StableEndpoint == "":
		lease.EndpointState = "custom_domain_not_ready"
	case view.DesiredState == DesiredPaused:
		lease.State = "paused"
	case view.SummaryCode == "origin_unreachable": // the edges serve it, but the local app is not running
		lease.State = "origin_unavailable"
	case view.SummaryCode == "ready" && l.Served:
		lease.State = "ready"
	}
	view.Lease = lease
	if lease.State != "connecting" || view.SummaryCode != connectorOffline {
		view.SummaryCode = lease.State
	}
	if view.Target != nil {
		view.Target.HostHeader = l.HostHeader
	}
	if view.Domains = domains; domains == nil {
		view.Domains = []DomainView{}
	}
}

// Views describes tunnels of any account by id, as a list does; one that is gone is left out.
func (r *SQLRepository) Views(ctx context.Context, tunnelIDs []string) (map[string]TunnelView, error) {
	rows, err := r.db.Queries().GetTunnelsByIDV1(ctx, tunnelIDs)
	if err != nil {
		return nil, translate(err)
	}
	if err := r.decoratePublicEndpoints(ctx, rows); err != nil {
		return nil, translate(err)
	}
	views, err := tunnelViews(ctx, r, "", rows)
	out := make(map[string]TunnelView, len(views))
	for _, view := range views {
		out[view.ID] = view
	}
	return out, err
}
