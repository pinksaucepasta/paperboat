package peersessions

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

// relayNodeTTL is how long one account's eligible relay nodes are reused across configuration requests. The rows
// are heartbeat state (a node counts while it reported in the last 15 s), so a few seconds keep them as fresh as
// the registry while an idle fleet reads them once per account per interval instead of twice per request.
const relayNodeTTL = 5 * time.Second

// maxRelayNodeAccounts bounds the cache; past it, expired entries are swept.
const maxRelayNodeAccounts = 10_000

// maximumRelayNodeRows bounds one read: more than the regional candidates and the 32 relays a grant set names.
const maximumRelayNodeRows = 256

// relayNodeRow is one ready relay node an account may use, with the columns regional candidates and relay grants read.
type relayNodeRow struct {
	id, processEpoch, region, failureDomain, host, state string
	tunnelHost                                           string // selfhost.TunnelHostSQL: the co-located edge's tunnel name
	nodeGeneration                                       int64
	roles, transports, pin                               []byte
	tcpPort, quicPort                                    int
	observed, expires, capacityAt                        time.Time
	drain                                                sql.NullTime
	ingressIPv4, ingressIPv6                             sql.NullString
	selfHosted, relay                                    bool
	// onlyTeams: the endpoint may use the relay for connections of teams, not for those of its own workspace.
	onlyTeams bool
	teams     []string // of the account, whose connections the relay may carry; empty in a team machine's list
	keep      bool     // meetOnTeamRelays
}

// carries reports whether the relay may carry a connection that belongs to these teams.
func (n relayNodeRow) carries(teams []string) bool {
	return slices.ContainsFunc(teams, func(team string) bool { return slices.Contains(n.teams, team) })
}

// meetOnTeamRelays settles where a personal machine and the logins of a team it is shared with meet. The machine is reached at its home
// relay, which can be one the team does not have, as the owner's own is. Then both sides take the same relay of the team (teamRelay): the
// machine stays connected to it beside its home (keep), and for the login it is the machine's home. doc is shared and stays as it is.
// Both sides choose from all relays, and only then are they cut to those an answer names (answerRelays).
func meetOnTeamRelays(nodes []relayNodeRow, doc *policyDoc) ([]relayNodeRow, []networkPeer) {
	if doc.self.Role != peernetwork.RoleMachine {
		peers := slices.Clone(doc.peers)
		for i, p := range peers {
			if p.shared {
				peers[i].Identity.HomeRelay = sharedHome(nodes, p)
			}
		}
		return answerRelays(nodes, doc.self.HomeRelay, peers), peers
	}
	nodes = slices.Clone(nodes)
	seen := map[string]bool{}
	for _, p := range doc.peers {
		for _, team := range p.teams {
			if seen[team] {
				continue
			}
			seen[team] = true
			if relay := teamRelay(nodes, doc.self.EndpointID, doc.self.HomeRelay, team); relay != doc.self.HomeRelay {
				for i := range nodes {
					nodes[i].keep = nodes[i].keep || nodes[i].id == relay
				}
			}
		}
	}
	return answerRelays(nodes, doc.self.HomeRelay, doc.peers), doc.peers
}

