package peersessions

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

// MaxReportedEndpoints is how many candidate endpoints an engine may report (PLAN 3b, N5).
const MaxReportedEndpoints = peernetwork.MaxPeerEndpoints

// normalizeEndpoints is the stored form of an engine's reported candidate endpoints: each a unicast ip:port
// (IPv4-mapped addresses unwrapped; no unspecified, loopback or multicast address, no port 0), sorted and
// deduplicated, so equal sets compare equal. nil (not reported) stays nil; an empty report is an empty set.
func normalizeEndpoints(reported []string) ([]string, error) {
	if reported == nil {
		return nil, nil
	}
	if len(reported) > MaxReportedEndpoints {
		return nil, ErrInvalid
	}
	out := make([]string, 0, len(reported))
	for _, raw := range reported {
		endpoint, err := netip.ParseAddrPort(raw)
		if err != nil {
			return nil, ErrInvalid
		}
		normalized := netip.AddrPortFrom(endpoint.Addr().Unmap(), endpoint.Port())
		if !peernetwork.ValidPeerEndpoint(normalized) {
			return nil, ErrInvalid
		}
		out = append(out, normalized.String())
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// endpointPublishInterval is how often an identity's delivered endpoints may change: a set reported inside it is
// held back until the interval has passed since the last publication and then published by the server itself
// (PublishDueEndpoints), so a flapping NAT publishes peer_network at most once per interval and the latest set wins.
// An identity whose delivered set is empty has nothing to protect: its next set is published at once. A carrier
// restarted by an update reports an empty set first (its engine has found no candidate yet) and its real set a moment
// later; held back, that set left every peer without a direct path to it for the whole interval.
const endpointPublishInterval = time.Minute

// endpointsUpdate is the identity row write of a configuration request (one statement, the generation bump unless $7
// is false: a request that may be answered unchanged bumps with generationBump only once it is not): it
// stores the reported set ($4, NULL when none was sent) and a machine's home relay ($6): NULL (the machine is homed on
// no relay) clears it at once, a relay that its workspace may not use keeps the old one, so a machine cannot
// send peers to a relay that is not theirs. Only a machine's row holds one.
// When
// the latest set differs from the delivered one it is published now if the last publication is older than $5
// seconds, else held back until then (endpoints_due_at); a set equal to the delivered one clears a held-back one.
// NULL and an empty set are the same set. The delivered set's change publishes peer_network (migration 186).
//
// Once a team its relay grants depend on is lost (relay_teams), the endpoint gets a new generation in any case, the first one
// the relays accept, and starts without teams. The moved relay generation also makes every server build its documents anew
// (meshSignal).
const endpointsUpdate = `UPDATE paperboat.peer_network_identities SET config_generation=CASE WHEN ` + relayTeamLost + ` THEN greatest(config_generation,relay_revocation_generation)+1 WHEN $7::bool THEN config_generation+1 ELSE config_generation END,updated_at=$1,
 relay_revocation_generation=CASE WHEN ` + relayTeamLost + ` THEN greatest(config_generation,relay_revocation_generation)+1 ELSE relay_revocation_generation END,
 relay_teams=CASE WHEN ` + relayTeamLost + ` THEN '{}' ELSE relay_teams END,
 endpoints=coalesce($4::text[],endpoints),
 published_endpoints=CASE WHEN ` + endpointsDiffer + ` AND ` + endpointsOpen + ` AND NOT ` + endpointsVanish + ` THEN coalesce($4::text[],endpoints) ELSE published_endpoints END,
 endpoints_published_at=CASE WHEN ` + endpointsDiffer + ` AND ` + endpointsOpen + ` AND NOT ` + endpointsVanish + ` THEN $1 ELSE endpoints_published_at END,
 endpoints_due_at=CASE WHEN ` + endpointsVanish + ` THEN coalesce(CASE WHEN coalesce(endpoints,'{}')<>'{}' THEN NULL ELSE endpoints_due_at END,$1::timestamptz+make_interval(secs=>$5))
  WHEN ` + endpointsDiffer + ` AND NOT ` + endpointsOpen + ` THEN endpoints_published_at+make_interval(secs=>$5) END,
 home_relay=CASE WHEN role<>'machine' THEN home_relay WHEN $6::text IS NULL THEN NULL
  WHEN EXISTS(SELECT 1 FROM paperboat.control_tunnel_nodes t WHERE t.id=$6::text AND paperboat.relay_workspace_eligible_v1(t.id,$2,(SELECT m.owner_team_id FROM paperboat.user_machines m WHERE m.id=$3))) THEN $6::text ELSE home_relay END
 WHERE user_id=$2 AND endpoint_id=$3 RETURNING config_generation`

const (
	relayTeamLost   = `(relay_teams<>'{}' AND paperboat.relay_team_lost(user_id,endpoint_id,relay_teams,'0'))`
	endpointsDiffer = `coalesce($4::text[],endpoints,'{}') IS DISTINCT FROM coalesce(published_endpoints,'{}')`
	endpointsOpen   = `(endpoints_published_at IS NULL OR coalesce(published_endpoints,'{}')='{}' OR endpoints_published_at<=$1::timestamptz-make_interval(secs=>$5))`
	// endpointsVanish: the latest set is empty over a delivered one that is not. A replaced carrier reports no candidate
	// before it has found one while the old generation's endpoints are still the peers' way in: the empty set waits a
	// whole interval for a real one (which replaces it at once, or equals the delivered set and clears it).
	endpointsVanish = `(coalesce($4::text[],endpoints,'{}')='{}' AND coalesce(published_endpoints,'{}')<>'{}')`
)

// dueEndpointsBatch bounds one PublishDueEndpoints statement.
const dueEndpointsBatch = 500

// PublishDueEndpoints publishes the held-back endpoint sets whose interval has passed, at most dueEndpointsBatch
// per statement until none is due, and returns how many it published. The leader runs it every worker interval.
func (s *NetworkService) PublishDueEndpoints(ctx context.Context) (int, error) {
	total := 0
	for {
		result, err := s.store.SQL().ExecContext(ctx, `UPDATE paperboat.peer_network_identities n
 SET published_endpoints=coalesce(n.endpoints,'{}'),endpoints_published_at=$1,endpoints_due_at=NULL
 FROM (SELECT user_id,endpoint_id FROM paperboat.peer_network_identities WHERE endpoints_due_at<=$1
  ORDER BY endpoints_due_at LIMIT $2 FOR UPDATE SKIP LOCKED) due
 WHERE n.user_id=due.user_id AND n.endpoint_id=due.endpoint_id`, s.now().UTC(), dueEndpointsBatch)
		if err != nil {
			return total, fmt.Errorf("publish due peer endpoints: %w", err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("publish due peer endpoints: %w", err)
		}
		total += int(n)
		if n < dueEndpointsBatch {
			return total, nil
		}
	}
}

// publishedEndpoints decodes array_to_json(published_endpoints); an empty set is none.
func publishedEndpoints(raw []byte) ([]string, error) {
	var out []string
	if len(raw) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out) == 0 {
		return nil, err
	}
	return out, nil
}

// configurationClaims is the signed network configuration for one recipient. Each peer's delivered endpoints move
// from its identity, where loading and the mesh log keep them, onto its entry, for every recipient from its very
// first configuration: a dial right after an engine starts goes direct when no relay is usable yet (F20-02/04). A peer
// whose identity receivers would refuse (peernetwork.Binding.Valid, e.g. no disco key yet) is left out, so one such
// peer never fails the whole configuration.
func configurationClaims(issuer string, now, expiry time.Time, generation int64, self networkBinding, peers []networkPeer, capVersion int) peernetwork.Configuration {
	out := peernetwork.Configuration{Version: 1, Issuer: issuer, Audience: peernetwork.ConfigurationAudience, IssuedAt: now.Unix(), ExpiresAt: expiry.Unix(), Generation: uint64(generation), Self: self.Binding, Peers: make([]peernetwork.Peer, 0, len(peers))}
	for _, p := range peers {
		if !p.Identity.Valid() {
			slog.Warn("network configuration omits a peer with an incomplete identity", "site", "endpoints.go:configurationClaims")
			continue
		}
		out.Peers = append(out.Peers, peernetwork.Peer{Identity: p.Identity.Binding, Scopes: p.Scopes, Endpoints: p.Identity.Endpoints, HomeRelay: p.Identity.HomeRelay})
	}
	// Ordered by endpoint id, as a delta's receiver rebuilds it (peernetwork.ConfigurationDelta.Rebuild).
	slices.SortFunc(out.Peers, func(a, b peernetwork.Peer) int { return strings.Compare(a.Identity.EndpointID, b.Identity.EndpointID) })
	// Before signing: a client strictly decodes, so it must not receive a field newer than its capability version.
	return out.ForCapVersion(capVersion)
}

// recordRelayTeams names teams on the endpoint's row before a grant that depends on them is signed. A name only goes with the
// grants made under it (endpointsUpdate, teams.fenceDepartingRelayTx): a later answer without the team ends no earlier grant.
const recordRelayTeams = `UPDATE paperboat.peer_network_identities SET ` + addRelayTeams + ` WHERE user_id=$1 AND endpoint_id=$2 AND NOT relay_teams @> $3::text[]`
const addRelayTeams = `relay_teams=ARRAY(SELECT DISTINCT unnest(relay_teams||$3::text[]))`

// generationBump allocates the next configuration generation of an endpoint whose answer turned out to have changed. It
// names the answer's teams again: another server may have ended the earlier grants, and with them the names, meanwhile.
const generationBump = `UPDATE paperboat.peer_network_identities SET config_generation=config_generation+1,` + addRelayTeams + ` WHERE user_id=$1 AND endpoint_id=$2 RETURNING config_generation`
