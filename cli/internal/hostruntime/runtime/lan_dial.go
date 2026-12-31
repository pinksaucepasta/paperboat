//go:build darwin || linux || windows

package runtime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/appidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnelmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/neterr"
	"github.com/pinksaucepasta/paperboat/shared/admission"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

const (
	lanResolveTimeout = 7 * time.Second // over the 5 s a resolver gives a name server that is gone, so the next one is asked
	lanDialTimeout    = 8 * time.Second // resolve and connect, all addresses together: under the client's 10 s wait, so its answer arrives
	lanScopeLimit     = 4096            // LAN admissions waiting for their dial
	lanScopesPerGrant = 64              // per access session, so one viewer cannot fill the machine's table
	lanDialAddresses  = 4               // resolved addresses tried per flow
	lanFollowedDial   = 4 * time.Second // of lanDialTimeout for a followed device, leaving the rest to look for it
)

// errLANTargetRefused is a LAN or exit target the remote machine will not dial (reply byte "blocked").
var errLANTargetRefused = server.ErrPrivateTargetBlocked

// lanDialer is the one binding-aware dialer of private flows, used by the dispatch and the direct paths. Loopback
// kinds dial their signed loopback target as before. The LAN kinds dial only addresses this machine resolved itself
// and checked, and dial the checked literal (no second resolution, so a rebinding DNS answer cannot move the flow).
// Its validate is the LAN kinds' native-private validator: the server's authorize answer (re-run for the life of
// the flow by the admission lease) gives the published service's target, which dial then enforces.
// Prior art: tailscale wgengine/netstack/netstack.go forwardTCP and netbird client/firewall/uspfilter/forwarder
// dial the flow's IP literal, never a name.
type lanDialer struct {
	authorize              func(context.Context, nativeprivate.Binding) (nativePrivateAuthority, error)
	machineID, bootID      string
	installationGeneration int64
	lookup                 func(ctx context.Context, host string) ([]netip.Addr, error)
	interfaces             func() ([]netip.Prefix, error) // this machine's own addresses with their subnets
	dial                   func(ctx context.Context, network, address string) (net.Conn, error)
	// follows and movedFrom find a published device that no longer answers where it was (lanRequestService); nil: none.
	follows   func(ip netip.Addr) bool
	movedFrom func(ctx context.Context, ip netip.Addr) bool
	// away is why this machine is not in the network of a published service now (lanRequestService); nil: not asked.
	away func(ctx context.Context, service wire.WatchedService) error
	// reached hears which port of a published or found device a connection just opened; nil: nobody does.
	reached func(target string, port int)

	mu     sync.Mutex
	scopes map[lanScopeKey]lanScope
	// deniedNames are the last answers for names in deny rules.
	deniedNames map[string]deniedName
}

// deniedName is what a name in a deny rule last resolved to.
type deniedName struct {
	addrs []netip.Addr
	at    time.Time
}

const deniedNameFresh = 30 * time.Second

type lanScopeKey struct{ access, kind, target string }

// lanScope is what one admitted LAN binding may reach: exactly one published host, any address inside a published
// subnet, or (exit) any public address.
type lanScope struct {
	kind   string // "host", "subnet" or "exit"
	host   string // host: the published IP or DNS name
	subnet netip.Prefix
	until  time.Time
	dialed bool                // a flow used it: it is renewed for as long as the flow runs and no longer counts as an admission
	at     wire.WatchedService // host and subnet: the service, for its network
	denied []string            // targets a deny rule closes to this grant
	to     []netip.Addr        // what its flows were connected to: a name's addresses, checked again at every renewal
	flows  int                 // running now: the scope and to stay until they end, also while the server cannot renew them
}

func newLANDialer(authorize func(context.Context, nativeprivate.Binding) (nativePrivateAuthority, error), machineID, bootID string, installationGeneration int64) *lanDialer {
	return &lanDialer{authorize: authorize, machineID: machineID, bootID: bootID, installationGeneration: installationGeneration,
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		interfaces: lanscan.InterfacePrefixes, dial: productionNativePrivateDial}
}

