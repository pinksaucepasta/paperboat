// Package machineguard owns protected local TCP listeners and their DNS projection.
// Network access still requires a fresh exact-resource grant in the user daemon.
package machineguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"path/filepath"
	"time"
)

var ErrUnsupported = errors.New("protected machine-name access requires the Linux Paperboat machine guard service; this platform is not qualified")

var ErrPortInUse = errors.New("protected port is already in use")

// errGuardUnits: the guard units handed to Install are not a usable set of unit files.
var errGuardUnits = errors.New("machine guard units are not a usable set of unit files")

// checkGuardUnits accepts the candidate build's own set of guard unit files: it holds the files this installer
// enables and starts, and every name is a plain file name. The set may differ from the installing build's.
func checkGuardUnits(units map[string]string, required ...string) error {
	for _, name := range required {
		if units[name] == "" {
			return errGuardUnits
		}
	}
	for name, unit := range units {
		if name == "" || name != filepath.Base(name) || name == "." || name == ".." || unit == "" {
			return errGuardUnits
		}
	}
	return nil
}

// ErrListenerRefused is a refusal of one listener (its name or address belongs to another OS user, the
// user's reservation limit, a listener another connection holds). The caller skips that item; the rest of
// its machines keep working.
var ErrListenerRefused = errors.New("protected listener refused")

// ErrNamesRefused reports machine names the guard did not publish (no protected listener serves them yet, or
// another connection of the same OS user publishes them). The guard keeps every other name: a clash degrades
// only that item, never the whole reconcile (multi-account hosts, PLAN 3b).
var ErrNamesRefused = errors.New("protected machine names refused")

type namesRefusal struct{ reason string }

func (e namesRefusal) Error() string      { return e.reason }
func (namesRefusal) Is(target error) bool { return target == ErrNamesRefused }

type listenerRefusal struct{ reason string }

func (e listenerRefusal) Error() string      { return e.reason }
func (listenerRefusal) Is(target error) bool { return target == ErrListenerRefused }

// exchangeTimeout bounds one client request, above the server's operationTimeout: acquire and apply run
// pfctl/ifconfig/iptables/netsh, which take seconds on a busy host, and a status waits behind them.
// Prior art: tailscale wgengine/router/osrouter/router_linux.go runs each ip/iptables command without a short RPC cap.
const exchangeTimeout = 10 * time.Second

// guardDeadline is the guard running out of time on an operation: callers retry it as a timeout.
type guardDeadline struct{ reason string }

func (e guardDeadline) Error() string      { return e.reason }
func (guardDeadline) Is(target error) bool { return target == context.DeadlineExceeded }

func responseError(out response) error {
	if out.ErrorCode == "port_in_use" {
		return ErrPortInUse
	}
	if out.ErrorCode == "listener_refused" {
		return listenerRefusal{reason: out.Error}
	}
	if out.ErrorCode == "names_refused" {
		return namesRefusal{reason: out.Error}
	}
	if out.ErrorCode == "deadline_exceeded" {
		return guardDeadline{reason: out.Error}
	}
	if out.Error != "" {
		return errors.New(out.Error)
	}
	if out.ErrorCode != "" {
		return errors.New("unknown machine guard error code")
	}
	return nil
}

