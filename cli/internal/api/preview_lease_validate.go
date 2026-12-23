package api

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

func validateRequestedPreviewDomains(requested []string, lease PreviewLease) error {
	canonical, err := NormalizePreviewDomains(requested)
	if err != nil {
		return err
	}
	if len(canonical) == 0 {
		return nil
	}
	if len(lease.Domains) != len(canonical) {
		return fmt.Errorf("%w: server returned %d domains for %d requested domains", ErrPreviewLeaseInvalid, len(lease.Domains), len(canonical))
	}
	seen := make(map[string]struct{}, len(lease.Domains))
	for _, domain := range lease.Domains {
		if _, ok := seen[domain.Hostname]; ok {
			return fmt.Errorf("%w: server returned duplicate domain", ErrPreviewLeaseInvalid)
		}
		seen[domain.Hostname] = struct{}{}
	}
	for _, want := range canonical {
		found := false
		for _, domain := range lease.Domains {
			if domain.Hostname == want {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%w: server omitted requested domain %q", ErrPreviewLeaseInvalid, want)
		}
	}
	return nil
}

func validatePreviewDomainSummaries(lease PreviewLease) error {
	if len(lease.Domains) > MaxPreviewDomains {
		return fmt.Errorf("%w: lease contains too many domains", ErrPreviewLeaseInvalid)
	}
	seenIDs := make(map[string]struct{}, len(lease.Domains))
	seenHosts := make(map[string]struct{}, len(lease.Domains))
	for index := range lease.Domains {
		domain := &lease.Domains[index]
		if err := validateDomain(domain); err != nil {
			return fmt.Errorf("%w: invalid domain at index %d: %w", ErrPreviewLeaseInvalid, index, err)
		}
		if domain.TunnelID != lease.ID {
			return fmt.Errorf("%w: domain at index %d belongs to another tunnel", ErrPreviewLeaseInvalid, index)
		}
		if _, ok := seenIDs[domain.ID]; ok {
			return fmt.Errorf("%w: duplicate domain ID", ErrPreviewLeaseInvalid)
		}
		if _, ok := seenHosts[domain.Hostname]; ok {
			return fmt.Errorf("%w: duplicate domain hostname", ErrPreviewLeaseInvalid)
		}
		seenIDs[domain.ID] = struct{}{}
		seenHosts[domain.Hostname] = struct{}{}
	}
	return nil
}

func validatePreviewLeaseCreateInput(input PreviewLeaseCreateRequest) error {
	if !validPreviewID(input.Lease.OwnerMachineID) || !validPreviewID(input.Lease.OwnerSessionID) || (input.Lease.OwnerSessionKind != "local_lease" && input.Lease.OwnerSessionKind != "foreground") {
		return fmt.Errorf("%w: owner machine and session are required", ErrPreviewLeaseInvalid)
	}
	mode := strings.ToLower(strings.TrimSpace(input.AccessMode))
	if mode != "" && mode != "public" && mode != "private" && mode != "team" {
		return fmt.Errorf("%w: access mode must be public, private, or team", ErrPreviewLeaseInvalid)
	}
	if input.ExpiresAt != nil && !input.ExpiresAt.After(time.Now().UTC()) {
		return fmt.Errorf("%w: expiration must be in the future", ErrPreviewLeaseInvalid)
	}
	scheme := strings.ToLower(strings.TrimSpace(input.Origin.Scheme))
	if scheme != "http" && scheme != "https" && scheme != "h2c" && scheme != "unix" && scheme != "tcp" {
		return fmt.Errorf("%w: target scheme is unsupported", ErrPreviewLeaseInvalid)
	}
	if strings.TrimSpace(input.Origin.Address) == "" || len(input.Origin.Address) > 512 || strings.ContainsAny(input.Origin.Address, "\r\n") {
		return fmt.Errorf("%w: target address is invalid", ErrPreviewLeaseInvalid)
	}
	if _, err := NormalizePreviewDomains(input.Domains); err != nil {
		return err
	}
	return nil
}

func validateMutationLease(lease PreviewLease, idempotencyKey string) error {
	if err := validatePreviewLeaseIdempotencyKey(idempotencyKey); err != nil {
		return err
	}
	if err := validatePreviewLease(lease); err != nil {
		return err
	}
	if strings.TrimSpace(lease.ETag) == "" {
		return ErrPreviewLeaseETagRequired
	}
	if _, err := previewLeaseETag(lease.ID, lease.ETag); err != nil {
		return err
	}
	return nil
}

// validatePreviewLeaseIdempotencyKey keeps mutation keys stable across the
// client/server boundary. Header values containing whitespace, controls, or
// non-ASCII text are rejected instead of being silently trimmed or rewritten,
// which would make the server's idempotency fingerprint ambiguous.
func validatePreviewLeaseIdempotencyKey(value string) error {
	if value == "" || value != strings.TrimSpace(value) || len(value) > 256 {
		return errors.New("preview lease idempotency key is required")
	}
	for _, r := range value {
		if r > unicode.MaxASCII || unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("preview lease idempotency key is invalid")
		}
	}
	return nil
}