// validate admits a LAN binding for this machine at the server and records its scope for dial.
func (d *lanDialer) validate(ctx context.Context, binding nativeprivate.Binding) error {
	if !nativeprivate.LAN(binding.ResourceKind) || binding.OwnerEndpointID != d.machineID || binding.InstallationGeneration != d.installationGeneration || binding.BootID != d.bootID {
		return admission.ErrRevoked
	}
	if err := binding.ValidateShape(); err != nil {
		return errors.Join(admission.ErrRevoked, err)
	}
	authority, err := d.authorize(ctx, binding)
	if err != nil {
		return err
	}
	scope, err := lanScopeFor(binding, authority)
	if err != nil {
		return errors.Join(admission.ErrRevoked, err)
	}
	key := lanScopeKey{binding.AccessSessionID, binding.ResourceKind, binding.TargetAddress}
	scope.denied = authority.Denied
	d.mu.Lock()
	running := slices.Clone(d.scopes[key].to)
	d.mu.Unlock()
	if closed, err := d.closed(ctx, running, scope.denied); err != nil {
		return err
	} else if closed {
		return errors.Join(admission.ErrRevoked, server.ErrPrivateTargetDenied)
	}
	if len(running) > 0 {
		if err := d.inNetwork(ctx, scope, running); err != nil {
			return errors.Join(admission.ErrRevoked, err)
		}
	}
	now := serverclock.Now().UTC()
	scope.until = now.Add(lanDialTimeout) // dial follows at once; the lease re-validates the running flow
	if binding.ExpiresAt.Before(scope.until) {
		scope.until = binding.ExpiresAt
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.scopes == nil {
		d.scopes = map[lanScopeKey]lanScope{}
	}
	for key, known := range d.scopes {
		if known.flows == 0 && !known.until.After(now) {
			delete(d.scopes, key)
		}
	}
	if known, ok := d.scopes[key]; ok {
		// Another binding of the same session and target must not shorten a running flow's window.
		if known.until.After(scope.until) {
			scope.until = known.until
		}
		scope.dialed, scope.to, scope.flows = known.dialed, known.to, known.flows
	} else {
		waiting, sameGrant := 0, 0
		for other, known := range d.scopes {
			if known.dialed {
				continue // bounded by the running flows, which are limited where they are accepted
			}
			waiting++
			if other.access == key.access {
				sameGrant++
			}
		}
		if sameGrant >= lanScopesPerGrant || waiting >= lanScopeLimit {
			return errors.New("too many LAN flows are being admitted for this access; retry shortly")
		}
	}
	d.scopes[key] = scope
	return nil
}

// lanScopeFor checks the binding's target against what the server says the grant reaches.
func lanScopeFor(binding nativeprivate.Binding, authority nativePrivateAuthority) (lanScope, error) {
	host, _, err := net.SplitHostPort(binding.TargetAddress)
	if err != nil {
		return lanScope{}, err
	}
	literal, literalErr := netip.ParseAddr(host)
	if binding.ResourceKind == nativeprivate.KindExit {
		if authority.Service != nil {
			return lanScope{}, errors.New("exit authority names a service")
		}
		return lanScope{kind: "exit"}, nil
	}
	if authority.Service == nil {
		return lanScope{}, errors.New("LAN service authority names no service")
	}
	at := wire.WatchedService{ID: authority.Service.ID, Target: authority.Service.Target, Network: authority.Service.Network}
	switch target := authority.Service.Target; authority.Service.Kind {
	case "host":
		if published, err := netip.ParseAddr(target); err == nil {
			if literalErr != nil || literal.Unmap() != published.Unmap() {
				return lanScope{}, errors.New("the target is not the published host")
			}
		} else if !nativeprivate.HostName(target) || !strings.EqualFold(host, target) {
			return lanScope{}, errors.New("the target is not the published host")
		}
		return lanScope{kind: "host", host: target, at: at}, nil
	case "subnet":
		subnet, err := netip.ParsePrefix(target)
		if err != nil || subnet != subnet.Masked() || literalErr != nil || !subnet.Contains(literal.Unmap()) {
			return lanScope{}, errors.New("the target is not inside the published subnet")
		}
		return lanScope{kind: "subnet", subnet: subnet, at: at}, nil
	}
	return lanScope{}, fmt.Errorf("unknown LAN service kind %q", authority.Service.Kind)
}

// withoutAddress is a dial or lookup failure with no host, address or port in it: this machine's log and diagnostics
// must not say what was reached through an exit node or a Network. errors.Is and Timeout answer as they did before.
func withoutAddress(err error) error {
	var lookup *net.DNSError
	var errno syscall.Errno
	var timeout interface{ Timeout() bool }
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.As(err, &lookup) && lookup.IsNotFound:
		return errors.New("name not found")
	case errors.As(err, &errno):
		return errno
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return context.DeadlineExceeded
	}
	return errors.New("no connection")
}

