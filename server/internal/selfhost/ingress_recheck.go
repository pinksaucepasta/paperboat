package selfhost

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/nodeauth"
)

// A workspace's own edge is checked again, from outside, when its heartbeat comes from another address than its public ones, and every
// ingressRecheckEvery. While one of its addresses does not answer it is tried every ingressRecheckSoon, also after ingressFailures
// failures in a row, when its region says that it cannot be reached.
const (
	ingressRecheckEvery = 10 * time.Minute
	ingressRecheckSoon  = time.Minute
	ingressFailures     = 3
	ingressRechecks     = 32 // edges per pass
)

// ingressCheck is the last recheck of one edge.
type ingressCheck struct {
	at, next time.Time
	reported string // the address its heartbeat came from then
	failures int
}

// verifiedEdge is a workspace's own edge with the public addresses it was verified at, "" for a family it has none of.
type verifiedEdge struct {
	id, node, host, epoch, v4, v6, reported string
	pin, runtimeHash                        []byte
	failed                                  bool
	relayPort                               int // the TCP port of a relay, 0 for an edge
}

func (e verifiedEdge) moved() bool {
	return e.reported != "" && e.reported != e.v4 && e.reported != e.v6
}

// RecheckIngress keeps the public addresses of the verified edges workspaces run themselves at what answers from outside: a home
// server's address changes without anybody telling Paperboat. The address a heartbeat comes from is only a hint, since an edge can
// report through a proxy, over IPv6 or by a second line: it replaces an address that no longer answers, and only when the edge proves
// there that it is the same node. An edge no address of which answers is marked (public_ingress_failed_at), not withdrawn: a mistake of
// this server's own network must not take a customer's websites down. Machines dial the address too (own_edge_address_v1).
//
// Their own relays get an address only while their name leads nowhere: machines dial a relay with an address there alone
// (peernetwork.RegionalNode.DialHost), and its name may follow the server by itself or lead to it inside its own network. The machines
// that use one hear of a change at once. Run by the worker leader only.
//
// Prior art: pangolin (server/routers/gerbil/createExitNode.ts), headscale's embedded relay (hscontrol/derp/server) and netbird's
// relay publish the address their operator configured and notice no change; netbird keeps the address a peer connects from as
// information only (management/server/peer/peer.go ConnectionIP).
func (s *Service) RecheckIngress(ctx context.Context) error {
	rows, err := s.database.Pool().Query(ctx, `SELECT i.id,n.id,n.endpoint_host,n.process_epoch,coalesce(host(n.public_ingress_ipv4),''),coalesce(host(n.public_ingress_ipv6),''),
 coalesce(n.observation->>'reported_ip',''),n.tls_spki_sha256,i.runtime_hash,n.public_ingress_failed_at IS NOT NULL,
 CASE WHEN i.capability='relay' THEN coalesce(n.endpoint_tcp_port,0) ELSE 0 END
 FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 WHERE i.state='active' AND i.claim_complete AND i.scope_kind<>'global' AND (i.capability='relay' OR n.public_ingress_verified_at IS NOT NULL) AND `+nodeLiveSQL+` ORDER BY i.id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	now := s.now()
	checks := map[string]ingressCheck{} // only edges that report keep one: an edge that comes back is checked at once
	var due []verifiedEdge
	for rows.Next() {
		var e verifiedEdge
		if err := rows.Scan(&e.id, &e.node, &e.host, &e.epoch, &e.v4, &e.v6, &e.reported, &e.pin, &e.runtimeHash, &e.failed, &e.relayPort); err != nil {
			return err
		}
		check := s.ingressChecks[e.id]
		checks[e.id] = check
		if !now.Before(check.next) || e.moved() && e.reported != check.reported && now.Sub(check.at) >= ingressRecheckSoon {
			due = append(due, e)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	s.ingressChecks = checks
	slices.SortStableFunc(due, func(a, b verifiedEdge) int { return checks[a.id].at.Compare(checks[b.id].at) })
	due = due[:min(len(due), ingressRechecks)]
	done, errs := make([]ingressCheck, len(due)), make([]error, len(due))
	var probes sync.WaitGroup
	for i, e := range due {
		probes.Go(func() { done[i], errs[i] = s.recheckEdge(ctx, e, checks[e.id]) })
	}
	probes.Wait()
	if ctx.Err() != nil {
		return ctx.Err() // cut short: proves nothing about the edges
	}
	for i, e := range due {
		if errs[i] != nil {
			err = errs[i]
			continue
		}
		checks[e.id] = done[i]
	}
	return err
}

// recheckEdge probes one edge's addresses and records what changed.
func (s *Service) recheckEdge(ctx context.Context, e verifiedEdge, last ingressCheck) (ingressCheck, error) {
	now := s.now()
	check := ingressCheck{at: now, next: now.Add(ingressRecheckEvery), reported: e.reported}
	credential, err := s.RuntimeCredential(ctx, e.node)
	if errors.Is(err, nodeauth.ErrNotFound) {
		return check, nil // removed or expired meanwhile
	}
	if err != nil {
		return check, err
	}
	v4, v6, byName := s.answering(ctx, e, credential)
	if ctx.Err() != nil {
		return check, ctx.Err()
	}
	failed := v4 == "" && v6 == "" && !byName
	lost := !byName && (v4 == "" && e.v4 != "" || v6 == "" && e.v6 != "") || failed
	if lost {
		check.failures, check.next = last.failures+1, now.Add(ingressRecheckSoon)
	}
	if lost && check.failures < ingressFailures { // it may be a short break: only a new address counts yet
		failed = e.failed && failed
		if v4 == "" {
			v4 = e.v4
		}
		if v6 == "" {
			v6 = e.v6
		}
	}
	if e.relayPort != 0 {
		failed = false // machines dial its name
	}
	if failed {
		v4, v6 = e.v4, e.v6 // tried again until one answers
	}
	if v4 == e.v4 && v6 == e.v6 && failed == e.failed {
		return check, nil
	}
	// Fenced on all that was probed: an edge that changed meanwhile is looked at again on the next pass.
	changed := false
	err = s.database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE paperboat.control_tunnel_nodes n SET public_ingress_ipv4=NULLIF($5,'')::inet,public_ingress_ipv6=NULLIF($6,'')::inet,
 public_ingress_verified_at=CASE WHEN $7 THEN n.public_ingress_verified_at WHEN $5||$6<>'' THEN now() END,public_ingress_failed_at=CASE WHEN $7 THEN now() END
 WHERE n.id=$1 AND n.process_epoch=$2 AND n.endpoint_host=$3
 AND coalesce(host(n.public_ingress_ipv4),'')=$8 AND coalesce(host(n.public_ingress_ipv6),'')=$9
 AND EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.id=$4 AND i.node_id=n.id AND i.state='active' AND i.runtime_hash=$10)`,
			e.node, e.epoch, e.host, e.id, v4, v6, failed, e.v4, e.v6, e.runtimeHash)
		changed = err == nil && tag.RowsAffected() != 0
		if err != nil || !changed || e.relayPort == 0 { // a machine that lost an edge asks where it is by itself
			return err
		}
		_, err = tx.Exec(ctx, `SELECT paperboat.publish_account_topic(ARRAY(SELECT i.scope_id FROM paperboat.selfhost_installations i WHERE i.id=$1 AND i.scope_kind='account'
 UNION SELECT m.account_id FROM paperboat.selfhost_installations i JOIN paperboat.team_members m ON m.team_id=i.scope_id AND m.active WHERE i.id=$1 AND i.scope_kind='team'),'peer_network')`, e.id)
		return err
	})
	if err != nil {
		return check, err
	}
	if !changed {
		return ingressCheck{}, nil
	}
	slog.InfoContext(ctx, "selfhost_ingress_changed", "installation_id", e.id, "answers", !failed)
	return check, nil
}

