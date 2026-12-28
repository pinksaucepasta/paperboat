// Package publicationdns derives custom-domain records from the resource's edge placement.
package publicationdns

import (
	"context"
	"database/sql"
	"errors"
	"golang.org/x/net/publicsuffix"
	"net/url"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// TargetTx is the name a tunnel's own hostnames point at: its managed name, or on a workspace's own edges the one name of
// all of them (selfhost.NodeNames keeps it in DNS), under the same base domain as endpoint.
func TargetTx(ctx context.Context, tx *db.Tx, tunnel, endpoint string) (string, error) {
	managed, err := Target(endpoint)
	if err != nil {
		return "", err
	}
	_, base, _ := strings.Cut(managed, ".")
	var target string
	err = tx.QueryRow(ctx, `SELECT CASE WHEN paperboat.workspace_edge_mode(t.account_id,w.team)='managed-only' THEN $2::text
 ELSE paperboat.own_workspace_label_v1(CASE WHEN w.team IS NULL THEN 'account' ELSE 'team' END,coalesce(w.team,t.account_id))||'.'||$3::text END
 FROM paperboat.tunnels t CROSS JOIN LATERAL (SELECT paperboat.publication_workspace_team('tunnel',t.id) AS team) w WHERE t.id=$1`, tunnel, managed, base).Scan(&target)
	return target, err
}

// ResolveTargetTx is TargetTx for a tunnel that is about to get or move a hostname: on own edges at least one must be able to
// serve it. The resource lock fences this against mode changes.
func ResolveTargetTx(ctx context.Context, tx *db.Tx, tunnel, endpoint string) (string, error) {
	var own, forced, served bool
	if err := tx.QueryRow(ctx, `SELECT paperboat.workspace_edge_mode(account_id,paperboat.publication_workspace_team('tunnel',id))<>'managed-only',
 EXISTS(SELECT 1 FROM paperboat.selfhost_placements WHERE resource_kind='tunnel' AND resource_id=$1),
 EXISTS(SELECT 1 FROM paperboat.publication_edge_nodes('tunnel',$1)) FROM paperboat.tunnels WHERE id=$1`, tunnel).Scan(&own, &forced, &served); err != nil {
		return "", err
	}
	if !own && forced {
		return "", ErrPlacementModeMismatch
	}
	if own && !served {
		return "", ErrSelfhostPlacementRequired
	}
	return TargetTx(ctx, tx, tunnel, endpoint)
}

type Record struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value string `json:"value"`
	TTL   int    `json:"ttl"`
}

// Records are what a hostname needs in DNS, as stored with it.
func Records(target, hostname, provider string) []Record {
	return []Record{{hostname, DomainRecordType(hostname, provider), target, 300}}
}

var ErrSelfhostPlacementRequired = errors.New("self-hosted DNS target is unavailable; select eligible servers with verified public ingress before configuring the domain")
var ErrPlacementModeMismatch = errors.New("publication placement does not match workspace edge mode; update its placement")

type targetParseError struct{ cause error }

func (e targetParseError) Error() string { return "publication DNS target is unavailable" }
func (e targetParseError) Unwrap() error { return e.cause }

// Target is the host of a tunnel's stable endpoint.
func Target(endpoint string) (string, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return "", targetParseError{cause: err}
	}
	host := strings.TrimSuffix(parsed.Hostname(), ".")
	if host == "" {
		return "", errors.New("publication DNS target is unavailable")
	}
	if strings.ContainsAny(host, "/: \t\r\n") {
		return "", errors.New("publication DNS target is invalid")
	}
	return strings.ToLower(host), nil
}

// DomainRecordType is the type of the record that points hostname at a name: a CNAME, or at the root of a domain, which
// takes none, what the provider calls its alias.
func DomainRecordType(hostname, provider string) string {
	base := strings.TrimPrefix(hostname, "*.")
	registrable, err := publicsuffix.EffectiveTLDPlusOne(base)
	if err != nil || registrable != base || strings.HasPrefix(hostname, "*.") {
		return "CNAME"
	}
	switch provider {
	case "route53":
		return "ALIAS"
	case "cloudflare":
		return "CNAME"
	}
	return "ANAME"
}

// WorkspaceTargetTx is where a workspace domain's names point: managedName for a workspace on Paperboat's edges, or the one
// name under base of all its own. That one is ErrSelfhostPlacementRequired until it is published with an edge behind it.
func WorkspaceTargetTx(ctx context.Context, tx *db.Tx, account string, team sql.NullString, base, managedName string) (string, error) {
	var own, published bool
	var name string
	if err := tx.QueryRow(ctx, `SELECT paperboat.workspace_edge_mode($1,$2)<>'managed-only',w.name,
 EXISTS(SELECT 1 FROM paperboat.edge_dns_publications p WHERE p.hostname=w.name AND p.desired_addresses<>'[]'::jsonb)
 FROM (SELECT paperboat.own_workspace_label_v1(CASE WHEN $2::text IS NULL THEN 'account' ELSE 'team' END,coalesce($2::text,$1::text))||'.'||$3::text AS name) w`, account, team, base).Scan(&own, &name, &published); err != nil {
		return "", err
	}
	if !own {
		return managedName, nil
	}
	if !published {
		return "", ErrSelfhostPlacementRequired
	}
	return name, nil
}
