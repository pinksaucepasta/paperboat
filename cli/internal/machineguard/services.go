//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/localdns"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// Published LAN services (CONTRACT §5, v1.2): each gets an address of the uid's service claim book
// (127.100.128.0/17) and one listener per known port there, on every OS alike. The daemon forwards each connection
// to the publishing machine, which dials the LAN target.

var errInvalidService = errors.New("invalid protected service listener")

// validServiceName admits <service>.<machine>.<domain>: a non-numeric service label (numbers are ports) above one
// machine name.
func validServiceName(host, domain string) bool {
	label, machine, ok := strings.Cut(host, ".")
	return ok && splitdns.ValidBrowserLabel(label) && !splitdns.NumericBrowserLabel(label) && validName(machine, domain)
}

func validServiceAddressText(ip string) bool {
	address, err := netip.ParseAddr(ip)
	return err == nil && validServiceAddress(address)
}

// assignServiceClaim gives a service listener request its address from uid's claim for (account, service).
// Registry lock held.
func (g *guardServer) assignServiceClaim(uid string, in request) (request, error) {
	preferred, err := netip.ParseAddr(in.IP)
	if err != nil {
		return in, errors.New("invalid preferred service address")
	}
	if !validClaimField(in.Account) || !validClaimField(in.Service) || in.Machine != "" {
		return in, listenerRefusal{reason: "a service address request needs a valid account and service id"}
	}
	ip, err := g.serviceClaims.assign(claimKey{UID: uid, Account: in.Account, Machine: in.Service}, preferred, time.Now())
	if err != nil {
		return in, err
	}
	in.IP = ip
	return in, nil
}

// acquireService binds one service listener at in.Port. Registry lock held; in.IP is the claimed address
// (assignServiceClaim).
func (g *guardServer) acquireService(ctx context.Context, conn controlConn, uid string, in request) (net.Listener, error) {
	domain, err := selectedBrowserDomain(g.cfg.StateDir, uid)
	if err != nil {
		return nil, err
	}
	if !validServiceName(in.Hostname, domain) || !validServiceAddressText(in.IP) || in.Port < 1 || in.Port > 65535 {
		return nil, errInvalidService
	}
	key := net.JoinHostPort(in.IP, strconv.Itoa(in.Port))
	for other, aliases := range g.aliases {
		if _, exists := aliases[in.Hostname]; exists && g.sameNamespace(other, uid) {
			return nil, errors.New("service name conflicts with an active browser alias")
		}
	}
	if lease, exists := g.leases[key]; exists && lease.owner != nil && lease.owner != conn && lease.uid == uid &&
		g.awaitDeparture(ctx, lease.owner) {
		return g.acquireService(ctx, conn, uid, in) // the same user's reconnect raced its old connection's withdrawal
	}
	if _, exists := g.leases[key]; exists {
		return nil, listenerRefusal{reason: "protected listener is already owned by another connection"}
	}
	if g.serviceListenersFull(uid) {
		return nil, listenerRefusal{reason: "machine guard service listener limit reached for this OS user"}
	}
	if err := g.reserveName(uid, in.Hostname); err != nil {
		return nil, err
	}
	bind := key
	if portRedirects && !directBind.Load() {
		bind = net.JoinHostPort(in.IP, "0") // the redirect rule sends the service's port here
	}
	listener, err := listenProtected(ctx, bind, g.cfg.LoopbackCIDR)
	if err != nil {
		return nil, fmt.Errorf("create protected service listener: %w", err)
	}
	// Service leases are never handed to the next guard process (keeps): the stored name carries no service.
	g.leases[key] = &guardedLease{hostname: in.Hostname, ip: in.IP, port: in.Port, uid: uid, owner: conn, listener: listener, service: in.Service}
	g.policyPending = true
	return listener, nil
}

// serviceListenersFull bounds uid's service listeners on their own, so services never take machines' room.
func (g *guardServer) serviceListenersFull(uid string) bool {
	owned, total := 0, 0
	for _, lease := range g.leases {
		if lease.service == "" {
			continue
		}
		total++
		if lease.uid == uid {
			owned++
		}
	}
	return owned >= maxUserServiceListeners || total >= maxHostServiceListeners
}

// releaseAbsentServices holds uid's service claims of account that are not in services ("service_claims").
func (g *guardServer) releaseAbsentServices(uid string, in request) error {
	if len(in.Services) > maxClaimServices {
		return errors.New("too many services")
	}
	present := make(map[string]bool, len(in.Services))
	for _, service := range in.Services {
		present[service] = true
	}
	if len(present) == 0 {
		// An account whose last service was unpublished sends an empty set: services, unlike machines, have no
		// "offline until revoked" state, so an empty complete set releases them all into the hold.
		for name, value := range g.serviceClaims.Claims {
			if key, ok := parseClaimKey(name); ok && key.UID == uid && key.Account == in.Account && value.HeldUntil.IsZero() {
				value.HeldUntil = time.Now().Add(claimHold)
				g.serviceClaims.Claims[name] = value
			}
		}
		return g.persist()
	}
	if err := g.serviceClaims.releaseAbsent(uid, in.Account, present, time.Now()); err != nil {
		return err
	}
	return g.persist()
}

// dnsZone is what the local DNS server answers: every published service name with the addresses serving it (one
// per OS user that publishes it: DNS queries cannot be attributed to a user, and a client tries the next address
// when the firewall refuses one), under every local access domain; and the default domain the OS sends here.
// Registry lock held.
func (g *guardServer) dnsZone() (localdns.Zone, string) {
	zone := localdns.Zone{Services: map[string][]netip.Addr{}}
	for _, names := range g.names {
		for name, ip := range names {
			address, err := netip.ParseAddr(ip)
			if err != nil || !validServiceAddress(address) || slices.Contains(zone.Services[name], address) {
				continue
			}
			zone.Services[name] = append(zone.Services[name], address)
		}
	}
	for _, addrs := range zone.Services {
		slices.SortFunc(addrs, func(a, b netip.Addr) int { return a.Compare(b) })
	}
	loaded, err := loadBrowserDomains(g.cfg.StateDir)
	if err != nil {
		return zone, ""
	}
	for domain := range loaded.approved() {
		zone.Domains = append(zone.Domains, domain)
	}
	slices.Sort(zone.Domains)
	return zone, loaded.Default
}