// Dial connects a validated binding to its target. ServeNativePrivateTCP and the dispatch handler call it only
// after the validators admitted the binding, with a context that ends with the flow.
func (d *lanDialer) Dial(ctx context.Context, binding nativeprivate.Binding) (net.Conn, error) {
	if !nativeprivate.LAN(binding.ResourceKind) {
		// ValidateShape holds every other kind to its loopback literal.
		return d.dial(ctx, "tcp", binding.TargetAddress)
	}
	flow := ctx
	ctx, cancel := context.WithTimeout(flow, lanDialTimeout)
	defer cancel()
	addrs, port, err := d.checkedTargets(ctx, flow, binding)
	if err != nil {
		return nil, err
	}
	followed := len(addrs) == 1 && d.follows != nil && d.follows(addrs[0])
	var failures error
	for index, addr := range addrs {
		// Each address gets an even share of the time left, as net.Dialer splits its deadline.
		deadline, _ := ctx.Deadline()
		share := time.Until(deadline) / time.Duration(len(addrs)-index)
		if followed {
			share = min(share, lanFollowedDial)
		}
		dialCtx, cancel := context.WithTimeout(ctx, share)
		conn, err := d.dial(dialCtx, "tcp", netip.AddrPortFrom(addr, port).String())
		cancel()
		if err == nil {
			if d.reached != nil && binding.ResourceKind == nativeprivate.KindLANService {
				host, _, _ := net.SplitHostPort(binding.TargetAddress)
				d.reached(host, int(port))
			}
			return conn, nil
		}
		failures = errors.Join(failures, withoutAddress(err))
	}
	// Nothing there at all: the device may have another address now. The client then asks for that one.
	if followed && !neterr.Refused(failures) && d.movedFrom(ctx, addrs[0]) {
		failures = errors.Join(server.ErrPrivateTargetMoved, failures)
	}
	return nil, fmt.Errorf("connect to the LAN target: %w", failures)
}

// UDPTarget is Dial for a UDP port: it returns the address the binding's packets go to, checked as Dial checks it. A
// socket connected to it shows which of a name's addresses this machine has a route to; no packet is sent.
func (d *lanDialer) UDPTarget(ctx context.Context, binding nativeprivate.Binding) (netip.AddrPort, error) {
	if !nativeprivate.LAN(binding.ResourceKind) {
		return netip.ParseAddrPort(binding.TargetAddress)
	}
	flow := ctx
	ctx, cancel := context.WithTimeout(flow, lanDialTimeout)
	defer cancel()
	addrs, port, err := d.checkedTargets(ctx, flow, binding)
	if err != nil {
		return netip.AddrPort{}, err
	}
	var failures error
	for _, addr := range addrs {
		target := netip.AddrPortFrom(addr, port)
		conn, err := d.dial(ctx, "udp", target.String())
		if err == nil {
			return target, conn.Close()
		}
		failures = errors.Join(failures, withoutAddress(err))
	}
	return netip.AddrPort{}, fmt.Errorf("connect to the LAN target: %w", failures)
}

