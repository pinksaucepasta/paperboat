package tunnelv1

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/publicationdns"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
)

// NormalizeLeaseDomains is the canonical form of the hostnames a temporary tunnel is created with.
func NormalizeLeaseDomains(hostnames []string) ([]string, error) {
	if limit := limits.Teams().DomainsPerPreview; len(hostnames) > limit {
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
func (r *SQLRepository) CreateLeaseDomainsTx(ctx context.Context, tx *db.Tx, input previewtunnelstore.LeaseDomainsInput) error {
	hostnames, err := NormalizeLeaseDomains(input.Hostnames)
	if err != nil {
		return err
	}
	targets, err := publicationdns.ResolveTargetsTx(ctx, tx, input.TunnelID, input.StableEndpoint)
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
		if err := claimableHostnameTx(ctx, q, hostname, input.RouteID, workspaceDomain.ID, false, input.Now); err != nil {
			return err
		}
		records, err := json.Marshal(publicationdns.Records(targets, hostname, "generic"))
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
			Hostname: hostname, MatchType: matchType, OwnershipChallengeReference: "dns-challenge://" + challenge, DnsTarget: targets[0],
			ObservedRecords: []byte("[]"), CertificateStrategy: "managed", DnsProvider: "generic", ExpectedRecords: records, Now: input.Now,
			WorkspaceDomainID: sql.NullString{String: workspaceDomain.ID, Valid: true}}); err != nil {
			return translate(err)
		}
	}
	return nil
}

// LeaseDomains describes the custom hostnames of temporary tunnels, by tunnel id.
func (r *SQLRepository) LeaseDomains(ctx context.Context, tunnelIDs []string) (map[string][]DomainView, error) {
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
