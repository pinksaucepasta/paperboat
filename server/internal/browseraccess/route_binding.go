package browseraccess

import (
	"cmp"
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

type requestTarget struct {
	kind, id, route string
}

// returnRequestPath follows the edge route matcher's path rules. Begin receives
// the edge's original request URI, including its query, while routes match the
// decoded URL.Path only.
func returnRequestPath(returnPath string) (string, error) {
	u, err := url.ParseRequestURI(returnPath)
	if err != nil || u.IsAbs() || u.Host != "" || u.User != nil || u.Path == "" || !strings.HasPrefix(u.Path, "/") || strings.ContainsAny(u.Path, "\r\n\x00?#") || strings.Contains(u.Path, "//") {
		return "", ErrInvalid
	}
	for _, segment := range strings.Split(u.Path, "/") {
		if segment == "." || segment == ".." {
			return "", ErrInvalid
		}
	}
	if len(u.Path) > 1 {
		u.Path = strings.TrimSuffix(u.Path, "/")
	}
	return u.Path, nil
}

func resolveBeginTarget(ctx context.Context, tx *db.Tx, host, path string, now time.Time) (requestTarget, error) {
	if a, err := resolveResource(ctx, tx, host, "lazy_policy", "", "", now); err == nil {
		return requestTarget{kind: a.kind, id: a.id, route: a.route}, nil
	} else if err != ErrNotAuthorized {
		return requestTarget{}, err
	}
	var reserved bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM lazy_access_policies WHERE hostname=$1)`, host).Scan(&reserved); err != nil {
		return requestTarget{}, err
	}
	if reserved {
		return decoyTarget(host), nil
	}
	if a, err := resolveTunnelRequest(ctx, tx, host, path, now); err == nil {
		return requestTarget{kind: a.kind, id: a.id, route: a.route}, nil
	} else if err != ErrNotAuthorized {
		return requestTarget{}, err
	}
	return decoyTarget(host), nil
}

// decoyTarget lets Begin start a sign-in for a name no resource owns (Begin stays host-blind: a signed-out visitor
// learns nothing before signing in). Issue finds no authority for it and marks the transaction denied; Redeem then
// answers "not found" (ErrNotAuthorized), where a name a resource owns is "no access" (ErrAccessDenied). Revoked apps
// are decoys too, and so are machine-service names whose policy is created once an owner signs in (redeemDenied
// answers those "no access").
func decoyTarget(host string) requestTarget {
	return requestTarget{kind: "machine_service_pending", id: host, route: host}
}

type routeCandidate struct {
	authority
	hostClass, suffixLabels, pathLength, priority int
}

func resolveTunnelRequest(ctx context.Context, tx *db.Tx, host, path string, now time.Time) (authority, error) {
	rows, err := tx.Query(ctx, `
SELECT t.id,t.account_id,t.access_mode,t.generation,t.access_generation,r.id,r.generation,
       COALESCE(LEAST(t.expires_at,l.lease_deadline),$2::timestamptz+interval '100 years'),t.created_by_host_id,
       t.stable_endpoint,r.match_type,r.match_hostname,r.wildcard_suffix,r.path_prefix,r.priority,
       COALESCE(d.match_type,''),COALESCE(d.hostname,''),h.hostname IS NOT NULL,
       -- whether the edges publish the route's own name (ingressprojection): never the managed one on self-hosted servers only
       EXISTS (SELECT 1 FROM paperboat.tunnel_has_name(t.id, COALESCE(r.match_hostname, '*.' || r.wildcard_suffix, substring(t.stable_endpoint from 9))) n
         WHERE n.custom OR paperboat.workspace_edge_mode(t.account_id,t.owner_team_id)='managed-only')
FROM tunnels t
JOIN tunnel_routes r ON r.tunnel_id=t.id
`+joinLease+`
LEFT JOIN tunnel_domains d ON d.route_id=r.id AND d.tunnel_id=t.id
 AND d.deleted_at IS NULL AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear'
 AND ((r.protocol='tls' AND d.certificate_strategy='none' AND d.certificate_state='not_applicable' AND d.match_type='exact')
   OR (r.protocol<>'tls' AND paperboat.tunnel_domain_certificate_serves(d.certificate_state,d.certificate_reference,d.certificate_expires_at)))
-- the address a change is moving the tunnel to, served next to the old one until it settles
LEFT JOIN tunnel_address_holds h ON h.hostname=$1 AND h.tunnel_id=t.id AND h.kind='incoming' AND r.match_type='managed' AND r.match_hostname=substring(t.stable_endpoint from 9)
WHERE t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>$2)
 AND `+leaseServes+`$2) AND r.desired_state='active' AND r.deleted_at IS NULL AND r.protocol='http'
 AND ((t.stable_endpoint='https://'||$1)
   OR r.match_hostname=$1
   OR (r.match_type='one_label_wildcard' AND $1 LIKE '%.'||r.wildcard_suffix)
   OR r.match_type='catch_all'
   OR d.hostname IS NOT NULL OR h.hostname IS NOT NULL)
 AND EXISTS (SELECT 1 FROM paperboat.tunnel_has_name(t.id, COALESCE(r.match_hostname, '*.' || r.wildcard_suffix, substring(t.stable_endpoint from 9))))
	ORDER BY r.id,d.hostname`, host, now)
	if err != nil {
		return authority{}, err
	}
	defer rows.Close()
	var candidates []routeCandidate
	for rows.Next() {
		var a authority
		var matchType, stableEndpoint string
		var exact, suffix, pathPrefix, domainMatchType, domainHostname *string
		var priority int32
		var incoming, ownName bool
		if err := rows.Scan(&a.id, &a.owner, &a.mode, &a.generation, &a.accessGeneration, &a.route, &a.routeGeneration, &a.expires, &a.machine,
			&stableEndpoint, &matchType, &exact, &suffix, &pathPrefix, &priority, &domainMatchType, &domainHostname, &incoming, &ownName); err != nil {
			return authority{}, err
		}
		a.nativeMode = a.mode
		// As the edge reads it: none is "/", and "/api/" is "/api".
		prefix := ""
		if pathPrefix != nil {
			prefix = strings.TrimSuffix(*pathPrefix, "/")
		}
		if prefix != "" && path != prefix && !strings.HasPrefix(path, prefix+"/") {
			continue
		}
		class, labels := 0, 0
		if domainMatchType != nil && domainHostname != nil {
			class, labels = hostnameMatch(*domainMatchType, *domainHostname, host)
		}
		if class == 0 && incoming {
			class = 3
		}
		if class == 0 && ownName {
			switch matchType {
			case "managed", "exact": // both name their hostname (tunnel_routes_check) and serve only that one, as at the edge
				if exact != nil && *exact == host {
					class = 3
				}
			case "one_label_wildcard":
				if suffix != nil {
					class, labels = hostnameMatch("one_label_wildcard", "*."+*suffix, host)
				}
			case "catch_all":
				if stableEndpoint == "https://"+host {
					class = 3
				}
			}
		}
		if class == 0 {
			continue
		}
		a.kind = "tunnel"
		candidates = append(candidates, routeCandidate{authority: a, hostClass: class, suffixLabels: labels, pathLength: max(len(prefix), 1), priority: int(priority)})
	}
	if err := rows.Err(); err != nil {
		return authority{}, err
	}
	if len(candidates) == 0 {
		return authority{}, ErrNotAuthorized
	}
	best := candidates[0]
	ambiguous := false
	for _, candidate := range candidates[1:] {
		cmp := compareRouteCandidate(candidate, best)
		if cmp > 0 {
			best, ambiguous = candidate, false
		} else if cmp == 0 && candidate.route != best.route {
			ambiguous = true
		}
	}
	if ambiguous {
		return authority{}, ErrNotAuthorized
	}
	return best.authority, nil
}

func hostnameMatch(kind, rule, host string) (int, int) {
	switch kind {
	case "exact", "managed":
		if rule == host {
			return 3, 0
		}
	case "one_label_wildcard":
		suffix := strings.TrimPrefix(rule, "*.")
		if suffix != rule && strings.HasSuffix(host, "."+suffix) {
			prefix := strings.TrimSuffix(host, "."+suffix)
			if prefix != "" && !strings.Contains(prefix, ".") {
				return 2, strings.Count(suffix, ".") + 1
			}
		}
	}
	return 0, 0
}

func compareRouteCandidate(left, right routeCandidate) int {
	for _, pair := range [][2]int{{left.hostClass, right.hostClass}, {left.suffixLabels, right.suffixLabels}, {left.pathLength, right.pathLength}} {
		if pair[0] > pair[1] {
			return 1
		}
		if pair[0] < pair[1] {
			return -1
		}
	}
	if left.priority < right.priority {
		return 1
	}
	if left.priority > right.priority {
		return -1
	}
	return 0
}

// resolveBrowserBound is resolveBound for somebody who signed in to the resource before: a team's SSO sign-in that ran
// out since ends that (ErrExpired), and signing in again leads to Issue, which asks for it.
func resolveBrowserBound(ctx context.Context, tx *db.Tx, account, host, kind, id, route string, now time.Time) (authority, error) {
	a, err := resolveBound(ctx, tx, account, host, kind, id, route, now)
	if team := a.ssoTeam(account); err == nil && team != "" {
		_, err = teams.SSOCheckTx(ctx, tx, team, account)
	}
	if err == teams.ErrSSORequired {
		err = ErrExpired
	}
	return a, err
}

// ssoTeam is the team that lets the account in, whose SSO sign-in it needs then; "" for the owner of a personal link, also
// one shared with a team, and for a person let in by email. Whoever made a team's link is one of its members here.
func (a authority) ssoTeam(account string) string {
	team := cmp.Or(a.policyTeam, a.team)
	if account == a.owner && (team == "" || a.mode == "team") {
		return a.ownerTeam
	}
	return team
}

func resolveBound(ctx context.Context, tx *db.Tx, account, host, kind, id, route string, now time.Time) (authority, error) {
	a, err := resolveResource(ctx, tx, host, kind, id, route, now)
	if err != nil {
		return a, err
	}
	if kind == "tunnel" {
		return applyViewerPolicy(ctx, tx, a, account)
	}
	return applyPrincipal(ctx, tx, a, account)
}
