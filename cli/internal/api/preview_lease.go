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

// decodePreviewLease decodes a lease document from the server, ignoring fields it does not know.
func decodePreviewLease(raw []byte, out any) error {
	if err := wirejson.Decode(raw, out); err != nil {
		if errors.Is(err, wirejson.ErrTrailingData) {
			return fmt.Errorf("%w: trailing response data", ErrPreviewLeaseInvalid)
		}
		return err
	}
	return nil
}

// NewPreviewLeaseIdempotencyKey creates an opaque key suitable for one v1
// lease mutation. It carries no credential and is safe to log as metadata.
func NewPreviewLeaseIdempotencyKey() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return "operation_" + id.String(), nil
}

// CreatePreviewLease creates a lease and fetches the resource when the server
// initially responds with a resumable operation. The returned endpoint is
// still unpublished to users until the host carrier reports readiness.
func (c *Client) CreatePreviewLease(ctx context.Context, input PreviewLeaseCreateRequest, idempotencyKey string) (PreviewLease, error) {
	if err := validatePreviewLeaseIdempotencyKey(idempotencyKey); err != nil {
		return PreviewLease{}, err
	}
	if err := c.bindCreateWorkspace(&input.Workspace); err != nil {
		return PreviewLease{}, err
	}
	input.Lease.OwnerMachineID = strings.TrimSpace(input.Lease.OwnerMachineID)
	input.Lease.OwnerSessionID = strings.TrimSpace(input.Lease.OwnerSessionID)
	input.Origin.Scheme = strings.ToLower(strings.TrimSpace(input.Origin.Scheme))
	input.Origin.Address = strings.TrimSpace(input.Origin.Address)
	input.AccessMode = strings.ToLower(strings.TrimSpace(input.AccessMode))
	domains, err := NormalizePreviewDomains(input.Domains)
	if err != nil {
		return PreviewLease{}, err
	}
	input.Domains = domains
	if err := validatePreviewLeaseCreateInput(input); err != nil {
		return PreviewLease{}, err
	}
	var response previewLeaseCreateResponse
	var headers http.Header
	// Right after a server restart the create can answer unavailable_retryable; the same key repeats it safely.
	err = retryIssuance(ctx, func() error {
		response = previewLeaseCreateResponse{}
		return c.doRequestMeta(ctx, http.MethodPost, "/v1/tunnels", input, &response, http.Header{
			"Idempotency-Key": []string{idempotencyKey},
			// The control plane's ETag is a strong OCC token. Explicitly request
			// the identity representation so an intermediary compression layer
			// cannot rewrite or remove that validator.
			"Accept-Encoding": []string{"identity"},
		}, true, &headers)
	})
	if err != nil {
		return PreviewLease{}, err
	}
	createOperationID := strings.TrimSpace(headers.Get("X-Paperboat-Operation-ID"))
	if !validPreviewID(createOperationID) {
		return PreviewLease{}, fmt.Errorf("%w: create response has no valid operation ID", ErrPreviewLeaseInvalid)
	}
	if response.Lease != nil {
		response.Lease.CreateOperationID = createOperationID
		response.Lease.ETag = strings.TrimSpace(headers.Get("ETag"))
		if err := validatePreviewLease(*response.Lease); err != nil {
			return PreviewLease{}, err
		}
		if err := validateRequestedPreviewDomains(input.Domains, *response.Lease); err != nil {
			return PreviewLease{}, err
		}
		if _, err := previewLeaseETag(response.Lease.ID, response.Lease.ETag); err != nil {
			return PreviewLease{}, err
		}
		return *response.Lease, nil
	}
	if response.Operation == nil || validateOperation(response.Operation, tunnelv1.Kind, response.Operation.ResourceID) != nil {
		return PreviewLease{}, fmt.Errorf("%w: create response has neither lease nor resource operation", ErrPreviewLeaseInvalid)
	}
	if response.Operation.ID != createOperationID {
		return PreviewLease{}, fmt.Errorf("%w: create operation header does not match response", ErrPreviewLeaseInvalid)
	}
	if c.machineAuth != nil && c.credentialSource == nil && strings.TrimSpace(c.accessToken) == "" {
		return PreviewLease{}, ErrMachineAuthReadRequiresClientSession
	}
	lease, err := c.GetPreviewLease(ctx, response.Operation.ResourceID)
	if err != nil {
		return PreviewLease{}, fmt.Errorf("fetch preview lease after create operation: %w", err)
	}
	lease.CreateOperationID = response.Operation.ID
	if err := validateRequestedPreviewDomains(input.Domains, lease); err != nil {
		return PreviewLease{}, err
	}
	return lease, nil
}

