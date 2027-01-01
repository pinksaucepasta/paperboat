package api

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

func validateRequestedLeaseDomains(requested []string, lease TunnelLease) error {
	canonical, err := NormalizeLeaseDomains(requested)
	if err != nil {
		return err
	}
	if len(canonical) == 0 {
		return nil
	}
	if len(lease.Domains) != len(canonical) {
		return fmt.Errorf("%w: server returned %d domains for %d requested domains", ErrTunnelLeaseInvalid, len(lease.Domains), len(canonical))
	}
	seen := make(map[string]struct{}, len(lease.Domains))
	for _, domain := range lease.Domains {
		if _, ok := seen[domain.Hostname]; ok {
			return fmt.Errorf("%w: server returned duplicate domain", ErrTunnelLeaseInvalid)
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
			return fmt.Errorf("%w: server omitted requested domain %q", ErrTunnelLeaseInvalid, want)
		}
	}
	return nil
}

func validateLeaseDomainSummaries(lease TunnelLease) error {
	if len(lease.Domains) > MaxLeaseDomains {
		return fmt.Errorf("%w: lease contains too many domains", ErrTunnelLeaseInvalid)
	}
	seenIDs := make(map[string]struct{}, len(lease.Domains))
	seenHosts := make(map[string]struct{}, len(lease.Domains))
	for index := range lease.Domains {
		domain := &lease.Domains[index]
		if err := validateDomain(domain); err != nil {
			return fmt.Errorf("%w: invalid domain at index %d: %w", ErrTunnelLeaseInvalid, index, err)
		}
		if domain.TunnelID != lease.ID {
			return fmt.Errorf("%w: domain at index %d belongs to another tunnel", ErrTunnelLeaseInvalid, index)
		}
		if _, ok := seenIDs[domain.ID]; ok {
			return fmt.Errorf("%w: duplicate domain ID", ErrTunnelLeaseInvalid)
		}
		if _, ok := seenHosts[domain.Hostname]; ok {
			return fmt.Errorf("%w: duplicate domain hostname", ErrTunnelLeaseInvalid)
		}
		seenIDs[domain.ID] = struct{}{}
		seenHosts[domain.Hostname] = struct{}{}
	}
	return nil
}

func validateTunnelLeaseCreateInput(input TunnelLeaseCreateRequest) error {
	if !validTunnelID(input.Lease.OwnerMachineID) || !validTunnelID(input.Lease.OwnerSessionID) || (input.Lease.OwnerSessionKind != "local_lease" && input.Lease.OwnerSessionKind != "foreground") {
		return fmt.Errorf("%w: owner machine and session are required", ErrTunnelLeaseInvalid)
	}
	mode := strings.ToLower(strings.TrimSpace(input.AccessMode))
	if mode != "" && mode != "public" && mode != "private" && mode != "team" {
		return fmt.Errorf("%w: access mode must be public, private, or team", ErrTunnelLeaseInvalid)
	}
	if input.ExpiresAt != nil && !input.ExpiresAt.After(time.Now().UTC()) {
		return fmt.Errorf("%w: expiration must be in the future", ErrTunnelLeaseInvalid)
	}
	scheme := strings.ToLower(strings.TrimSpace(input.Origin.Scheme))
	if scheme != "http" && scheme != "https" && scheme != "h2c" && scheme != "unix" && scheme != "tcp" {
		return fmt.Errorf("%w: target scheme is unsupported", ErrTunnelLeaseInvalid)
	}
	if strings.TrimSpace(input.Origin.Address) == "" || len(input.Origin.Address) > 512 || strings.ContainsAny(input.Origin.Address, "\r\n") {
		return fmt.Errorf("%w: target address is invalid", ErrTunnelLeaseInvalid)
	}
	if _, err := NormalizeLeaseDomains(input.Domains); err != nil {
		return err
	}
	return nil
}