// answerRelays keeps the MaxRegionalCandidates relays an answer names, in their order. Half of them are for the endpoint's own workspace
// first, so that no team pushes its relays out. Then come those it needs to meet its peers: the ones to stay connected to, its home and
// its peers' homes. The rest is its workspace's, then the teams', of every region first.
func answerRelays(nodes []relayNodeRow, home string, peers []networkPeer) []relayNodeRow {
	const limit = peernetwork.MaxRegionalCandidates
	if len(nodes) <= limit {
		return nodes
	}
	needed := map[string]bool{home: true}
	for _, p := range peers {
		needed[p.Identity.HomeRelay] = true
	}
	var own, meet, teams []relayNodeRow
	for _, n := range regionOrder(nodes) {
		if n.keep || needed[n.id] {
			meet = append(meet, n)
		}
		if n.onlyTeams {
			teams = append(teams, n)
		} else {
			own = append(own, n)
		}
	}
	first := min(len(own), limit/2)
	kept := make(map[string]bool, limit)
	for _, n := range slices.Concat(own[:first], meet, own[first:], teams) {
		if len(kept) < limit {
			kept[n.id] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(nodes), func(n relayNodeRow) bool { return !kept[n.id] })
}

// sharedHome is where a login finds the machine p: at its home if one of the teams has that relay, else at the first team's teamRelay.
func sharedHome(nodes []relayNodeRow, p networkPeer) string {
	first := ""
	for _, team := range p.teams {
		relay := teamRelay(nodes, p.Identity.EndpointID, p.Identity.HomeRelay, team)
		if relay != "" && relay == p.Identity.HomeRelay {
			return relay
		}
		first = cmp.Or(first, relay)
	}
	return cmp.Or(first, p.Identity.HomeRelay)
}

// teamRelay is the relay of the team at which its logins find the machine: the machine's home if the team has it, else one of the team's
// own servers, else one of Paperboat's, the same for everybody who asks. "" when the team has none.
func teamRelay(nodes []relayNodeRow, machine, home, team string) string {
	best, own, lowest := "", false, [sha256.Size]byte{}
	for _, n := range nodes {
		if !n.relay || !slices.Contains(n.teams, team) {
			continue
		}
		if n.id == home {
			return home
		}
		rank := sha256.Sum256([]byte(machine + "\x00" + n.id))
		if best == "" || n.selfHosted && !own || n.selfHosted == own && bytes.Compare(rank[:], lowest[:]) < 0 {
			best, own, lowest = n.id, n.selfHosted, rank
		}
	}
	return best
}

type relayNodeEntry struct {
	at   time.Time
	seq  uint64   // policyCache.begin before the read: a notice for one of keys since then ends the entry
	keys []string // the account and the teams whose relays are in rows
	rows []relayNodeRow
}

type relayNodeCache struct {
	mu      sync.Mutex
	entries map[string]relayNodeEntry
}

// endpointRelays are the relayNodes of the endpoint doc is for: those of the workspace it is in, for a login also those of the teams its
// account is in and for a personal machine those of the teams it is shared with, for these teams' connections alone (relayGrants).
func (s *NetworkService) endpointRelays(ctx context.Context, conn dbConn, doc *policyDoc, now time.Time) ([]relayNodeRow, error) {
	rows, err := s.relayNodes(ctx, conn, doc.self.AccountID, doc.team, now)
	if err != nil || doc.self.Role != peernetwork.RoleMachine {
		return rows, err
	}
	return slices.DeleteFunc(slices.Clone(rows), func(n relayNodeRow) bool {
		return n.onlyTeams && !slices.ContainsFunc(doc.peers, func(p networkPeer) bool { return n.carries(p.teams) })
	}), nil
}

// relayNodes are the ready relay nodes the logins and personal machines of account may use, or with a team the machines account has in it, in (region, load, id) order: inside a region the least loaded
// relay is first (paperboat.node_load_percent, unknown load last), and the client, which picks the region by round trip,
// uses the first relay the server lists in it. A managed relay the load rule holds out (paperboat.node_load_out,
// decided by the worker leader: at or above the load-out percent, back below the load-in percent, never the last of a
// region) is left out of the list. At most maximumRelayNodeRows, the workspace's own first and of every region one before a second
// (answerRelays cuts them for an answer); the cache TTL bounds how fast the list reacts.
func (s *NetworkService) relayNodes(ctx context.Context, conn dbConn, account, team string, now time.Time) ([]relayNodeRow, error) {
	cached := account + "\x00" + team
	s.nodes.mu.Lock()
	e, ok := s.nodes.entries[cached]
	s.nodes.mu.Unlock()
	if ok && now.Sub(e.at) >= 0 && now.Sub(e.at) < relayNodeTTL && !slices.ContainsFunc(e.keys, func(key string) bool { return s.cache.noticed(e.seq, key) }) {
		return e.rows, nil
	}
	seq, _ := s.cache.begin()
	rows, err := conn.QueryContext(ctx, `SELECT id,node_generation,process_epoch,x.region,failure_domain,array_to_json(roles),array_to_json(transports),coalesce(endpoint_host,''),coalesce(endpoint_tcp_port,0),coalesce(endpoint_quic_port,0),state,last_heartbeat_at,registry_expires_at,capacity_observed_at,drain_deadline,tls_spki_sha256,
 EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=control_tunnel_nodes.id AND i.scope_kind IN ('account','team')),
 roles @> ARRAY['relay']::text[] AND transports @> ARRAY['derp_quic']::text[],
 CASE WHEN public_ingress_verified_at IS NOT NULL THEN host(public_ingress_ipv4) END,CASE WHEN public_ingress_verified_at IS NOT NULL THEN host(public_ingress_ipv6) END,`+selfhost.TunnelHostSQL("control_tunnel_nodes")+`,
 x.only_teams,array_to_json(CASE WHEN $4='' THEN ARRAY(SELECT m.team_id FROM paperboat.team_members m JOIN paperboat.teams t ON t.team_id=m.team_id AND t.deleted_at IS NULL AND NOT t.suspended
  WHERE m.account_id=$1 AND m.active AND paperboat.relay_workspace_eligible_v1(id,$1,m.team_id) ORDER BY m.team_id) ELSE '{}' END)
 FROM paperboat.control_tunnel_nodes CROSS JOIN LATERAL (SELECT paperboat.node_region_v1(id,CASE WHEN $4='' THEN 'account' ELSE 'team' END,CASE WHEN $4='' THEN $1 ELSE $4 END) AS region,
  NOT paperboat.relay_workspace_eligible_v1(id,$1,nullif($4,'')) AS only_teams) x WHERE x.region IS NOT NULL AND (NOT x.only_teams OR $4='' AND paperboat.node_pool_eligible(id,$1,'relay')) AND state='ready' AND ready AND last_heartbeat_at>$2::timestamptz-interval '15 seconds' AND registry_expires_at>$2::timestamptz AND capacity_observed_at>$2::timestamptz-interval '15 seconds' AND drain_deadline IS NULL AND NOT EXISTS (SELECT 1 FROM paperboat.node_load_out l WHERE l.node_id=control_tunnel_nodes.id AND l.out_for_load) ORDER BY x.only_teams,row_number() OVER (PARTITION BY x.only_teams,x.region ORDER BY paperboat.node_load_percent(id) NULLS LAST,id),x.region LIMIT $3`,
		account, now, maximumRelayNodeRows, team)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out, keys := make([]relayNodeRow, 0, 8), []string{"account:" + account, "team:" + team}
	for rows.Next() {
		var n relayNodeRow
		var teams []byte
		if err := rows.Scan(&n.id, &n.nodeGeneration, &n.processEpoch, &n.region, &n.failureDomain, &n.roles, &n.transports, &n.host, &n.tcpPort, &n.quicPort, &n.state, &n.observed, &n.expires, &n.capacityAt, &n.drain, &n.pin,
			&n.selfHosted, &n.relay, &n.ingressIPv4, &n.ingressIPv6, &n.tunnelHost, &n.onlyTeams, &teams); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(teams, &n.teams); err != nil {
			return nil, err
		}
		for _, t := range n.teams {
			if key := "team:" + t; !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortStableFunc(out, func(a, b relayNodeRow) int { return strings.Compare(a.region, b.region) })
	s.nodes.mu.Lock()
	if s.nodes.entries == nil || len(s.nodes.entries) >= maxRelayNodeAccounts {
		s.nodes.entries = freshRelayNodes(s.nodes.entries, now)
	}
	s.nodes.entries[cached] = relayNodeEntry{at: now, seq: seq, keys: keys, rows: slices.Clip(out)}
	s.nodes.mu.Unlock()
	return out, nil
}

// regionOrder is the first relay of every region by id, then the second of every region, and so on. By id and not by load, so that both
// ends of a connection keep the same ones.
func regionOrder(rows []relayNodeRow) []relayNodeRow {
	byID := slices.Clone(rows)
	slices.SortFunc(byID, func(a, b relayNodeRow) int { return strings.Compare(a.id, b.id) })
	place, seen := make(map[string]int, len(rows)), map[string]int{}
	for _, n := range byID {
		// A workspace's own relays are counted apart: a team's do not take their place in a region.
		of := fmt.Sprint(n.onlyTeams, n.region)
		place[n.id] = seen[of]
		seen[of]++
	}
	slices.SortStableFunc(byID, func(a, b relayNodeRow) int { return cmp.Compare(place[a.id], place[b.id]) })
	return byID
}

// freshRelayNodes keeps the unexpired entries (a fresh map when every entry is still fresh and the bound is reached).
func freshRelayNodes(entries map[string]relayNodeEntry, now time.Time) map[string]relayNodeEntry {
	kept := make(map[string]relayNodeEntry, len(entries))
	for k, e := range entries {
		if now.Sub(e.at) < relayNodeTTL {
			kept[k] = e
		}
	}
	if len(kept) >= maxRelayNodeAccounts {
		return map[string]relayNodeEntry{}
	}
	return kept
}
