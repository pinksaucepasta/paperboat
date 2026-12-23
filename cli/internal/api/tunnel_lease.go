package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"github.com/pinksaucepasta/paperboat/shared/wirejson"

	"github.com/google/uuid"
	"golang.org/x/net/idna"
)

// decodeTunnelLease decodes a lease document from the server, ignoring fields it does not know.
func decodeTunnelLease(raw []byte, out any) error {
	if err := wirejson.Decode(raw, out); err != nil {
		if errors.Is(err, wirejson.ErrTrailingData) {
			return fmt.Errorf("%w: trailing response data", ErrTunnelLeaseInvalid)
		}
		return err
	}
	return nil
}

// NewTunnelLeaseIdempotencyKey creates an opaque key suitable for one v1
// lease mutation. It carries no credential and is safe to log as metadata.
func NewTunnelLeaseIdempotencyKey() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return "operation_" + id.String(), nil
}

// CreateTunnelLease creates a lease and fetches the resource when the server
// initially responds with a resumable operation. The returned endpoint is
// still unpublished to users until the host carrier reports readiness.
func (c *Client) CreateTunnelLease(ctx context.Context, input TunnelLeaseCreateRequest, idempotencyKey string) (TunnelLease, error) {
	if err := validateTunnelLeaseIdempotencyKey(idempotencyKey); err != nil {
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
	var response tunnelLeaseCreateResponse
	var headers http.Header
	// Right after a server restart the create can answer unavailable_retryable; the same key repeats it safely.
	err = retryIssuance(ctx, func() error {
		response = tunnelLeaseCreateResponse{}
		return c.doRequestMeta(ctx, http.MethodPost, "/v1/tunnels", input, &response, http.Header{
			"Idempotency-Key": []string{idempotencyKey},
			// The control plane's ETag is a strong OCC token. Explicitly request
			// the identity representation so an intermediary compression layer
			// cannot rewrite or remove that validator.
			"Accept-Encoding": []string{"identity"},
		}, true, &headers)
	})
	if err != nil {
		return TunnelLease{}, err
	}
	createOperationID := strings.TrimSpace(headers.Get("X-Paperboat-Operation-ID"))
	if !validTunnelID(createOperationID) {
		return TunnelLease{}, fmt.Errorf("%w: create response has no valid operation ID", ErrTunnelLeaseInvalid)
	}
	if response.Lease != nil {
		response.Lease.CreateOperationID = createOperationID
		response.Lease.ETag = strings.TrimSpace(headers.Get("ETag"))
		if err := validateTunnelLease(*response.Lease); err != nil {
			return TunnelLease{}, err
		}
		if err := validateRequestedLeaseDomains(input.Domains, *response.Lease); err != nil {
			return TunnelLease{}, err
		}
		if _, err := tunnelLeaseETag(response.Lease.ID, response.Lease.ETag); err != nil {
			return TunnelLease{}, err
		}
		return *response.Lease, nil
	}
	if response.Operation == nil || validateOperation(response.Operation, tunnelv1.Kind, response.Operation.ResourceID) != nil {
		return TunnelLease{}, fmt.Errorf("%w: create response has neither lease nor resource operation", ErrTunnelLeaseInvalid)
	}
	if response.Operation.ID != createOperationID {
		return TunnelLease{}, fmt.Errorf("%w: create operation header does not match response", ErrTunnelLeaseInvalid)
	}
	if c.machineAuth != nil && c.credentialSource == nil && strings.TrimSpace(c.accessToken) == "" {
		return TunnelLease{}, ErrMachineAuthReadRequiresClientSession
	}
	lease, err := c.GetTunnelLease(ctx, response.Operation.ResourceID)
	if err != nil {
		return TunnelLease{}, fmt.Errorf("fetch tunnel lease after create operation: %w", err)
	}
	lease.CreateOperationID = response.Operation.ID
	if err := validateRequestedLeaseDomains(input.Domains, lease); err != nil {
		return TunnelLease{}, err
	}
	return lease, nil
}

// GetTunnelLease returns the current safe lease projection and its strong
// ETag, which must be sent on every subsequent mutation.
func (c *Client) GetTunnelLease(ctx context.Context, tunnelID string) (TunnelLease, error) {
	if strings.TrimSpace(tunnelID) == "" {
		return TunnelLease{}, fmt.Errorf("%w: temporary tunnel ID is required", ErrTunnelLeaseInvalid)
	}
	var lease TunnelLease
	var headers http.Header
	path := "/v1/tunnels/" + url.PathEscape(tunnelID)
	if err := c.doRequestMeta(ctx, http.MethodGet, path, nil, &lease, http.Header{
		// A strong ETag describes the exact representation used for OCC. Do
		// not let a proxy's response encoder transform this representation.
		"Accept-Encoding": []string{"identity"},
	}, true, &headers); err != nil {
		return TunnelLease{}, err
	}
	lease.ETag = strings.TrimSpace(headers.Get("ETag"))
	if err := validateTunnelLease(lease); err != nil {
		return TunnelLease{}, err
	}
	if lease.ID != tunnelID {
		return TunnelLease{}, fmt.Errorf("%w: response ID does not match requested temporary tunnel", ErrTunnelLeaseInvalid)
	}
	if _, err := tunnelLeaseETag(lease.ID, lease.ETag); err != nil {
		return TunnelLease{}, err
	}
	return lease, nil
}

// MakeLeasePermanent turns a temporary tunnel into a tunnel in place: its address, access and domains stay, its time limit goes.
// An empty name lets the server take the first label of the address.
func (c *Client) MakeLeasePermanent(ctx context.Context, lease TunnelLease, name, idempotencyKey string) (TunnelMutation, error) {
	if err := validateMutationLease(lease, idempotencyKey); err != nil {
		return TunnelMutation{}, err
	}
	if name != "" {
		if err := validateTunnelName(name); err != nil {
			return TunnelMutation{}, err
		}
	}
	body := struct {
		Name string `json:"name,omitempty"`
	}{name}
	var out TunnelMutation
	for attempt := 0; ; attempt++ {
		out = TunnelMutation{}
		err := c.doTunnelRequest(ctx, http.MethodPost, "/v1/tunnels/"+url.PathEscape(lease.ID)+"/make-permanent", body, &out, http.Header{
			"If-Match": []string{lease.ETag}, "Idempotency-Key": []string{idempotencyKey},
		}, nil)
		if err == nil {
			break
		}
		var conflict *APIError
		if !errors.As(err, &conflict) || conflict.Code != "generation_conflict" || attempt == 2 {
			return TunnelMutation{}, err
		}
		// The owner's renewal can advance the lease between the read and this change, as for StopTunnelLease.
		current, readErr := c.GetTunnelLease(ctx, lease.ID)
		if readErr != nil {
			return TunnelMutation{}, readErr
		}
		if !sameTunnelLeaseIdentity(lease, current) {
			return TunnelMutation{}, ErrTunnelLeaseInvalid
		}
		lease = current
	}
	if out.Tunnel.Schema == "" && out.Operation.Schema == "" {
		return TunnelMutation{}, ErrUnsafeTunnelResponse
	}
	if out.Operation.Schema != "" {
		id := out.Tunnel.ID
		if id == "" {
			id = out.Operation.ResourceID
		}
		if err := validateOperation(&out.Operation, "tunnel", id); err != nil {
			return TunnelMutation{}, err
		}
	}
	if out.Tunnel.Schema == "" {
		tunnel, err := c.GetTunnelV1(ctx, out.Operation.ResourceID)
		out.Tunnel = tunnel
		return out, err
	}
	return out, validateTunnel(out.Tunnel)
}

// StopTunnelLease revokes the lease. Stop is intentionally idempotent at the
// server; callers must reuse one idempotency key across retries.
func (c *Client) StopTunnelLease(ctx context.Context, lease TunnelLease, idempotencyKey string) (TunnelLease, error) {
	if err := validateMutationLease(lease, idempotencyKey); err != nil {
		return TunnelLease{}, err
	}
	var stopped TunnelLease
	var headers http.Header
	path := "/v1/tunnels/" + url.PathEscape(lease.ID)
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		err = c.doRequestMeta(WithHostProof(ctx), http.MethodDelete, path, nil, &stopped, http.Header{
			"If-Match": []string{lease.ETag}, "Idempotency-Key": []string{idempotencyKey},
			"Accept-Encoding": []string{"identity"},
		}, true, &headers)
		var conflict *APIError
		if !errors.As(err, &conflict) || conflict.Code != "generation_conflict" || attempt == 2 {
			break
		}
		// Owner renewal can advance the lease between GET and DELETE. Refresh
		// only this resource; reuse the mutation key and preserve its identity.
		current, readErr := c.GetTunnelLease(ctx, lease.ID)
		if readErr != nil {
			return TunnelLease{}, readErr
		}
		if !sameTunnelLeaseIdentity(lease, current) {
			return TunnelLease{}, ErrTunnelLeaseInvalid
		}
		lease = current
	}
	if err != nil {
		return TunnelLease{}, err
	}
	stopped.ETag = strings.TrimSpace(headers.Get("ETag"))
	if err := validateTunnelLease(stopped); err != nil {
		return TunnelLease{}, err
	}
	if _, err := tunnelLeaseETag(stopped.ID, stopped.ETag); err != nil {
		return TunnelLease{}, err
	}
	if !sameTunnelLeaseIdentity(lease, stopped) {
		return TunnelLease{}, fmt.Errorf("%w: stop changed lease identity", ErrTunnelLeaseInvalid)
	}
	return stopped, nil
}

