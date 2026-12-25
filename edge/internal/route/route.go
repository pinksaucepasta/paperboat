// Package route holds the edge's route table. A GenerationRegistry stages complete route generations
// and activates one atomically, handing each request a StreamLease that fences it to the generation
// that admitted it. Registry.Match resolves a hostname and path to the active generation's route and
// tracks which routes each connector attachment serves. A telemetry sink reports route lifecycle
// events with fixed, non-identifying fields.
package route

import (
	"context"
	"net"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/edgeerrors"
)

var (
	ErrInvalid = edgeerrors.New(edgeerrors.CodeRouteInvalid, "route is invalid", "correct the route assignment")
)

type Kind string

const (
	// TunnelHTTPSWSS is the web route of every tunnel. Its target is an opaque authenticated carrier binding,
	// never a host-local origin address.
	TunnelHTTPSWSS Kind = "tunnel_http_wss"
	// TunnelTCP is selected by its server-reserved public port and must never
	// enter the HTTP hostname matcher.
	TunnelTCP Kind = "tunnel_tcp"
	// TunnelUDP is selected by its public port like TunnelTCP.
	TunnelUDP Kind = "tunnel_udp"
	// TunnelTLS selects an exact SNI hostname on a shared opaque listener.
	TunnelTLS Kind = "tunnel_tls"
	// TunnelPrivateTCP is an access-only durable route. It is retained by the
	// carrier/admission layer but must never be inserted into the HTTP matcher.
	TunnelPrivateTCP Kind = "tunnel_private_tcp"
)

// Registry is the edge's route table: the active complete generation of the server's routes.
type Registry struct {
	matcher *GenerationRegistry
}

func NewRegistry() *Registry {
	registry, _ := NewRegistryWithOptions(GenerationRegistryOptions{})
	return registry
}

func NewRegistryWithOptions(options GenerationRegistryOptions) (*Registry, error) {
	matcher, err := NewGenerationRegistryWithOptions(options)
	if err != nil {
		return nil, err
	}
	return &Registry{matcher: matcher}, nil
}

func normalizeHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
}

// ValidManagedTunnelHostname requires one canonical DNS label directly below
// the configured tunnel domain. Allocation and route ownership are established
// by the control plane; readable hostnames are independent from endpoint IDs.
func ValidManagedTunnelHostname(host, baseDomain string) bool {
	baseDomain = normalizeHost(baseDomain)
	if !ValidTunnelHostname(host) || baseDomain == "" {
		return false
	}
	prefix, matches := strings.CutSuffix(host, "."+baseDomain)
	return matches && prefix != "" && !strings.Contains(prefix, ".")
}

// ValidTunnelHostname validates DNS syntax when the deployment domain is not
// available. The serving boundary also checks the configured managed domain.
func ValidTunnelHostname(host string) bool {
	if host == "" || host != normalizeHost(host) || len(host) > 253 || net.ParseIP(host) != nil {
		return false
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if c != '-' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
				return false
			}
		}
	}
	return true
}

func (r *Registry) RouteState(host string) (string, string, string, bool) {
	return r.matcher.RouteState(host)
}

// Match resolves a request against the active complete generation. Before the first one nothing matches.
func (r *Registry) Match(host, requestPath string) (RouteMatch, error) {
	if !r.matcher.HasActiveGeneration() {
		return RouteMatch{}, ErrNoMatch
	}
	return r.matcher.Match(host, requestPath)
}

func (r *Registry) Acquire(ctx context.Context, host, requestPath string) (*StreamLease, RouteMatch, error) {
	if !r.matcher.HasActiveGeneration() {
		return nil, RouteMatch{}, ErrNoMatch
	}
	return r.matcher.Acquire(ctx, host, requestPath)
}

func (r *Registry) StageGeneration(generation uint64, rules []RouteRule) error {
	return r.matcher.StageGeneration(generation, rules)
}

func (r *Registry) MarkGenerationReady(generation uint64) error {
	return r.matcher.MarkGenerationReady(generation)
}

func (r *Registry) ActivateGeneration(ctx context.Context, generation uint64, drainTimeout time.Duration) error {
	return r.matcher.ActivateGeneration(ctx, generation, drainTimeout)
}

func (r *Registry) ActivateGenerationFencedRoutes(ctx context.Context, generation uint64, identities []RouteIdentity) error {
	return r.matcher.ActivateGenerationFencedRoutes(ctx, generation, identities)
}

func (r *Registry) ApplyGeneration(ctx context.Context, generation uint64, rules []RouteRule, ready func(context.Context, []RouteRule) error, drainTimeout time.Duration) error {
	return r.matcher.ApplyGeneration(ctx, generation, rules, ready, drainTimeout)
}

func (r *Registry) Generation() uint64 {
	if r.matcher == nil {
		return 0
	}
	return r.matcher.Generation()
}

func (r *Registry) HasActiveGeneration() bool {
	return r.matcher != nil && r.matcher.HasActiveGeneration()
}

func (r *Registry) TelemetryDrops() uint64 {
	if r == nil || r.matcher == nil {
		return 0
	}
	return r.matcher.TelemetryDrops()
}

// CanonicalSnapshot returns the active complete generation for access-only
// routes that deliberately have no public HTTP matcher entry.
func (r *Registry) CanonicalSnapshot() (uint64, []RouteRule, bool) {
	if r == nil || r.matcher == nil {
		return 0, nil, false
	}
	return r.matcher.Snapshot()
}

// HTTPSRules returns current canonical assignments for a TLS hostname.
func (r *Registry) HTTPSRules(host string) []RouteRule {
	if r == nil {
		return nil
	}
	return r.matcher.httpsRules(host)
}

func (r *Registry) Close() error {
	if r.matcher == nil {
		return nil
	}
	return r.matcher.Close()
}

func (r *Registry) HasHTTPSHostname(host string) bool {
	return r != nil && r.matcher.HasHTTPSHostname(host)
}
