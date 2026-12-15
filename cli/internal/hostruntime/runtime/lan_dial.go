//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/shared/admission"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

const (
	lanResolveTimeout = 5 * time.Second
	lanDialTimeout    = 10 * time.Second
	lanScopeLimit     = 4096 // live LAN admissions remembered between validation and dial
)

// errLANTargetRefused is a LAN or exit target the remote machine will not dial.
var errLANTargetRefused = errors.New("LAN target refused on this machine")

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

	mu     sync.Mutex
	scopes map[lanScopeKey]lanScope
}

type lanScopeKey struct{ access, kind, target string }

// lanScope is what one admitted LAN binding may reach: exactly one published host, any address inside a published
// subnet, or (exit) any public address.
type lanScope struct {
	kind   string // "host", "subnet" or "exit"
	host   string // host: the published IP or DNS name
	subnet netip.Prefix
	until  time.Time
}

func newLANDialer(authorize func(context.Context, nativeprivate.Binding) (nativePrivateAuthority, error), machineID, bootID string, installationGeneration int64) *lanDialer {
	return &lanDialer{authorize: authorize, machineID: machineID, bootID: bootID, installationGeneration: installationGeneration,
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		interfaces: interfacePrefixes, dial: productionNativePrivateDial}
}

func interfacePrefixes() ([]netip.Prefix, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("read this machine's interface addresses: %w", err)
	}
	var prefixes []netip.Prefix
	for _, addr := range addrs {
		if network, ok := addr.(*net.IPNet); ok {
			ip, ok := netip.AddrFromSlice(network.IP)
			bits, _ := network.Mask.Size()
			if ok {
				prefixes = append(prefixes, netip.PrefixFrom(ip.Unmap(), bits))
			}
		}
	}
	return prefixes, nil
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
	now := serverclock.Now().UTC()
	scope.until = authority.ExpiresAt
	if binding.ExpiresAt.Before(scope.until) {
		scope.until = binding.ExpiresAt
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.scopes == nil {
		d.scopes = map[lanScopeKey]lanScope{}
	}
	for key, known := range d.scopes {
		if !known.until.After(now) {
			delete(d.scopes, key)
		}
	}
	key := lanScopeKey{binding.AccessSessionID, binding.ResourceKind, binding.TargetAddress}
	if _, known := d.scopes[key]; !known && len(d.scopes) >= lanScopeLimit {
		return errors.New("too many LAN flows are being admitted on this machine; retry shortly")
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
	switch target := authority.Service.Target; authority.Service.Kind {
	case "host":
		if published, err := netip.ParseAddr(target); err == nil {
			if literalErr != nil || literal.Unmap() != published.Unmap() {
				return lanScope{}, fmt.Errorf("target %s is not the published host %s", host, target)
			}
		} else if !nativeprivate.HostName(target) || !strings.EqualFold(host, target) {
			return lanScope{}, fmt.Errorf("target %s is not the published host %s", host, target)
		}
		return lanScope{kind: "host", host: target}, nil
	case "subnet":
		subnet, err := netip.ParsePrefix(target)
		if err != nil || subnet != subnet.Masked() || literalErr != nil || !subnet.Contains(literal.Unmap()) {
			return lanScope{}, fmt.Errorf("target %s is not inside the published subnet %s", host, target)
		}
		return lanScope{kind: "subnet", subnet: subnet}, nil
	}
	return lanScope{}, fmt.Errorf("unknown LAN service kind %q", authority.Service.Kind)
}

// Dial connects a validated binding to its target. ServeNativePrivateTCP and the dispatch handler call it only
// after the validators admitted the binding.
func (d *lanDialer) Dial(ctx context.Context, binding nativeprivate.Binding) (net.Conn, error) {
	if !nativeprivate.LAN(binding.ResourceKind) {
		// ValidateShape holds every other kind to its loopback literal.
		return d.dial(ctx, "tcp", binding.TargetAddress)
	}
	addrs, port, err := d.checkedTargets(ctx, binding)
	if err != nil {
		return nil, err
	}
	var failures error
	for _, addr := range addrs {
		dialCtx, cancel := context.WithTimeout(ctx, lanDialTimeout)
		conn, err := d.dial(dialCtx, "tcp", netip.AddrPortFrom(addr, port).String())
		cancel()
		if err == nil {
			return conn, nil
		}
		failures = errors.Join(failures, err)
	}
	return nil, fmt.Errorf("connect to the LAN target %s: %w", binding.TargetAddress, failures)
}

// checkedTargets resolves the binding's host on this machine and returns its addresses only when every one passes.
func (d *lanDialer) checkedTargets(ctx context.Context, binding nativeprivate.Binding) ([]netip.Addr, uint16, error) {
	d.mu.Lock()
	scope, ok := d.scopes[lanScopeKey{binding.AccessSessionID, binding.ResourceKind, binding.TargetAddress}]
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
			return nil, 0, fmt.Errorf("resolve the LAN target %s on this machine: %w", host, errors.Join(err, errLANTargetRefused))
		}
	}
	own, err := d.interfaces()
	if err != nil {
		return nil, 0, err
	}
	for index, addr := range addrs {
		addr = addr.Unmap()
		if reason := refusedLANTarget(addr, scope, own); reason != "" {
			return nil, 0, errors.Join(server.ErrNativePrivateBinding, fmt.Errorf("%w: %s resolves to %s (%s)", errLANTargetRefused, host, addr, reason))
		}
		addrs[index] = addr
	}
	return addrs, uint16(port), nil
}

// refusedLANTarget names why addr may not be dialed for scope, or returns "".
func refusedLANTarget(addr netip.Addr, scope lanScope, own []netip.Prefix) string {
	switch {
	case nativeprivate.RefusedLANAddress(addr):
		return "loopback, link-local, metadata, multicast, broadcast or unspecified"
	case scope.kind == "subnet" && !scope.subnet.Contains(addr):
		return "outside the published subnet " + scope.subnet.String()
	case scope.kind == "exit" && nativeprivate.PrivateAddress(addr):
		return "a private address, which an exit node never reaches"
	}
	for _, prefix := range own {
		if prefix.Addr() == addr {
			return "this machine's own address"
		}
		if addr.Is4() && prefix.Addr().Is4() && prefix.Bits() <= 30 && lastAddr(prefix) == addr {
			return "the broadcast address of this machine's network"
		}
	}
	return ""
}

// lastAddr is the highest address of an IPv4 prefix (its directed broadcast).
func lastAddr(prefix netip.Prefix) netip.Addr {
	raw := prefix.Masked().Addr().As4()
	host := uint32(1)<<(32-prefix.Bits()) - 1
	value := uint32(raw[0])<<24 | uint32(raw[1])<<16 | uint32(raw[2])<<8 | uint32(raw[3]) | host
	return netip.AddrFrom4([4]byte{byte(value >> 24), byte(value >> 16), byte(value >> 8), byte(value)})
}
