package api

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"

	"golang.org/x/net/idna"
)

// CreateTunnelLease creates a lease and fetches the resource when the server
// initially responds with a resumable operation. The returned endpoint is
// still unpublished to users until the host carrier reports readiness.
func (c *Client) CreateTunnelLease(ctx context.Context, input TunnelLeaseCreateRequest, idempotencyKey string) (TunnelLease, error) {
	header, err := mutationHeaders("", idempotencyKey)
	if err != nil {
		return TunnelLease{}, err
	}
	if err := c.bindCreateWorkspace(&input.Workspace); err != nil {
		return TunnelLease{}, err
	}
	input.Lease.OwnerMachineID = strings.TrimSpace(input.Lease.OwnerMachineID)
	input.Lease.OwnerSessionID = strings.TrimSpace(input.Lease.OwnerSessionID)
	input.Origin.Scheme = strings.ToLower(strings.TrimSpace(input.Origin.Scheme))
	input.Origin.Address = strings.TrimSpace(input.Origin.Address)
	input.AccessMode = strings.ToLower(strings.TrimSpace(input.AccessMode))
	domains, err := NormalizeLeaseDomains(input.Domains)
	if err != nil {
		return TunnelLease{}, err
	}
	input.Domains = domains
	if err := validateTunnelLeaseCreateInput(input); err != nil {
		return TunnelLease{}, err
	}
	var answer TunnelMutation
	var headers http.Header
	// Right after a server restart the create can answer unavailable_retryable; the same key repeats it safely.
	err = retryIssuance(ctx, func() error {
		answer = TunnelMutation{}
		return c.doTunnelRequest(ctx, http.MethodPost, "/v1/tunnels", input, &answer, header, &headers)
	})
	if err != nil {
		return TunnelLease{}, err
	}
	operationID := strings.TrimSpace(headers.Get("X-Paperboat-Operation-ID"))
	if !validTunnelID(operationID) {
		return TunnelLease{}, fmt.Errorf("%w: create response has no valid operation ID", ErrTunnelLeaseInvalid)
	}
	tunnel := answer.Tunnel
	if tunnel.Schema == "" {
		if validateOperation(&answer.Operation, tunnelv1.Kind, answer.Operation.ResourceID) != nil || answer.Operation.ID != operationID {
			return TunnelLease{}, fmt.Errorf("%w: create response has neither the tunnel nor its operation", ErrTunnelLeaseInvalid)
		}
		if c.machineAuth != nil && c.credentialSource == nil && strings.TrimSpace(c.accessToken) == "" {
			return TunnelLease{}, ErrMachineAuthReadRequiresClientSession
		}
		if tunnel, err = c.GetTunnelV1(ctx, answer.Operation.ResourceID); err != nil {
			return TunnelLease{}, fmt.Errorf("fetch the tunnel after its create operation: %w", err)
		}
	} else if err := validateTunnel(tunnel); err != nil {
		return TunnelLease{}, err
	}
	lease, err := tunnel.Leased()
	if err != nil {
		return TunnelLease{}, err
	}
	lease.CreateOperationID = operationID
	return lease, validateRequestedLeaseDomains(input.Domains, lease)
}

// GetTunnelLease is GetTunnelV1 for a tunnel that is temporary; one that is not is tunnelv1.ErrNotLeased.
func (c *Client) GetTunnelLease(ctx context.Context, tunnelID string) (TunnelLease, error) {
	tunnel, err := c.GetTunnelV1(ctx, tunnelID)
	if err != nil {
		return TunnelLease{}, err
	}
	return tunnel.Leased()
}