func validatePreviewLease(lease PreviewLease) error {
	if !validPreviewID(lease.ID) || !validPreviewID(lease.AccountID) || !validPreviewID(lease.ActorID) || !validPreviewID(lease.OwnerMachineID) || !validPreviewID(lease.OwnerSessionID) || !validPreviewOwnerSessionKind(lease.OwnerSessionKind) {
		return fmt.Errorf("%w: required identity fields are missing", ErrPreviewLeaseInvalid)
	}
	if lease.RouteID != "" && !validPreviewID(lease.RouteID) {
		return fmt.Errorf("%w: carrier route identity is invalid", ErrPreviewLeaseInvalid)
	}
	if lease.AccessMode != "public" && lease.AccessMode != "private" && lease.AccessMode != "team" {
		return fmt.Errorf("%w: unsupported access mode", ErrPreviewLeaseInvalid)
	}
	if err := validateTunnelTarget(lease.Target); err != nil {
		return err
	}
	switch lease.EndpointState {
	case "ready":
		if !validPreviewHTTPSURL(lease.Endpoint) {
			return fmt.Errorf("%w: ready endpoint must be an HTTPS URL", ErrPreviewLeaseInvalid)
		}
	case "ended":
		if lease.Endpoint != "" || lease.State != "owner_disconnected" && lease.State != "expired" && lease.State != "stopped" {
			return fmt.Errorf("%w: an ended lease must have no endpoint and a terminal state", ErrPreviewLeaseInvalid)
		}
	case "custom_domain_not_ready":
		if lease.Endpoint != "" || lease.State == "ready" {
			return fmt.Errorf("%w: unavailable custom domain must have no endpoint and cannot be ready", ErrPreviewLeaseInvalid)
		}
	default:
		return fmt.Errorf("%w: endpoint state is invalid", ErrPreviewLeaseInvalid)
	}
	if lease.LeaseDeadline.IsZero() || lease.CreatedAt.IsZero() || lease.LastRenewedAt.IsZero() {
		return fmt.Errorf("%w: lease deadline is missing", ErrPreviewLeaseInvalid)
	}
	if lease.UserDeadline != nil && lease.UserDeadline.IsZero() {
		return fmt.Errorf("%w: user deadline is invalid", ErrPreviewLeaseInvalid)
	}
	if !validPreviewLeaseState(lease.State) || !validPreviewAllocationState(lease.AllocationState) || !validPreviewEdgeState(lease.EdgeState) || !validPreviewOriginState(lease.OriginState) {
		return fmt.Errorf("%w: lease state is invalid", ErrPreviewLeaseInvalid)
	}
	if lease.ETag != "" {
		if _, err := previewLeaseETag(lease.ID, lease.ETag); err != nil {
			return err
		}
	}
	if err := validatePreviewDomainSummaries(lease); err != nil {
		return err
	}
	return nil
}