func validateTunnelLease(lease TunnelLease) error {
	if !validTunnelID(lease.ID) || !validTunnelID(lease.AccountID) || !validTunnelID(lease.ActorID) || !validTunnelID(lease.OwnerMachineID) || !validTunnelID(lease.OwnerSessionID) || !validLeaseOwnerSessionKind(lease.OwnerSessionKind) {
		return fmt.Errorf("%w: required identity fields are missing", ErrTunnelLeaseInvalid)
	}
	if lease.RouteID != "" && !validTunnelID(lease.RouteID) {
		return fmt.Errorf("%w: carrier route identity is invalid", ErrTunnelLeaseInvalid)
	}
	if lease.AccessMode != "public" && lease.AccessMode != "private" && lease.AccessMode != "team" {
		return fmt.Errorf("%w: unsupported access mode", ErrTunnelLeaseInvalid)
	}
	if err := ValidateTunnelTarget(lease.Target); err != nil {
		return err
	}
	switch lease.EndpointState {
	case "ready":
		if !validLeaseHTTPSURL(lease.Endpoint) {
			return fmt.Errorf("%w: ready endpoint must be an HTTPS URL", ErrTunnelLeaseInvalid)
		}
	case "ended":
		if lease.Endpoint != "" && !validLeaseHTTPSURL(lease.Endpoint) || lease.State != "owner_disconnected" && lease.State != "expired" && lease.State != "stopped" {
			return fmt.Errorf("%w: an ended lease must have a terminal state, and its former endpoint is an HTTPS URL", ErrTunnelLeaseInvalid)
		}
	case "custom_domain_not_ready":
		if lease.Endpoint != "" || lease.State == "ready" {
			return fmt.Errorf("%w: unavailable custom domain must have no endpoint and cannot be ready", ErrTunnelLeaseInvalid)
		}
	default:
		return fmt.Errorf("%w: endpoint state is invalid", ErrTunnelLeaseInvalid)
	}
	if lease.LeaseDeadline.IsZero() || lease.CreatedAt.IsZero() || lease.LastRenewedAt.IsZero() {
		return fmt.Errorf("%w: lease deadline is missing", ErrTunnelLeaseInvalid)
	}
	if lease.UserDeadline != nil && lease.UserDeadline.IsZero() {
		return fmt.Errorf("%w: user deadline is invalid", ErrTunnelLeaseInvalid)
	}
	if !validTunnelLeaseState(lease.State) {
		return fmt.Errorf("%w: lease state is invalid", ErrTunnelLeaseInvalid)
	}
	if generation, err := tunnelLeaseETag(lease.ID, lease.ETag); err != nil {
		return err
	} else if generation != lease.Generation {
		return fmt.Errorf("%w: lease ETag is of another generation", ErrTunnelLeaseInvalid)
	}
	if err := validateLeaseDomainSummaries(lease); err != nil {
		return err
	}
	return nil
}

func validLeaseHTTPSURL(value string) bool {
	endpoint, err := url.Parse(value)
	return err == nil && endpoint.Scheme == "https" && endpoint.Hostname() != "" && endpoint.User == nil && endpoint.Opaque == "" && endpoint.RawQuery == "" && endpoint.Fragment == "" && (endpoint.Path == "" || endpoint.Path == "/") && (endpoint.RawPath == "" || endpoint.RawPath == "/")
}

// ValidateTunnelTarget checks the service a temporary tunnel leads to.
func ValidateTunnelTarget(target TunnelTarget) error {
	scheme := strings.ToLower(strings.TrimSpace(target.Scheme))
	if scheme != "http" && scheme != "https" && scheme != "h2c" && scheme != "unix" && scheme != "tcp" && scheme != "file" {
		return fmt.Errorf("%w: target scheme is unsupported", ErrTunnelLeaseInvalid)
	}
	if strings.TrimSpace(target.Address) == "" || !connectorprotocol.ValidOriginAddressSize(scheme, target.Address) || strings.ContainsAny(target.Address, "\r\n") {
		return fmt.Errorf("%w: target address is invalid", ErrTunnelLeaseInvalid)
	}
	if target.HostHeader != "" && (scheme != "http" && scheme != "https" && scheme != "h2c" || !connectorprotocol.ValidOriginHostName(target.HostHeader)) {
		return fmt.Errorf("%w: target host header is invalid", ErrTunnelLeaseInvalid)
	}
	return nil
}

func validTunnelLeaseState(value string) bool {
	switch value {
	case "connecting", "ready", "origin_unavailable", "paused", "owner_disconnected", "expired", "stopped":
		return true
	default:
		return false
	}
}

func tunnelLeaseETag(id, etag string) (int64, error) {
	value := strings.TrimSpace(etag)
	if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
		return 0, fmt.Errorf("%w: lease ETag is not strong", ErrTunnelLeaseInvalid)
	}
	parts := strings.Split(strings.Trim(value, `"`), ":")
	if len(parts) != 4 || parts[0] != "ptv1" || parts[1] != tunnelv1.Kind {
		return 0, fmt.Errorf("%w: lease ETag has the wrong resource", ErrTunnelLeaseInvalid)
	}
	decoded, err := base64url.Decode(parts[2])
	if err != nil || string(decoded) != id || base64.RawURLEncoding.EncodeToString(decoded) != parts[2] {
		return 0, fmt.Errorf("%w: lease ETag does not match the resource", ErrTunnelLeaseInvalid)
	}
	generation, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || generation < 1 {
		return 0, fmt.Errorf("%w: lease ETag generation is invalid", ErrTunnelLeaseInvalid)
	}
	return generation, nil
}

func validLeaseOwnerSessionKind(kind string) bool {
	return kind == "local_lease" || kind == "foreground" || kind == "lazy_runtime"
}