// answering is the address of each family at which the edge answers as itself, "" for none: the one it has, else the one its heartbeat
// comes from, else the one DNS has for its name. byName: a relay that needs no address, because it answers at its name or only its own
// network can use that name.
func (s *Service) answering(ctx context.Context, e verifiedEdge, credential string) (v4, v6 string, byName bool) {
	var candidates []netip.Addr
	add := func(ip netip.Addr) {
		if ip = ip.Unmap(); s.ingressIP(ip, "") && !slices.Contains(candidates, ip) {
			candidates = append(candidates, ip)
		}
	}
	for _, address := range []string{e.v4, e.v6, e.reported} {
		if ip, err := netip.ParseAddr(address); err == nil {
			add(ip)
		}
	}
	lookup, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	named, lookupErr := net.DefaultResolver.LookupNetIP(lookup, "ip", e.host) // its own DNS may be gone: the other addresses count
	named = named[:min(len(named), 2)]
	for i, ip := range named {
		named[i] = ip.Unmap()
		add(ip)
	}
	if e.relayPort != 0 && (lookupErr != nil && e.v4 == "" && e.v6 == "" || slices.ContainsFunc(named, func(ip netip.Addr) bool { return !s.ingressIP(ip, "") })) {
		return "", "", true
	}
	answers := make([]bool, len(candidates))
	var probes sync.WaitGroup
	for i, ip := range candidates {
		probes.Go(func() { answers[i] = s.answersAt(ctx, e, credential, ip) })
	}
	probes.Wait()
	for i, ip := range candidates {
		switch {
		case !answers[i]:
		case e.relayPort != 0 && slices.Contains(named, ip):
			return "", "", true
		case ip.Is4() && v4 == "":
			v4 = ip.String()
		case ip.Is6() && v6 == "":
			v6 = ip.String()
		}
	}
	if v4 != "" && e.v6 == "" && v6 == e.reported {
		v6 = "" // an edge verified on IPv4 alone does not get an IPv6 address because it reports over it
	}
	return v4, v6, false
}

func (s *Service) answersAt(ctx context.Context, e verifiedEdge, credential string, ip netip.Addr) bool {
	if s.probeAddress != nil {
		return s.probeAddress(ip, e.node)
	}
	if len(e.pin) != sha256.Size {
		return false
	}
	if e.relayPort != 0 { // it answers no challenge, but only the machine it was enrolled on has its TLS key
		dialer := tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: PinnedTransport(e.pin, "").TLSClientConfig}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), strconv.Itoa(e.relayPort)))
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}
	_, _, err := probeAddresses(ctx, e.host, []netip.Addr{ip}, e.node, credential, false, func(ip netip.Addr) bool { return s.ingressIP(ip, "") }, func(ip netip.Addr) *http.Transport { return pinnedIngressTransport(e.pin, ip) })
	return err == nil
}