func validPreviewHTTPSURL(value string) bool {
	endpoint, err := url.Parse(value)
	return err == nil && endpoint.Scheme == "https" && endpoint.Hostname() != "" && endpoint.User == nil && endpoint.Opaque == "" && endpoint.RawQuery == "" && endpoint.Fragment == "" && (endpoint.Path == "" || endpoint.Path == "/") && (endpoint.RawPath == "" || endpoint.RawPath == "/")
}

// samePreviewLeaseIdentity ignores the access mode: its owner may change who can open a running preview. right is the
// server's answer: a temporary tunnel made permanent lost its time limit.
func samePreviewLeaseIdentity(left, right PreviewLease) bool {
	return left.ID == right.ID &&
		left.AccountID == right.AccountID && left.ActorID == right.ActorID &&
		left.OwnerMachineID == right.OwnerMachineID && left.OwnerSessionID == right.OwnerSessionID && left.OwnerSessionKind == right.OwnerSessionKind &&
		left.Target == right.Target &&
		left.CreatedAt.Equal(right.CreatedAt) && (right.Permanent || equalPreviewOptionalTime(left.UserDeadline, right.UserDeadline))
}

func equalPreviewOptionalTime(left, right *time.Time) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return left.Equal(*right)
}

func validateTunnelTarget(target TunnelTarget) error {
	scheme := strings.ToLower(strings.TrimSpace(target.Scheme))
	if scheme != "http" && scheme != "https" && scheme != "h2c" && scheme != "unix" && scheme != "tcp" && scheme != "file" {
		return fmt.Errorf("%w: target scheme is unsupported", ErrPreviewLeaseInvalid)
	}
	if strings.TrimSpace(target.Address) == "" || len(target.Address) > 512 || strings.ContainsAny(target.Address, "\r\n") {
		return fmt.Errorf("%w: target address is invalid", ErrPreviewLeaseInvalid)
	}
	if target.HostHeader != "" && (scheme != "http" && scheme != "https" && scheme != "h2c" || !connectorprotocol.ValidOriginHostName(target.HostHeader)) {
		return fmt.Errorf("%w: target host header is invalid", ErrPreviewLeaseInvalid)
	}
	return nil
}

func validPreviewID(value string) bool {
	value = strings.TrimSpace(value)
	if len(value) < 3 || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func validPreviewLeaseState(value string) bool {
	switch value {
	case "allocating", "connecting", "ready", "origin_unavailable", "owner_disconnected", "expired", "stopped":
		return true
	default:
		return false
	}
}

func validPreviewAllocationState(value string) bool {
	switch value {
	case "pending", "ready", "failed", "released":
		return true
	default:
		return false
	}
}

func validPreviewEdgeState(value string) bool {
	switch value {
	case "pending", "ready", "degraded", "down":
		return true
	default:
		return false
	}
}

func validPreviewOriginState(value string) bool {
	switch value {
	case "unknown", "ready", "unavailable":
		return true
	default:
		return false
	}
}

func previewLeaseETag(id, etag string) (int64, error) {
	value := strings.TrimSpace(etag)
	if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
		return 0, fmt.Errorf("%w: lease ETag is not strong", ErrPreviewLeaseInvalid)
	}
	parts := strings.Split(strings.Trim(value, `"`), ":")
	if len(parts) != 4 || parts[0] != "ptv1" || parts[1] != tunnelv1.Kind {
		return 0, fmt.Errorf("%w: lease ETag has the wrong resource", ErrPreviewLeaseInvalid)
	}
	decoded, err := base64url.Decode(parts[2])
	if err != nil || string(decoded) != id || base64.RawURLEncoding.EncodeToString(decoded) != parts[2] {
		return 0, fmt.Errorf("%w: lease ETag does not match the resource", ErrPreviewLeaseInvalid)
	}
	generation, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || generation < 1 {
		return 0, fmt.Errorf("%w: lease ETag generation is invalid", ErrPreviewLeaseInvalid)
	}
	return generation, nil
}

func validPreviewOwnerSessionKind(kind string) bool {
	return kind == "local_lease" || kind == "foreground" || kind == "lazy_runtime"
}
