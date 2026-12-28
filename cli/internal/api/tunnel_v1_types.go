package api

import (
	"encoding/json"
	"errors"
	"time"

	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

const TunnelV1Schema = "paperboat.tunnel/v1"

var tunnelEndpointUUIDPattern = lazyre.New(`^endpoint_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

var (
	ErrUnsafeTunnelResponse = errors.New("paperboat-server returned an unsafe tunnel response")
	// ErrRedirected is returned before a redirected request is issued. A
	// tunnel response can contain credentials or control data, so following a
	// Location header would be an unsafe cross-origin data exfiltration path.
	ErrRedirected = errors.New("paperboat-server request was redirected")
)

const (
	// The v1 resource projections are deliberately bounded. Keep enough room
	// for a full page and nested safe metadata while refusing accidental or
	// hostile multi-megabyte responses.
	maxTunnelResponseBytes = clientapi.MaxResponseBytes
	maxTunnelRequestBytes  = 1 << 20
)

type TunnelOperation = tunnelv1.Operation

type Tunnel = tunnelv1.Tunnel

type TunnelPage = tunnelv1.TunnelPage

type TunnelOriginInput struct {
	Scheme       string  `json:"scheme"`
	Address      string  `json:"address"`
	PreserveHost *bool   `json:"preserve_host,omitempty"`
	HostOverride *string `json:"host_override,omitempty"`
	// AcknowledgeAbuseRisk: the owner confirmed sharing a UDP service that is often abused (tunnelrouterules.AbusedService).
	AcknowledgeAbuseRisk bool `json:"acknowledge_abuse_risk,omitempty"`
	// TLSPin is "sha256:<hex>" of the one certificate an https app may show; without it the certificate must verify.
	TLSPin string `json:"tls_pin,omitempty"`
}

// TunnelServiceInput is a published service of the creating machine and its port; the origins then have no address.
type TunnelServiceInput struct {
	ID   string `json:"id"`
	Port int    `json:"port"`
}

type TunnelCreateInput struct {
	Workspace string `json:"workspace,omitempty"`
	Name      string `json:"name"`
	// Subdomain is the label its address starts with; the server makes a random one without it.
	Subdomain  string            `json:"subdomain,omitempty"`
	AccessMode string            `json:"access_mode,omitempty"`
	Origin     TunnelOriginInput `json:"origin"`
	// UDPOrigin makes a public TCP tunnel serve UDP too, at the same address and port number.
	UDPOrigin *TunnelOriginInput `json:"udp_origin,omitempty"`
	ExpiresAt *time.Time         `json:"expires_at,omitempty"`
	// Region is the region of the workspace's own edges a TCP or UDP tunnel is in; empty for its primary one.
	Region  string              `json:"region,omitempty"`
	Service *TunnelServiceInput `json:"service,omitempty"`
}

type TunnelPatchInput struct {
	Name       *string `json:"name,omitempty"`
	AccessMode *string `json:"access_mode,omitempty"`
	// Subdomain moves the tunnel's public address to <subdomain> under the same base domain; the server validates it.
	Subdomain *string    `json:"subdomain,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

type TunnelMutation struct {
	Tunnel    Tunnel          `json:"tunnel"`
	Operation TunnelOperation `json:"operation"`
	Replayed  bool            `json:"replayed"`
	Changed   bool            `json:"changed"`
}

type TunnelRouteHostMatch = tunnelv1.RouteHostMatch

type TunnelRouteTLS = tunnelv1.RouteTLS

type TunnelRouteOrigin = tunnelv1.RouteOrigin

type TunnelRoute = tunnelv1.Route

type TunnelRoutePage = tunnelv1.RoutePage

type TunnelRouteInput struct {
	Name                 string                  `json:"name"`
	Protocol             string                  `json:"protocol"`
	HostMatch            TunnelRouteHostMatch    `json:"host_match"`
	PathPrefix           *string                 `json:"path_prefix,omitempty"`
	Origin               TunnelRouteOrigin       `json:"origin"`
	Priority             int32                   `json:"priority,omitempty"`
	ConnectTimeoutMS     int32                   `json:"connect_timeout_ms,omitempty"`
	IdleTimeoutMS        int32                   `json:"idle_timeout_ms,omitempty"`
	MaxConcurrentStreams int32                   `json:"max_concurrent_streams,omitempty"`
	RewriteRules         *tunnelrouterules.Rules `json:"rewrite_rules,omitempty"`
	ProxyProtocol        string                  `json:"proxy_protocol,omitempty"` // udp: off, first or every
	Region               string                  `json:"region,omitempty"`         // tcp, udp: a region of the workspace's own edges
}

type TunnelRoutePatch struct {
	Name                 *string               `json:"name,omitempty"`
	Protocol             *string               `json:"protocol,omitempty"`
	HostMatch            *TunnelRouteHostMatch `json:"host_match,omitempty"`
	PathPrefix           *string               `json:"-"`
	PathPrefixSet        bool                  `json:"-"`
	Origin               *TunnelRouteOrigin    `json:"origin,omitempty"`
	Priority             *int32                `json:"priority,omitempty"`
	ConnectTimeoutMS     *int32                `json:"connect_timeout_ms,omitempty"`
	IdleTimeoutMS        *int32                `json:"idle_timeout_ms,omitempty"`
	MaxConcurrentStreams *int32                `json:"max_concurrent_streams,omitempty"`
	DesiredState         *string               `json:"desired_state,omitempty"`
	ProxyProtocol        *string               `json:"proxy_protocol,omitempty"`
	// RewriteRules replaces the route's rules when RewriteRulesSet; no rules (nil or empty) clears them.
	RewriteRules    *tunnelrouterules.Rules `json:"-"`
	RewriteRulesSet bool                    `json:"-"`
}

// MarshalJSON preserves the distinction between an omitted path_prefix and
// an explicit null, which clears an existing route path without inventing a
// sentinel string value.
func (p TunnelRoutePatch) MarshalJSON() ([]byte, error) {
	type alias TunnelRoutePatch
	encoded, err := json.Marshal(alias(p))
	if err != nil {
		return nil, err
	}
	if !p.PathPrefixSet && p.PathPrefix == nil && !p.RewriteRulesSet {
		return encoded, nil
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return nil, err
	}
	if p.PathPrefixSet || p.PathPrefix != nil {
		if p.PathPrefix == nil {
			fields["path_prefix"] = nil
		} else {
			fields["path_prefix"] = *p.PathPrefix
		}
	}
	if p.RewriteRulesSet {
		if p.RewriteRules == nil {
			fields["rewrite_rules"] = tunnelrouterules.Rules{}
		} else {
			fields["rewrite_rules"] = p.RewriteRules
		}
	}
	return json.Marshal(fields)
}

type TunnelRouteMutation struct {
	Route     TunnelRoute     `json:"route"`
	Operation TunnelOperation `json:"operation"`
	Replayed  bool            `json:"replayed"`
	Changed   bool            `json:"changed"`
}

type TunnelDomain = tunnelv1.Domain

type TunnelDomainPage = tunnelv1.DomainPage

type TunnelDomainInput struct {
	Hostname            string `json:"hostname"`
	RouteID             string `json:"route_id"`
	Provider            string `json:"provider,omitempty"`
	CertificateStrategy string `json:"certificate_strategy,omitempty"`
}

type TunnelDomainMutation struct {
	Domain    TunnelDomain    `json:"domain"`
	Operation TunnelOperation `json:"operation"`
	Replayed  bool            `json:"replayed"`
	Changed   bool            `json:"changed"`
}

type TunnelEvent = tunnelv1.Event

type TunnelEventPage = tunnelv1.EventPage

type TunnelHealthDimension = tunnelv1.HealthDimension

type TunnelHealth = tunnelv1.Health

type TunnelLogEntry = tunnelv1.LogEntry

type TunnelLogPage = tunnelv1.LogPage
