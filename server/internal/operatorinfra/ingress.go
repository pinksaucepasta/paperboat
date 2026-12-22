package operatorinfra

import (
	"bytes"
	"context"
	"crypto/sha256"
	"log/slog"
	"net/netip"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

// ingressProbe is a finished probe of one node: what was probed and the addresses it answered from.
type ingressProbe struct {
	node, host, epoch string
	revision          int64
	runtimeHash       []byte
	v4, v6            any
}

// claimedAddressesSQL are the public addresses node n was claimed at, NULL without a DNS publisher (its name is asked).
const claimedAddressesSQL = `(SELECT i.endpoint_addresses FROM paperboat.selfhost_installations i WHERE i.node_id=n.id AND i.state='active')`

// probeNodeIngress probes a ready managed edge's public addresses, or only the given one, with its own credential
// (revision 0: the current one).
// It holds no transaction: the probe takes up to 12 s and recordNodeIngress re-checks everything it read.
// Prior art: teleport lib/backend/backend.go ConditionalUpdate (read, work outside the backend, compare-and-set write).
func (s *Service) probeNodeIngress(ctx context.Context, node string, revision int64, only netip.Addr) (ingressProbe, error) {
	var host, epoch string
	var cipher, runtimeHash, pin []byte
	var addresses []string
	err := s.store.Pool().QueryRow(ctx, `SELECT n.endpoint_host,n.process_epoch,m.runtime_ciphertext,m.runtime_hash,m.revision,n.tls_spki_sha256,`+claimedAddressesSQL+` FROM control_tunnel_nodes n JOIN managed_node_authority m ON m.node_id=n.id JOIN operator_regions r ON r.id=m.region_id WHERE n.id=$1 AND ($2=0 OR m.revision=$2) AND m.retired_at IS NULL AND r.enabled AND n.state='ready' AND n.ready AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now() AND 'edge'=ANY(n.roles)`, node, revision).Scan(&host, &epoch, &cipher, &runtimeHash, &revision, &pin, &addresses)
	if err == pgx.ErrNoRows {
		return ingressProbe{}, ErrConflict
	}
	if err != nil {
		return ingressProbe{}, err
	}
	credential, err := secrets.Decrypt(s.key, cipher)
	if err != nil {
		return ingressProbe{}, err
	}
	check := sha256.Sum256([]byte(credential))
	if !bytes.Equal(check[:], runtimeHash) {
		return ingressProbe{}, ErrConflict
	}
	probeCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if only.IsValid() {
		addresses = []string{only.String()}
	}
	v4, v6, err := s.probeIngress(probeCtx, host, addresses, node, credential, pin)
	if err != nil {
		return ingressProbe{}, ErrConflict
	}
	return ingressProbe{node: node, host: host, epoch: epoch, revision: revision, runtimeHash: runtimeHash, v4: v4, v6: v6}, nil
}

// recordNodeIngress records a probe's addresses, fenced on the probed process epoch, endpoint, revision and
// credential: a node that changed while it was probed is not marked verified.
func recordNodeIngress(ctx context.Context, exec interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, p ingressProbe) error {
	tag, err := exec.Exec(ctx, `UPDATE control_tunnel_nodes n SET public_ingress_ipv4=$3::inet,public_ingress_ipv6=$4::inet,public_ingress_verified_at=now() WHERE n.id=$1 AND n.process_epoch=$2 AND n.endpoint_host=$5 AND n.state='ready' AND n.ready AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now() AND 'edge'=ANY(n.roles) AND EXISTS (SELECT 1 FROM managed_node_authority m JOIN operator_regions r ON r.id=m.region_id WHERE m.node_id=n.id AND m.revision=$6 AND m.runtime_hash=$7 AND m.retired_at IS NULL AND r.enabled)`, p.node, p.epoch, p.v4, p.v6, p.host, p.revision, p.runtimeHash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return nil
}

// Ingress retry backoff: a node whose probe fails is tried again after ingressRetryFirst, doubling up to ingressRetryMax.
const (
	ingressRetryFirst = 15 * time.Second
	ingressRetryMax   = 10 * time.Minute
	ingressBatch      = 64
)

type ingressRetry struct {
	failures int
	next     time.Time
}

// ReconcileIngress verifies, without an operator, every ready managed edge whose ingress is not verified: a new node,
// or one whose endpoint changed (update clears the verification). Failed probes back off per node. Run by the worker
// leader only. The verify-ingress action stays as a manual re-check.
// Prior art: the self-hosted equivalent, selfhost.Service.ReconcileIngress.
func (s *Service) ReconcileIngress(ctx context.Context) error {
	rows, err := s.store.Pool().Query(ctx, `SELECT n.id FROM paperboat.control_tunnel_nodes n
JOIN paperboat.managed_node_authority m ON m.node_id=n.id AND m.retired_at IS NULL
JOIN paperboat.operator_regions r ON r.id=m.region_id AND r.enabled
WHERE n.state='ready' AND n.ready AND n.public_ingress_verified_at IS NULL AND 'edge'=ANY(n.roles)
 AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now() ORDER BY n.id LIMIT $1`, ingressBatch)
	if err != nil {
		return err
	}
	nodes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	now := time.Now()
	s.ingressMu.Lock()
	retries := make(map[string]ingressRetry, len(nodes)) // only nodes still waiting keep a backoff
	for _, node := range nodes {
		if r, ok := s.ingressRetries[node]; ok {
			retries[node] = r
		}
	}
	s.ingressRetries = retries
	s.ingressMu.Unlock()
	for _, node := range nodes {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.ingressMu.Lock()
		r := s.ingressRetries[node]
		s.ingressMu.Unlock()
		if now.Before(r.next) {
			continue
		}
		p, err := s.probeNodeIngress(ctx, node, 0, netip.Addr{})
		if err == nil {
			err = recordNodeIngress(ctx, s.store.Pool(), p) // one fenced statement: no transaction needed
		}
		s.ingressMu.Lock()
		if err == nil {
			delete(s.ingressRetries, node)
		} else {
			r.failures++
			r.next = now.Add(min(ingressRetryFirst<<min(r.failures-1, 10), ingressRetryMax))
			s.ingressRetries[node] = r
			slog.WarnContext(ctx, "managed_ingress_verify_failed", "node_id", node, "failures", r.failures, "retry_at", r.next, "error", err)
		}
		s.ingressMu.Unlock()
	}
	return nil
}

// A verified edge's IPv6 address leaves the public names after this many probes in a row failed (one per worker tick,
// 15 s apart) and returns after this many in a row passed. Its IPv4 address stays: visitors fall back to it, so a wrong
// verdict (this server's own IPv6 is broken) costs nothing. An edge without IPv6 is never probed.
// Prior art: cloudflared leaves IPv6 for IPv4 for a while when an IPv6 edge address fails
// (edgediscovery/allregions/region.go GetAnyAddress, GiveBack).
const (
	ipv6OutAfter  = 3
	ipv6BackAfter = 5
	ipv6Probes    = 16 // at once
)

// ReconcileIngressIPv6 keeps public_ingress_ipv6 of every verified serving edge at what really answers: the edge was
// claimed with that address, but a route, a firewall or a listener can break IPv6 alone while its heartbeat goes on.
// Run by the worker leader only.
func (s *Service) ReconcileIngressIPv6(ctx context.Context) error {
	rows, err := s.store.Pool().Query(ctx, `SELECT n.id,a.address,n.public_ingress_ipv6 IS NOT NULL FROM paperboat.control_tunnel_nodes n
JOIN paperboat.managed_node_authority m ON m.node_id=n.id AND m.retired_at IS NULL
JOIN paperboat.operator_regions r ON r.id=m.region_id AND r.enabled
CROSS JOIN LATERAL unnest(`+claimedAddressesSQL+`) a(address)
WHERE a.address LIKE '%:%' AND n.state='ready' AND n.ready AND n.public_ingress_verified_at IS NOT NULL AND 'edge'=ANY(n.roles)
 AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now() ORDER BY n.id`)
	if err != nil {
		return err
	}
	type edge struct {
		ID, Address string
		Published   bool
	}
	edges, err := pgx.CollectRows(rows, pgx.RowToStructByPos[edge])
	if err != nil {
		return err
	}
	passed := make([]*ingressProbe, len(edges))
	failed := make([]error, len(edges))
	var probes sync.WaitGroup
	slots := make(chan struct{}, ipv6Probes)
	for i, e := range edges {
		address, err := netip.ParseAddr(e.Address)
		if err != nil {
			return err
		}
		probes.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if p, err := s.probeNodeIngress(ctx, e.ID, 0, address); err != nil {
				failed[i] = err
			} else {
				passed[i] = &p
			}
		})
	}
	probes.Wait()
	if ctx.Err() != nil {
		return ctx.Err() // cut short: proves nothing about the edges
	}
	streaks := make(map[string]int, len(edges)) // probes in a row that disagree with what is published
	for i, e := range edges {
		answers := passed[i] != nil
		if answers == e.Published {
			continue
		}
		streaks[e.ID] = s.ipv6Streaks[e.ID] + 1
		if answers && streaks[e.ID] >= ipv6BackAfter {
			tag, err := s.store.Pool().Exec(ctx, `UPDATE paperboat.control_tunnel_nodes SET public_ingress_ipv6=$4::inet WHERE id=$1 AND process_epoch=$2 AND endpoint_host=$3 AND public_ingress_verified_at IS NOT NULL`, e.ID, passed[i].epoch, passed[i].host, e.Address)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 {
				slog.InfoContext(ctx, "managed_ingress_ipv6_published", "node_id", e.ID, "address", e.Address)
			}
			delete(streaks, e.ID)
		} else if !answers && streaks[e.ID] >= ipv6OutAfter {
			if _, err := s.store.Pool().Exec(ctx, `UPDATE paperboat.control_tunnel_nodes SET public_ingress_ipv6=NULL WHERE id=$1 AND public_ingress_ipv6=$2::inet`, e.ID, e.Address); err != nil {
				return err
			}
			slog.ErrorContext(ctx, "managed_ingress_ipv6_withdrawn", "node_id", e.ID, "address", e.Address, "error", failed[i])
			delete(streaks, e.ID)
		}
	}
	s.ipv6Streaks = streaks
	return nil
}