// TunnelLeasePage is one page of the workspace's temporary tunnels.
type TunnelLeasePage struct {
	Items      []TunnelLease `json:"items"`
	NextCursor string        `json:"next_cursor,omitempty"`
	// Total counts everything the filters match, not only this page.
	Total int `json:"total"`
}

// ListTunnelLeasesFiltered lists temporary tunnels by their own states (active, ended, ready, …).
func (c *Client) ListTunnelLeasesFiltered(ctx context.Context, cursor string, limit int, filters url.Values) (TunnelLeasePage, error) {
	query := url.Values{"lifetime": {"temporary"}}
	maps.Copy(query, filters)
	page, err := c.ListTunnelsV1Filtered(ctx, cursor, limit, query)
	if err != nil {
		return TunnelLeasePage{}, err
	}
	out := TunnelLeasePage{Items: make([]TunnelLease, len(page.Items)), NextCursor: page.NextCursor, Total: page.Total}
	for i, tunnel := range page.Items {
		if out.Items[i], err = tunnel.Leased(); err != nil {
			return TunnelLeasePage{}, err
		}
	}
	return out, nil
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
		name, err := NormalizeLeaseDomain(raw)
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

// NormalizeLeaseDomain validates one exact/apex or one-label wildcard
// hostname. A wildcard is allowed only as the complete first label. IP
// literals, ports, URL syntax, recursive wildcards, and local names are not
// tunnel domains because they cannot be verified as public DNS aliases.
func NormalizeLeaseDomain(raw string) (string, error) {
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