// openUDP carries one admitted private UDP stream on sockets of origins (server.NativePrivateUDPOpen).
func (d *lanDialer) openUDP(origins *tunnelmanager.UDPOrigins) server.NativePrivateUDPOpen {
	return func(ctx context.Context, binding nativeprivate.Binding, stream net.Conn, mux *udpflow.Mux, id udpflow.ID, count server.PacketCount) (func() error, error) {
		target, err := d.UDPTarget(ctx, binding)
		if err != nil {
			return nil, err
		}
		who := appidentity.FromContext(ctx)
		return func() error {
			return origins.ServePrivate(ctx, stream, mux, id, tunnelmanager.PrivateUDP{
				Viewer: binding.UserID,
				Key:    strings.Join([]string{binding.UserID, binding.CLIClientSessionID, binding.ResourceKind, binding.TargetAddress}, "\x00"), Address: target, Count: count,
				Dial: func(address netip.AddrPort) (net.Conn, error) {
					return appidentity.Dial(context.Background(), "udp", who, func() (net.Conn, error) {
						return d.dial(context.Background(), "udp", address.String())
					})
				},
			})
		}, nil
	}
}

// checkedTargets resolves the binding's host on this machine and returns its addresses only when every one passes. They
// are remembered until flow ends.
func (d *lanDialer) checkedTargets(ctx, flow context.Context, binding nativeprivate.Binding) ([]netip.Addr, uint16, error) {
	key := lanScopeKey{binding.AccessSessionID, binding.ResourceKind, binding.TargetAddress}
	d.mu.Lock()
	scope, ok := d.scopes[key]
	if ok {
		scope.dialed = true
		d.scopes[key] = scope
	}
	d.mu.Unlock()
	if !ok || !scope.until.After(serverclock.Now().UTC()) {
		return nil, 0, errors.Join(server.ErrNativePrivateBinding, errors.New("LAN binding was not admitted here"))
	}
	host, portText, err := net.SplitHostPort(binding.TargetAddress)
	port, portErr := strconv.ParseUint(portText, 10, 16)
	if err != nil || portErr != nil || port == 0 {
		return nil, 0, errors.Join(server.ErrNativePrivateBinding, errLANTargetRefused)
	}
	var addrs []netip.Addr
	if literal, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{literal}
	} else if scope.kind == "subnet" {
		return nil, 0, errors.Join(server.ErrNativePrivateBinding, errLANTargetRefused)
	} else {
		resolveCtx, cancel := context.WithTimeout(ctx, lanResolveTimeout)
		addrs, err = d.lookup(resolveCtx, host)
		cancel()
		if err != nil || len(addrs) == 0 {
			if err != nil {
				err = withoutAddress(err)
			}
			return nil, 0, fmt.Errorf("resolve the LAN target on this machine: %w", cmp.Or(err, errors.New("no addresses")))
		}
	}
	own, err := d.interfaces()
	if err != nil {
		return nil, 0, err
	}
	for index, addr := range addrs {
		addr = addr.Unmap()
		if reason := refusedLANTarget(addr, scope, own); reason != "" {
			return nil, 0, errors.Join(server.ErrNativePrivateBinding, fmt.Errorf("%w: %s", errLANTargetRefused, reason))
		}
		addrs[index] = addr
	}
	addrs = addrs[:min(len(addrs), lanDialAddresses)] // every answer was checked; only the first few are tried
	if closed, err := d.closed(ctx, addrs, scope.denied); err != nil {
		return nil, 0, err
	} else if closed {
		return nil, 0, errors.Join(server.ErrNativePrivateBinding, server.ErrPrivateTargetDenied)
	}
	if err := d.inNetwork(ctx, scope, addrs); err != nil {
		return nil, 0, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if scope, ok = d.scopes[key]; ok {
		for _, addr := range addrs {
			if !slices.Contains(scope.to, addr) {
				scope.to = append(slices.Clone(scope.to), addr)
			}
		}
		if len(scope.to) > lanScopesPerGrant {
			return nil, 0, errors.New("the LAN target's name changes its address too often")
		}
		scope.flows++
		d.scopes[key] = scope
		context.AfterFunc(flow, func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			scope := d.scopes[key]
			scope.flows--
			d.scopes[key] = scope
		})
	}
	return addrs, uint16(port), nil
}