// GetPreviewLease returns the current safe lease projection and its strong
// ETag, which must be sent on every subsequent mutation.
func (c *Client) GetPreviewLease(ctx context.Context, previewID string) (PreviewLease, error) {
	if strings.TrimSpace(previewID) == "" {
		return PreviewLease{}, fmt.Errorf("%w: preview ID is required", ErrPreviewLeaseInvalid)
	}
	var lease PreviewLease
	var headers http.Header
	path := "/v1/tunnels/" + url.PathEscape(previewID)
	if err := c.doRequestMeta(ctx, http.MethodGet, path, nil, &lease, http.Header{
		// A strong ETag describes the exact representation used for OCC. Do
		// not let a proxy's response encoder transform this representation.
		"Accept-Encoding": []string{"identity"},
	}, true, &headers); err != nil {
		return PreviewLease{}, err
	}
	lease.ETag = strings.TrimSpace(headers.Get("ETag"))
	if err := validatePreviewLease(lease); err != nil {
		return PreviewLease{}, err
	}
	if lease.ID != previewID {
		return PreviewLease{}, fmt.Errorf("%w: response ID does not match requested preview", ErrPreviewLeaseInvalid)
	}
	if _, err := previewLeaseETag(lease.ID, lease.ETag); err != nil {
		return PreviewLease{}, err
	}
	return lease, nil
}

