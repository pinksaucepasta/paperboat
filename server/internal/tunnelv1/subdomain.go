package tunnelv1

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
)

var (
	// ErrSubdomainInvalid: the label breaks the DNS-label rules; the message names the rule.
	ErrSubdomainInvalid = errors.New("subdomain is invalid")
	// ErrSubdomainReserved: the label is one of the configured reserved names.
	ErrSubdomainReserved = errors.New("subdomain is reserved")
	// ErrSubdomainTaken: another resource holds (or is blocked on) that address.
	ErrSubdomainTaken = errors.New("subdomain is already taken")
	// ErrAddressBlocked: an operator blocked this tunnel's address; renaming would evade the block.
	ErrAddressBlocked = errors.New("tunnel address is blocked")
	// ErrAddressUnavailable: the tunnel has no managed address to change (a self-hosted workspace serves it on its own
	// domains).
	ErrAddressUnavailable = errors.New("tunnel has no managed address to change")
	// ErrAddressChangePending: the tunnel is already moving to another address; it finishes or fails first.
	ErrAddressChangePending = errors.New("an address change is already in progress")
)

// subdomainPattern is the strictest union of the reference products' public-name rules (zrok util/names.go,
// tailscale dnsname.go, cloudflared quicktunnelauth/state.go): lowercase ASCII, 3-63, no edge hyphens.
var subdomainPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{1,61}[a-z0-9])$`)

// validateSubdomain rejects (never rewrites) a label that cannot be a tunnel address. reserved holds lowercase labels.
func validateSubdomain(label string, reserved map[string]struct{}) error {
	switch {
	case !subdomainPattern.MatchString(label):
		return fmt.Errorf("%w: use 3 to 63 lowercase letters, digits or hyphens, not starting or ending with a hyphen", ErrSubdomainInvalid)
	case strings.Trim(label, "0123456789") == "":
		return fmt.Errorf("%w: a name of only digits is not allowed", ErrSubdomainInvalid)
	case strings.HasPrefix(label, "xn--"):
		return fmt.Errorf("%w: names starting with xn-- are not allowed", ErrSubdomainInvalid)
	}
	if _, ok := reserved[label]; ok {
		return ErrSubdomainReserved
	}
	return nil
}

// reservedSet always holds the custom-domain routing label: a tunnel named so would take every custom domain's traffic.
func reservedSet(labels []string) (map[string]struct{}, error) {
	set := map[string]struct{}{workspacedomain.RoutingLabel: {}}
	for _, label := range labels {
		if !subdomainPattern.MatchString(label) {
			return nil, fmt.Errorf("reserved subdomain %q is not a valid label", label)
		}
		set[label] = struct{}{}
	}
	return set, nil
}

// SubdomainCheck answers whether a tunnel could take an address now. Reason is empty when Available;
// otherwise one of invalid, reserved, taken, current or unavailable (a self-hosted workspace has no Paperboat address).
type SubdomainCheck struct {
	Subdomain string `json:"subdomain"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	Message   string `json:"message,omitempty"`
}

// FixedAddressMessage is what a tunnel without a managed name answers to an address change: where its address is set instead.
const FixedAddressMessage = "This tunnel has no Paperboat name to change: it is served on your own domain, or its address is its region and port. " +
	"Add a hostname under a verified workspace domain instead: pb domain add, pb domain verify, then pb tunnel domain add <tunnel> <hostname> --route <route>."

// addressHost is label under the base domain of a tunnel's current stable endpoint (https://<label>.<base>);
// validateStableEndpoint guarantees the endpoint has a base domain.
func addressHost(stableEndpoint, label string) string {
	_, base, _ := strings.Cut(strings.TrimPrefix(stableEndpoint, "https://"), ".")
	return label + "." + base
}

// CheckSubdomain says whether the tunnel could take label as its address now. A label that fails validation is
// an answer (Available false with the reason), not an error; an unknown tunnel or a viewer who may not manage it is.
func (s *Service) CheckSubdomain(ctx context.Context, request previewtunnelapi.RequestContext, tunnelID, label string) (SubdomainCheck, error) {
	if err := s.authorize(request, false, "write"); err != nil {
		return SubdomainCheck{}, err
	}
	ctx, request, shared, scopeErr := scopeTunnelManagement(ctx, s.repository, request, tunnelID)
	if scopeErr != nil {
		return SubdomainCheck{}, scopeErr
	}
	if shared {
		return SubdomainCheck{}, previewtunnelapi.ErrForbidden
	}
	result := SubdomainCheck{Subdomain: label}
	switch err := validateSubdomain(label, s.reserved); {
	case errors.Is(err, ErrSubdomainReserved):
		result.Reason, result.Message = "reserved", "This name is reserved."
		return result, nil
	case err != nil:
		result.Reason, result.Message = "invalid", strings.TrimPrefix(err.Error(), ErrSubdomainInvalid.Error()+": ")
		return result, nil
	}
	check, err := s.repository.CheckAddress(ctx, request.Actor.AccountID, tunnelID, label)
	switch {
	case err != nil:
		return SubdomainCheck{}, err
	case check.Fixed:
		result.Reason, result.Message = "unavailable", FixedAddressMessage
	case check.Current:
		result.Reason, result.Message = "current", "This is already the tunnel's address."
	case !check.Free:
		result.Reason, result.Message = "taken", "This name is already taken."
	default:
		result.Available = true
	}
	return result, nil
}