// inNetwork refuses a service whose network this machine is not in: its addresses are other devices here. A name is
// judged by what it leads to.
func (d *lanDialer) inNetwork(ctx context.Context, scope lanScope, addrs []netip.Addr) error {
	if d.away == nil || scope.at.Network == "" {
		return nil
	}
	if !nativeprivate.HostName(scope.at.Target) {
		return d.away(ctx, scope.at)
	}
	for _, addr := range addrs {
		service := scope.at
		service.Target = addr.String()
		if err := d.away(ctx, service); err != nil {
			return err
		}
	}
	return nil
}

// deniedAddresses looks up a denied name, at most every deniedNameFresh. When the lookup fails, its last answer comes with
// the error: it still closes what it names, and opens nothing.
func (d *lanDialer) deniedAddresses(ctx context.Context, name string) ([]netip.Addr, error) {
	now := time.Now()
	d.mu.Lock()
	known, ok := d.deniedNames[name]
	d.mu.Unlock()
	if ok && now.Sub(known.at) < deniedNameFresh {
		return known.addrs, nil
	}
	found, err := d.lookup(ctx, name)
	var missing *net.DNSError
	if err != nil && !(errors.As(err, &missing) && missing.IsNotFound) {
		return known.addrs, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.deniedNames == nil || len(d.deniedNames) >= lanScopeLimit {
		d.deniedNames = map[string]deniedName{}
	}
	d.deniedNames[name] = deniedName{addrs: found, at: now}
	return found, nil
}

// closed reports whether a denied target is one of addrs. A denied name is resolved here, where the published name is
// too; one that has no address closes nothing, and one that cannot be looked up now refuses.
func (d *lanDialer) closed(ctx context.Context, addrs []netip.Addr, denied []string) (bool, error) {
	if len(addrs) == 0 {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, lanResolveTimeout)
	defer cancel()
	var unknown error
	for _, target := range denied {
		if nativeprivate.HostName(target) {
			found, err := d.deniedAddresses(ctx, target)
			for _, addr := range found {
				if slices.ContainsFunc(addrs, func(to netip.Addr) bool { return lanaddr.Covers(addr.String(), to) }) {
					return true, nil
				}
			}
			if err != nil {
				unknown = errors.Join(unknown, fmt.Errorf("resolve a denied LAN host on this machine: %w", withoutAddress(err)))
			}
			continue
		}
		if slices.ContainsFunc(addrs, func(to netip.Addr) bool { return lanaddr.Covers(target, to) }) {
			return true, nil
		}
	}
	return false, unknown
}

// refusedLANTarget names why addr may not be dialed for scope, or returns "".
func refusedLANTarget(addr netip.Addr, scope lanScope, own []netip.Prefix) string {
	switch {
	case lanscan.Refused(addr, own) != "":
		return lanscan.Refused(addr, own)
	case scope.kind == "subnet" && !scope.subnet.Contains(addr):
		return "outside the published subnet"
	}
	if _, refused := lanaddr.PublicOnly(addr); scope.kind == "exit" && refused {
		return "a private address, which an exit node never reaches"
	}
	// A host on this machine's own network can have a public address (IPv6): it is a LAN host all the same, behind the
	// router's firewall, and only publishing it lets others in (tailscale's shrinkDefaultRoute leaves these out too).
	if scope.kind == "exit" && lanscan.OnOwnNetwork(addr, own) {
		return "on this machine's own network, which an exit node never reaches"
	}
	return ""
}