// MakeTunnelPermanent takes the lease and the time limit off a temporary tunnel: its address, access and domains stay.
// An empty name lets the server take the first label of the address.
func (c *Client) MakeTunnelPermanent(ctx context.Context, tunnel Tunnel, name, idempotencyKey string) (TunnelMutation, error) {
	if name != "" {
		if err := validateTunnelName(name); err != nil {
			return TunnelMutation{}, err
		}
	}
	return c.tunnelMutation(ctx, http.MethodPost, tunnel.ID, "make-permanent", tunnel.ETag, idempotencyKey, struct {
		Name string `json:"name,omitempty"`
	}{name})
}

// NormalizeLeaseDomains converts user-supplied exact, apex, and one-label
// wildcard names into the canonical lower-case IDNA ASCII form. It sorts the
// result and rejects duplicate names after normalization, so the same request
// always has the same JSON and idempotency hash.
func NormalizeLeaseDomains(domains []string) ([]string, error) {
	if len(domains) > MaxLeaseDomains {
		return nil, fmt.Errorf("%w: at most %d domains are allowed", ErrTunnelLeaseInvalid, MaxLeaseDomains)
	}
	result := make([]string, 0, len(domains))
	seen := make(map[string]struct{}, len(domains))
	for _, raw := range domains {
		name, err := NormalizeHostname(raw)
		if err != nil {
			return nil, err
		}
		if _, exists := seen[name]; exists {
			return nil, fmt.Errorf("%w: duplicate domain %q", ErrTunnelLeaseInvalid, name)
		}
		seen[name] = struct{}{}
		result = append(result, name)
	}
	sort.Strings(result)
	return result, nil
}

// NormalizeHostname validates one exact/apex or one-label wildcard
// hostname. A wildcard is allowed only as the complete first label. IP
// literals, ports, URL syntax, recursive wildcards, and local names are not
// tunnel domains because they cannot be verified as public DNS aliases.
func NormalizeHostname(raw string) (string, error) {
	if strings.TrimSpace(raw) != raw || raw == "" || len(raw) > 253 || strings.ContainsAny(raw, "\r\n\x00 /?#:@") {
		return "", fmt.Errorf("%w: domain %q is invalid", ErrTunnelLeaseInvalid, raw)
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", fmt.Errorf("%w: domain %q contains whitespace or control characters", ErrTunnelLeaseInvalid, raw)
		}
	}
	wildcard := strings.HasPrefix(raw, "*.")
	value := raw
	if wildcard {
		value = strings.TrimPrefix(value, "*.")
		if value == "" || strings.Contains(value, "*") {
			return "", fmt.Errorf("%w: wildcard domain %q is invalid", ErrTunnelLeaseInvalid, raw)
		}
	} else if strings.Contains(raw, "*") {
		return "", fmt.Errorf("%w: wildcard must be the first label in %q", ErrTunnelLeaseInvalid, raw)
	}
	value = strings.TrimSuffix(value, ".")
	if net.ParseIP(value) != nil {
		return "", fmt.Errorf("%w: IP literals are not domains", ErrTunnelLeaseInvalid)
	}
	ascii, err := idna.Lookup.ToASCII(value)
	if err != nil || ascii == "" || len(ascii) > 253 || strings.Contains(ascii, "..") {
		return "", fmt.Errorf("%w: domain %q is not valid IDNA", ErrTunnelLeaseInvalid, raw)
	}
	ascii = strings.ToLower(ascii)
	labels := strings.Split(ascii, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("%w: domain %q must contain a DNS suffix", ErrTunnelLeaseInvalid, raw)
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("%w: domain %q has an invalid label", ErrTunnelLeaseInvalid, raw)
		}
		for _, character := range label {
			if (character < 'a' || character > 'z') && (character < '0' || character > '9') && character != '-' {
				return "", fmt.Errorf("%w: domain %q has an invalid label", ErrTunnelLeaseInvalid, raw)
			}
		}
	}
	if wildcard {
		if len(ascii)+2 > 253 {
			return "", fmt.Errorf("%w: wildcard domain %q is too long", ErrTunnelLeaseInvalid, raw)
		}
		return "*." + ascii, nil
	}
	return ascii, nil
}