type Config struct {
	Socket, StateDir string
	LoopbackCIDR     string
	// promptTrust lets the trust step ask at the screen (macOS keychain prompt). Only an explicit install does:
	// a guard start on a headless Mac would raise an unanswerable prompt at every start.
	promptTrust bool
	// TCPListeners lists the loopback and wildcard listeners as uid sees them, for "tcp_listeners" (macOS only).
	TCPListeners func(ctx context.Context, uid uint32) ([]TCPListener, error)
	// Container is the guard that pb daemon --foreground supervises in a container with no service manager. It
	// still applies its protection rules when it can; when nft or CAP_NET_ADMIN is missing it serves without
	// them, since the container's own network namespace keeps other hosts' users out of 127.100/16. Only the
	// foreground supervisor sets it; system units never do.
	Container bool
	// BrowserDomain is recorded as the default local access domain before the CA is prepared, as pb install
	// records it (container mode, where no install ran).
	BrowserDomain string
	// ControlURL (root/install.json) is where RunInProcess discovers the local access domain when none is given or
	// recorded yet (a fresh install): without one every protected machine name is refused.
	ControlURL string
}
type request struct {
	Operation string            `json:"operation"`
	Hostname  string            `json:"hostname,omitempty"`
	IP        string            `json:"ip,omitempty"`
	Port      int               `json:"port,omitempty"`
	Names     map[string]string `json:"names,omitempty"`
	// Account and Machine name the claim a machine listener belongs to (PLAN 3b multi-account hosts); the guard
	// answers with the address it assigned. Machines is the complete set of an account for the "claims" operation.
	Account  string   `json:"account,omitempty"`
	Machine  string   `json:"machine,omitempty"`
	Machines []string `json:"machines,omitempty"`
	// Listeners are the "ip:port" listeners a "release_all" withdraws in one policy change.
	Listeners []string `json:"listeners,omitempty"`
	// Handoff asks for a gateway route instead of a listener: the daemon receives one end of a socket pair carrying
	// each gateway connection attributed to its OS user (FeatureGatewayRouting).
	Handoff bool `json:"handoff,omitempty"`
	// PAC is the private-preview PAC this daemon's browser gets from the guard's PAC endpoint ("preview_pac");
	// empty withdraws it.
	PAC string `json:"pac,omitempty"`
}
type response struct {
	TCPListeners []TCPListener      `json:"tcp_listeners,omitempty"`
	Certificate  *CertificateBundle `json:"certificate,omitempty"`
	Status       *RuntimeStatus     `json:"status,omitempty"`
	Socket       []byte             `json:"socket,omitempty"`
	IP           string             `json:"ip,omitempty"`
	ErrorCode    string             `json:"error_code,omitempty"`
	Error        string             `json:"error,omitempty"`
}

// RuntimeStatus is reported by the privileged guard itself, so callers can
// distinguish desired configuration from the firewall/resolver configuration
// that is actually active.
type RuntimeStatus struct {
	BrowserDomain        string `json:"browser_domain"`
	DefaultBrowserDomain string `json:"default_browser_domain"`
	RootRenewalRequired  bool   `json:"root_renewal_required"`
	TrustReady           bool   `json:"trust_ready"`
	Version              string `json:"version"`
	// Revision is the guard code's Revision; a guard without one (older) reports 0.
	Revision     int    `json:"revision,omitempty"`
	LoopbackCIDR string `json:"loopback_cidr"`
	Ready        bool   `json:"ready"`
	ActiveLeases int    `json:"active_leases"`
	// GatewayRefusals counts gateway connections not handed to a daemon, by reason (a fixed set).
	GatewayRefusals map[string]uint64 `json:"gateway_refusals,omitempty"`
	// Features names the protocol additions this guard understands; a client sends a request field only when
	// its guard lists the feature, since an older guard decodes requests strictly.
	Features []string `json:"features,omitempty"`
}

// FeatureAddressClaims means acquire takes account and machine and answers with the assigned address; the claims
// operation releases absent machines (PLAN 3b multi-account hosts).
const FeatureAddressClaims = "address_claims"

// FeatureGatewayRouting means the guard owns the browser gateway ports for every OS user and routes each connection
// to its uid's daemon; a gateway acquire must set Handoff.
const FeatureGatewayRouting = "gateway_routing"

type NamePublisher interface {
	ReplaceNames(context.Context, map[string]netip.Addr) error
	Close() error
}
type ListenerOwner interface {
	Acquire(context.Context, string, netip.Addr, int) (net.Listener, error)
}

// CertificateBundle contains only a leaf private key; the privileged CA key is never returned.
type CertificateBundle struct {
	CertificatePEM    []byte `json:"certificate_pem"`
	PrivateKeyPEM     []byte `json:"private_key_pem"`
	RootCAPEM         []byte `json:"root_ca_pem"`
	RevocationListDER []byte `json:"revocation_list_der"`
}
