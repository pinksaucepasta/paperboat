package tlscertwire

import (
	"errors"
	"fmt"
	"net"
	"strings"

	"golang.org/x/net/idna"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

// ErrInvalid is the one error both modules wrap for a malformed target, hostname or identifier.
var ErrInvalid = errors.New("invalid TLS certificate binding")

// TargetKind identifies the owner of a domain/certificate binding. A certificate is always bound to exactly
// one tunnel route or to a wildcard bundle; the discriminator keeps one from being read as the other when a binding is
// retried or distributed.
type TargetKind string

const (
	TargetDurableRoute TargetKind = "durable_route"
	// TargetPlatformWildcard is a Paperboat-owned wildcard bundle. It is distributed to
	// every eligible edge process, so its binding carries no route identity.
	TargetPlatformWildcard TargetKind = "platform_wildcard"
	// TargetWorkspaceDomain is a workspace domain's own wildcard order, known to the server only: its
	// certificate is never distributed under this kind (each hostname under the domain is its own target), so
	// an edge refuses it.
	TargetWorkspaceDomain TargetKind = "workspace_domain"
)

// CertificateTarget is the immutable target identity shared by issuance, persistence, distribution and
// readiness checks.
type CertificateTarget struct {
	Kind      TargetKind
	DomainID  string
	AccountID string
	TunnelID  string
	RouteID   string
}

// KindValue is the canonical discriminator; an unset Kind is a tunnel route.
func (t CertificateTarget) KindValue() TargetKind {
	if t.Kind != "" {
		return t.Kind
	}
	return TargetDurableRoute
}

// Validate checks the target's shape. Refusing TargetWorkspaceDomain is the caller's policy.
func (t CertificateTarget) Validate() error {
	if !ValidIdentifier(t.DomainID) || !ValidIdentifier(t.AccountID) {
		return fmt.Errorf("%w: target identity is invalid", ErrInvalid)
	}
	switch t.KindValue() {
	case TargetDurableRoute:
		if !ValidIdentifier(t.TunnelID) {
			return fmt.Errorf("%w: durable target tunnel is invalid", ErrInvalid)
		}
		if t.Kind != "" && !ValidIdentifier(t.RouteID) {
			return fmt.Errorf("%w: durable target route is invalid", ErrInvalid)
		}
	case TargetPlatformWildcard, TargetWorkspaceDomain:
		if t.TunnelID != "" || t.RouteID != "" {
			return fmt.Errorf("%w: wildcard target contains a route identity", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: target kind is invalid", ErrInvalid)
	}
	return nil
}

// Key is the target's replay and storage key.
func (t CertificateTarget) Key() string {
	return strings.Join([]string{string(t.KindValue()), t.DomainID, t.AccountID, t.TunnelID, t.RouteID}, "\x00")
}

var dnsNamePattern = lazyre.New(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$`)

// NormalizeHostname returns the canonical DNS wire-form (ASCII IDNA) hostname and whether it is a leading-label
// wildcard. Domains are stored, signed and matched in this one form.
func NormalizeHostname(raw string) (string, bool, error) {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if host == "" || len(host) > 253 || strings.ContainsAny(host, "/:@?#\r\n\x00") {
		return "", false, fmt.Errorf("%w: hostname is invalid", ErrInvalid)
	}
	wildcard := strings.HasPrefix(host, "*.")
	base := host
	if wildcard {
		base = host[2:]
	}
	ascii, err := idna.Lookup.ToASCII(base)
	if err != nil {
		return "", false, fmt.Errorf("%w: hostname is invalid: %w", ErrInvalid, err)
	}
	base = strings.ToLower(strings.TrimSuffix(ascii, "."))
	host = base
	if wildcard {
		host = "*." + base
	}
	if host == "" || len(host) > 253 || strings.Contains(base, "*") || net.ParseIP(base) != nil || !dnsNamePattern.MatchString(base) {
		return "", false, fmt.Errorf("%w: hostname is invalid", ErrInvalid)
	}
	return host, wildcard, nil
}

// ValidIdentifier is the shape of every account, domain, tunnel and route identifier in a target.
func ValidIdentifier(value string) bool {
	if len(value) < 3 || len(value) > 128 || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\r\n\x00") {
		return false
	}
	for _, r := range value {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

// ValidEpoch is the shape of an edge process epoch.
func ValidEpoch(value string) bool {
	return len(value) >= 8 && len(value) <= 128 && strings.Trim(value, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-") == ""
}