// MakePreviewPermanent turns a preview into a tunnel in place: its address, access and domains stay, its time limit goes.
// An empty name lets the server take the first label of the address.
func (c *Client) MakePreviewPermanent(ctx context.Context, lease PreviewLease, name, idempotencyKey string) (TunnelMutation, error) {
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
		// The owner's renewal can advance the lease between the read and this change, as for StopPreviewLease.
		current, readErr := c.GetPreviewLease(ctx, lease.ID)
		if readErr != nil {
			return TunnelMutation{}, readErr
		}
		if !samePreviewLeaseIdentity(lease, current) {
			return TunnelMutation{}, ErrPreviewLeaseInvalid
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

// StopPreviewLease revokes the lease. Stop is intentionally idempotent at the
// server; callers must reuse one idempotency key across retries.
func (c *Client) StopPreviewLease(ctx context.Context, lease PreviewLease, idempotencyKey string) (PreviewLease, error) {
	if err := validateMutationLease(lease, idempotencyKey); err != nil {
		return PreviewLease{}, err
	}
	var stopped PreviewLease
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
		current, readErr := c.GetPreviewLease(ctx, lease.ID)
		if readErr != nil {
			return PreviewLease{}, readErr
		}
		if !samePreviewLeaseIdentity(lease, current) {
			return PreviewLease{}, ErrPreviewLeaseInvalid
		}
		lease = current
	}
	if err != nil {
		return PreviewLease{}, err
	}
	stopped.ETag = strings.TrimSpace(headers.Get("ETag"))
	if err := validatePreviewLease(stopped); err != nil {
		return PreviewLease{}, err
	}
	if _, err := previewLeaseETag(stopped.ID, stopped.ETag); err != nil {
		return PreviewLease{}, err
	}
	if !samePreviewLeaseIdentity(lease, stopped) {
		return PreviewLease{}, fmt.Errorf("%w: stop changed lease identity", ErrPreviewLeaseInvalid)
	}
	return stopped, nil
}

// PreviewLeasePage is one page of the workspace's temporary tunnels.
type PreviewLeasePage struct {
	Items      []PreviewLease `json:"items"`
	NextCursor string         `json:"next_cursor,omitempty"`
	// Total counts everything the filters match, not only this page.
	Total int `json:"total"`
}

// ListPreviewLeasesFiltered lists temporary tunnels by their own states (active, ended, ready, …).
func (c *Client) ListPreviewLeasesFiltered(ctx context.Context, cursor string, limit int, filters url.Values) (PreviewLeasePage, error) {
	query := url.Values{"lifetime": {"temporary"}}
	maps.Copy(query, filters)
	page, err := c.ListTunnelsV1Filtered(ctx, cursor, limit, query)
	if err != nil {
		return PreviewLeasePage{}, err
	}
	out := PreviewLeasePage{Items: make([]PreviewLease, len(page.Items)), NextCursor: page.NextCursor, Total: page.Total}
	for i, tunnel := range page.Items {
		if out.Items[i], err = tunnel.Leased(); err != nil {
			return PreviewLeasePage{}, err
		}
	}
	return out, nil
}

// NormalizePreviewDomains converts user-supplied exact, apex, and one-label
// wildcard names into the canonical lower-case IDNA ASCII form. It sorts the
// result and rejects duplicate names after normalization, so the same request
// always has the same JSON and idempotency hash.
func NormalizePreviewDomains(domains []string) ([]string, error) {
	if len(domains) > MaxPreviewDomains {
		return nil, fmt.Errorf("%w: at most %d domains are allowed", ErrPreviewLeaseInvalid, MaxPreviewDomains)
	}
	result := make([]string, 0, len(domains))
	seen := make(map[string]struct{}, len(domains))
	for _, raw := range domains {
		name, err := NormalizePreviewDomain(raw)
		if err != nil {
			return nil, err
		}
		if _, exists := seen[name]; exists {
			return nil, fmt.Errorf("%w: duplicate domain %q", ErrPreviewLeaseInvalid, name)
		}
		seen[name] = struct{}{}
		result = append(result, name)
	}
	sort.Strings(result)
	return result, nil
}

// NormalizePreviewDomain validates one exact/apex or one-label wildcard
// hostname. A wildcard is allowed only as the complete first label. IP
// literals, ports, URL syntax, recursive wildcards, and local names are not
// preview domains because they cannot be verified as public DNS aliases.
func NormalizePreviewDomain(raw string) (string, error) {
	if strings.TrimSpace(raw) != raw || raw == "" || len(raw) > 253 || strings.ContainsAny(raw, "\r\n\x00 /?#:@") {
		return "", fmt.Errorf("%w: domain %q is invalid", ErrPreviewLeaseInvalid, raw)
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", fmt.Errorf("%w: domain %q contains whitespace or control characters", ErrPreviewLeaseInvalid, raw)
		}
	}
	wildcard := strings.HasPrefix(raw, "*.")
	value := raw
	if wildcard {
		value = strings.TrimPrefix(value, "*.")
		if value == "" || strings.Contains(value, "*") {
			return "", fmt.Errorf("%w: wildcard domain %q is invalid", ErrPreviewLeaseInvalid, raw)
		}
	} else if strings.Contains(raw, "*") {
		return "", fmt.Errorf("%w: wildcard must be the first label in %q", ErrPreviewLeaseInvalid, raw)
	}
	value = strings.TrimSuffix(value, ".")
	if net.ParseIP(value) != nil {
		return "", fmt.Errorf("%w: IP literals are not domains", ErrPreviewLeaseInvalid)
	}
	ascii, err := idna.Lookup.ToASCII(value)
	if err != nil || ascii == "" || len(ascii) > 253 || strings.Contains(ascii, "..") {
		return "", fmt.Errorf("%w: domain %q is not valid IDNA", ErrPreviewLeaseInvalid, raw)
	}
	ascii = strings.ToLower(ascii)
	labels := strings.Split(ascii, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("%w: domain %q must contain a DNS suffix", ErrPreviewLeaseInvalid, raw)
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("%w: domain %q has an invalid label", ErrPreviewLeaseInvalid, raw)
		}
		for _, character := range label {
			if (character < 'a' || character > 'z') && (character < '0' || character > '9') && character != '-' {
				return "", fmt.Errorf("%w: domain %q has an invalid label", ErrPreviewLeaseInvalid, raw)
			}
		}
	}
	if wildcard {
		if len(ascii)+2 > 253 {
			return "", fmt.Errorf("%w: wildcard domain %q is too long", ErrPreviewLeaseInvalid, raw)
		}
		return "*." + ascii, nil
	}
	return ascii, nil
}
