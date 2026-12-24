package control

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/capver"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/edgelimits"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/shared/strictjson"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
)

const maxControlDocument = 1 << 20

var (
	ErrControlInvalid     = errors.New("private control configuration is invalid")
	ErrControlUnavailable = errors.New("private control is unavailable")
	// ErrRouteSnapshotMoved comes with ErrControlUnavailable when only the snapshot changed between its pages.
	ErrRouteSnapshotMoved   = errors.New("route snapshot changed between pages")
	ErrNodeObservationStale = errors.New("node observation is stale")
	// ErrNodeRefused: register got 409. The server holds this node out (retired, its region disabled, or an endpoint
	// other than the enrolled one); registering again changes nothing until an operator acts.
	ErrNodeRefused = errors.New("the control plane refused this edge node: it is retired, its region is disabled, or its endpoint differs from its enrolment; re-enrol the node (pbh install) or enable its region, then restart it")
	// ErrCredentialRefused: register or heartbeat got 401. The server does not accept this node's credential, whatever
	// the request; it is the cause of an ErrControlUnavailable failure, so the edge keeps serving what it holds.
	ErrCredentialRefused = errors.New("the control plane refused this edge node's credential; re-enrol the node (pbh install), or restart it if its credential was just replaced")
	// ErrMaintenance: the server is in maintenance mode, for everybody. It is the cause of an ErrControlUnavailable failure.
	ErrMaintenance = errors.New("the server is under maintenance")
	// ErrUpdateRequired: the server answered 426, this release is below the minimum supported version. The edge
	// keeps serving; the response excerpt carries the server's reason.
	ErrUpdateRequired = errors.New("this Paperboat edge release is below the minimum supported version: press Update for this node in the console (self-hosted) or admin (Paperboat-managed), or run the pbh install command on the host again")
	// ErrCertificateNotIssuedYet: the on-demand certificate request got 409. The server has no
	// leaf to give for that host now: not one it issues (a stray name, a revoked or changed domain),
	// or one still being issued, not ready, or waiting for DNS. The handshake falls back to the
	// platform wildcard and a later handshake asks again.
	ErrCertificateNotIssuedYet = errors.New("no certificate for this host yet")
)

// expectedAnswer reports whether a failed control request is the server's answer to the request
// (a refusal, "stale", or the caller giving up) rather than control-plane unavailability. Only
// unavailability is recorded as a control failure; an answer about the edge's own identity or a
// malformed request (401 on node identity, 400) still is, because it is an edge bug.
func expectedAnswer(err error) bool {
	var refused *BrowserTerminalRefused
	for _, answer := range []error{context.Canceled, ErrMaintenance, ErrNodeObservationStale, ErrCertificateNotIssuedYet,
		ErrBrowserUnauthenticated, ErrBrowserDenied, ErrBrowserRouteUnavailable, ErrBrowserCapacity, ErrLazyHostOffline, ErrLazyOriginUnavailable, ErrLazyGenerationConflict,
		ErrLazyCooldown, ErrLazyCapacity, ErrPrivateAccessGrantUnauthorized, ErrPrivateAccessGrantForbidden, ErrInspectorAccessDenied} {
		if errors.Is(err, answer) {
			return true
		}
	}
	return errors.As(err, &refused)
}

// OnDemandCertificateTimeout bounds one on-demand certificate request (the TLS handshake waits
// for it; certmagic waits up to 2 min, the selector caps its wait at 30 s).
const OnDemandCertificateTimeout = 30 * time.Second

type HTTPConfig struct {
	BaseURL    string
	Credential string
	Timeout    time.Duration
	TLS        *tls.Config
	Client     *http.Client
	// Dial reaches the control plane; nil: httptransport.DialIPv4First.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// ControlFailure receives a failed request's call (its fixed API path or name), support reference and error;
	// ControlRecovered the call of each request that succeeded.
	ControlFailure   func(context.Context, string, string, error)
	ControlRecovered func(string)
	ControlTrace     func(context.Context, string) (string, string, func(string, string))
	// NodeReady, when set, is closed once the server has recorded this edge process as ready.
	// Requests the server refuses from an unready node (browser access, private access grants,
	// on-demand certificates) wait for it within their own context.
	NodeReady <-chan struct{}
	// CarrierTunnelHost is this node's HTTPS carrier tunnel name ("" when it serves none): runtime and endpoint
	// admissions may list that tunnel after h2 and h3 (ExpectedRuntimeAdmissionOnNode).
	CarrierTunnelHost string
	// Maintenance learns from the answers to register and heartbeat whether the server is in maintenance.
	Maintenance *maintenance.State
}

type HTTPClient struct {
	base       *url.URL
	credential string
	client     *http.Client
	// onDemand sends the on-demand certificate request: the server waits there for an issuance
	// already in flight (an ACME leaf takes seconds), longer than the control timeout.
	onDemand *http.Client
	// ingress sends the ingress decisions fetch with its own, longer timeout (connectorprotocol.IngressFetchTimeout).
	ingress *http.Client
	// longPoll sends the held endpoint pull (EdgeRequest.WaitMilliseconds): it has no fixed timeout, the caller's
	// context bounds it at the wait plus the control timeout.
	longPoll         *http.Client
	controlFailure   func(context.Context, string, string, error)
	controlRecovered func(string)
	controlTrace     func(context.Context, string) (string, string, func(string, string))
	nodeReady        <-chan struct{}
	tunnelHost       string
	maintenance      *maintenance.State
	signerMu         sync.RWMutex
	signer           DistributionRequestSigner
	// routesVersion and routesHeld are the last canonical route answer; the server answers
	// "unchanged" to its version (F21-38).
	routesMu      sync.Mutex
	routesVersion string
	routesHeld    RouteSnapshot
	routesCursor  string    // where the held answer ends, for reading only what changed since
	routesWoken   bool      // the server said that tunnel routes changed: the next read asks for the changes only
	routesQuiet   time.Time // when the server last answered "unchanged"; zero after a changed answer
	routesGap     time.Duration
	// silent drops this process's node state reports (registration, heartbeat, route and
	// carrier observations). During an install handover two processes share one node and
	// process epoch: the old one reports until it releases, the new one from then on, so the
	// server never sees a re-registration (which resets the node to not ready) or two views.
	silent atomic.Bool
	// credentialRefused is set while the last register or heartbeat got 401 (heldRequest).
	credentialRefused atomic.Bool
}

// SetSilent turns this process's node state reports off or on. Pulls and usage are unaffected.
func (c *HTTPClient) SetSilent(silent bool) { c.silent.Store(silent) }

// Silent reports whether this process is not the reporting one: a replacement still warming up, or the serving
// process after it released to the replacement. Failures in that window are not control outages.
func (c *HTTPClient) Silent() bool { return c.silent.Load() }

// routeQuietGap is how long an unchanged route set is served from memory before the edge asks
// again, so an idle edge makes at most one route request per gap whatever its control interval.
const routeQuietGap = 10 * time.Second

// RoutesChanged ends the quiet gap: the next DesiredRouteSnapshot asks the server, for what changed. The tunnel change
// watch calls it when the server reports one; without it a new tunnel's route waited out the gap on any edge
// that had just been answered "unchanged" (`pb tunnel create --wait` 11-13 s instead of 2 s).
func (c *HTTPClient) RoutesChanged() {
	c.routesMu.Lock()
	c.routesQuiet, c.routesWoken = time.Time{}, true
	c.routesMu.Unlock()
}

func (c *HTTPClient) routeQuietGap() time.Duration {
	if c.routesGap > 0 {
		return c.routesGap
	}
	return routeQuietGap
}

func NewHTTPClient(config HTTPConfig) (*HTTPClient, error) {
	base, err := url.Parse(config.BaseURL)
	if err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || (base.Path != "" && base.Path != "/") || len(config.Credential) < 32 || config.Timeout <= 0 {
		return nil, ErrControlInvalid
	}
	client := config.Client
	if client == nil {
		tlsConfig := config.TLS
		if tlsConfig == nil {
			tlsConfig = &tls.Config{MinVersion: tls.VersionTLS13}
		} else {
			tlsConfig = tlsConfig.Clone()
			if tlsConfig.MinVersion < tls.VersionTLS13 {
				tlsConfig.MinVersion = tls.VersionTLS13
			}
		}
		client = &http.Client{Transport: controlTransport(tlsConfig, config.Dial)}
	} else {
		cloned := *client
		client = &cloned
	}
	client.Transport = capver.Transport(client.Transport)
	client.Timeout = config.Timeout
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return ErrControlUnavailable }
	onDemand := *client
	onDemand.Timeout = max(config.Timeout, OnDemandCertificateTimeout)
	ingress := *client
	ingress.Timeout = max(config.Timeout, connectorprotocol.IngressFetchTimeout)
	longPoll := *client
	longPoll.Timeout = 0
	return &HTTPClient{base: base, credential: config.Credential, client: client, onDemand: &onDemand, ingress: &ingress, longPoll: &longPoll, controlTrace: config.ControlTrace, controlFailure: config.ControlFailure, controlRecovered: config.ControlRecovered, nodeReady: config.NodeReady, tunnelHost: config.CarrierTunnelHost, maintenance: config.Maintenance}, nil
}

// controlIdleConnsPerHost keeps a burst's connections to control for the next burst. The zero http.Transport kept 2
// (net/http DefaultMaxIdleConnsPerHost), so an edge whose route workers, pulls and sign-ins overlap closed the rest
// after each burst and dialed again: us-west-1 opened ~32 new TCP+TLS connections a minute to the API in Helsinki
// (170 ms RTT), so a sign-in redeem often waited for a fresh handshake, and one lost handshake packet costs a 1 s,
// then 3 s retransmit (P-02, 2026-12-08 16:11Z and 16:12Z: the redeem took ~4 s to reach the server, 26 ms there).
const controlIdleConnsPerHost = 64

// controlIdleConnTimeout drops an idle connection before the API's proxy does (Caddy closes idle connections after
// 5 min), so a request is not written onto a connection the proxy has just closed.
const controlIdleConnTimeout = 90 * time.Second

// controlTransport is the transport of every control request: HTTP/1.1 as before, with idle connections kept warm.
func controlTransport(tlsConfig *tls.Config, dial func(context.Context, string, string) (net.Conn, error)) *http.Transport {
	if dial == nil {
		dial = httptransport.DialIPv4First
	}
	return &http.Transport{
		DialContext:         dial,
		TLSClientConfig:     tlsConfig,
		MaxIdleConns:        controlIdleConnsPerHost,
		MaxIdleConnsPerHost: controlIdleConnsPerHost,
		IdleConnTimeout:     controlIdleConnTimeout,
		TLSHandshakeTimeout: 10 * time.Second,
	}
}

// ErrNodeNotReady means the request was not sent because the edge process is not ready yet.
var ErrNodeNotReady = errors.New("edge node is not ready yet")

// awaitNodeReady holds a request the server would refuse from an unready node; it sends nothing.
func (c *HTTPClient) awaitNodeReady(ctx context.Context) error {
	if c.nodeReady == nil {
		return nil
	}
	select {
	case <-c.nodeReady:
		return nil
	case <-ctx.Done():
		return errors.Join(ErrNodeNotReady, ctx.Err())
	}
}

// SetDistributionRequestSigner installs the node-private signer used for
// certificate pull/ack requests. The bearer remains an outer transport
// credential, while this proof binds the exact body to the registered node
// process. It is intentionally optional for the legacy control exchanges.
func (c *HTTPClient) SetDistributionRequestSigner(signer DistributionRequestSigner) error {
	if c == nil || signer == nil {
		return ErrControlInvalid
	}
	c.signerMu.Lock()
	c.signer = signer
	c.signerMu.Unlock()
	return nil
}

func (c *HTTPClient) distributionRequestSigner() DistributionRequestSigner {
	if c == nil {
		return nil
	}
	c.signerMu.RLock()
	signer := c.signer
	c.signerMu.RUnlock()
	return signer
}

func (c *HTTPClient) ReportUsage(ctx context.Context, report UsageReport) (UsageResult, error) {
	var result UsageResult
	wire := struct {
		Authority   string          `json:"authority_id"`
		OperationID string          `json:"operation_id"`
		Node        string          `json:"edge_node_id"`
		Epoch       string          `json:"counter_epoch"`
		Environment string          `json:"environment_id"`
		Route       string          `json:"route_id"`
		Revision    uint64          `json:"route_revision"`
		Direction   string          `json:"direction"`
		Bytes       uint64          `json:"bytes"`
		Start       time.Time       `json:"interval_start"`
		End         time.Time       `json:"interval_end"`
		Payload     json.RawMessage `json:"signed_payload,omitempty"`
	}{report.Key.Authority, report.OperationID, report.Key.Node, report.Key.Epoch, report.Key.Environment, report.Key.Route, report.Key.Revision, report.Key.Direction, report.Bytes, report.Interval[0], report.Interval[1], json.RawMessage(report.Payload)}
	if err := c.post(ctx, "/v1/edge/usage-reports", wire, &result); err != nil {
		return UsageResult{}, err
	}
	if result.Disposition != "accounted" && result.Disposition != "expired_not_billed" {
		return UsageResult{}, ErrControlUnavailable
	}
	return result, nil
}

func (c *HTTPClient) RegisterNode(ctx context.Context, registration NodeRegistration) error {
	if err := registration.Validate(); err != nil {
		return fmt.Errorf("%w: validate node registration; check the node identity, carrier endpoint and capacity: %w", ErrControlInvalid, err)
	}
	if c.silent.Load() {
		return nil
	}
	return c.post(ctx, "/v1/nodes/register", registration, nil)
}
func (c *HTTPClient) Heartbeat(ctx context.Context, observation NodeObservation) (NodeAnswer, error) {
	var answer NodeAnswer
	if c.silent.Load() {
		return answer, nil
	}
	if err := c.post(ctx, "/v1/nodes/heartbeat", observation, &answer); err != nil {
		return NodeAnswer{}, err
	}
	if answer.IngressLimits != nil && answer.IngressLimits.Validate() != nil || answer.DrainDeadline != nil && *answer.DrainDeadline <= 0 {
		return NodeAnswer{}, &RequestFailure{Path: "/v1/nodes/heartbeat", Category: "response_invalid", SupportReference: controlReference(ctx), Err: ErrControlUnavailable, Cause: edgelimits.ErrInvalid}
	}
	return answer, nil
}

type routeAssignmentWire struct {
	RouteID                    string                  `json:"route_id"`
	Revision                   uint64                  `json:"route_revision"`
	Environment                string                  `json:"environment_id"`
	AccountID                  string                  `json:"account_id"`
	HostID                     string                  `json:"host_id"`
	MachineIdentityPublicKey   string                  `json:"machine_identity_public_key"`
	MachineIdentityThumbprint  string                  `json:"machine_identity_thumbprint"`
	TunnelID                   string                  `json:"tunnel_id"`
	ResourceID                 string                  `json:"resource_id,omitempty"`
	ConnectorID                string                  `json:"connector_id"`
	Generation                 uint64                  `json:"connector_generation"`
	ConnectorSessionID         string                  `json:"connector_session_id"`
	ConnectorProcessGeneration uint64                  `json:"connector_process_generation"`
	ConfigGeneration           uint64                  `json:"config_generation"`
	ConfigContentHash          string                  `json:"config_content_hash"`
	AssignmentID               string                  `json:"assignment_id"`
	AssignmentGeneration       uint64                  `json:"assignment_generation"`
	EdgeFailureDomain          string                  `json:"edge_failure_domain"`
	EdgeProcessEpoch           string                  `json:"edge_process_epoch"`
	NodeID                     string                  `json:"edge_node_id"`
	Kind                       string                  `json:"kind"`
	PublicHost                 string                  `json:"public_host"`
	MatchType                  string                  `json:"match_type"`
	MatchHostname              string                  `json:"match_hostname"`
	WildcardSuffix             string                  `json:"wildcard_suffix"`
	PathPrefix                 string                  `json:"path_prefix"`
	Priority                   int                     `json:"priority"`
	Protocol                   string                  `json:"protocol"`
	PublicTCPListenerID        string                  `json:"public_tcp_listener_id"`
	PublicTCPPort              uint16                  `json:"public_tcp_port"`
	Entry                      string                  `json:"entry"`
	OriginScheme               string                  `json:"origin_scheme"`
	AccessMode                 string                  `json:"access_mode"`
	ViewerPolicyGeneration     uint64                  `json:"viewer_policy_generation"`
	Temporary                  bool                    `json:"temporary"`
	OriginAddress              string                  `json:"origin_address"`
	PreserveHost               bool                    `json:"preserve_host"`
	HostOverride               string                  `json:"host_override"`
	RewriteRules               *tunnelrouterules.Rules `json:"rewrite_rules"`
	DomainBindings             []DomainBinding         `json:"domain_bindings"`
	State                      string                  `json:"state"`
	DesiredState               string                  `json:"desired_state"`
	ObservedState              string                  `json:"observed_state"`
	Target                     struct {
		Host                       string `json:"host"`
		Port                       uint16 `json:"port"`
		Address                    string `json:"address"`
		RouteID                    string `json:"route_id"`
		ConnectorSessionID         string `json:"connector_session_id"`
		ConnectorProcessGeneration uint64 `json:"connector_process_generation"`
		ConfigGeneration           uint64 `json:"config_generation"`
	} `json:"target"`
	RouteState  string `json:"route_state"`
	RouteReason string `json:"route_reason"`
}

func (c *HTTPClient) DesiredRoutes(ctx context.Context, nodeID string) ([]RouteAssignment, error) {
	snapshot, err := c.DesiredRouteSnapshot(ctx, nodeID, "")
	if err != nil {
		return nil, err
	}
	return snapshot.Routes, nil
}

func (c *HTTPClient) DesiredRouteSnapshot(ctx context.Context, nodeID, processEpoch string) (RouteSnapshot, error) {
	if nodeID == "" {
		return RouteSnapshot{}, ErrControlInvalid
	}
	var result struct {
		Complete   *bool                 `json:"complete"`
		Unchanged  bool                  `json:"unchanged"`
		Version    string                `json:"version"`
		NextCursor string                `json:"next_cursor"`
		Routes     []routeAssignmentWire `json:"routes"`
		// ChangedRouteIDs: Routes are only these routes, and one of them that is not there is gone.
		ChangedRouteIDs []string `json:"changed_route_ids"`
		ChangedCursor   string   `json:"changed_cursor"`
	}
	request := struct {
		NodeID       string `json:"edge_node_id"`
		ProcessEpoch string `json:"process_epoch,omitempty"`
		Version      string `json:"version,omitempty"`
		Cursor       string `json:"cursor,omitempty"`
		Since        string `json:"since,omitempty"`
	}{NodeID: nodeID, ProcessEpoch: processEpoch}
	if processEpoch != "" {
		c.routesMu.Lock()
		request.Version = c.routesVersion
		if request.Version != "" && !c.routesQuiet.IsZero() && time.Since(c.routesQuiet) < c.routeQuietGap() {
			held := c.routesHeld
			held.Routes = append([]RouteAssignment(nil), held.Routes...)
			c.routesMu.Unlock()
			return held, nil
		}
		if c.routesWoken {
			request.Since, c.routesWoken = c.routesCursor, false
		}
		c.routesMu.Unlock()
	}
	// The snapshot is every route of this node across all accounts, so it arrives in pages; every page must carry the
	// first page's version (a snapshot that changed in between is read again by the next reconcile, never joined).
	heldVersion := request.Version
	var firstVersion, firstCursor string
	var pages [][]routeAssignmentWire
	total := 0
	for page := 0; ; page++ {
		result.Routes, result.NextCursor = nil, ""
		if err := c.postNodeWithMaximum(ctx, "/v1/edge/routes/desired-state", "", request, &result, connectorprotocol.MaximumSnapshotBytes); err != nil {
			return RouteSnapshot{}, err
		}
		if page == 0 {
			firstVersion, firstCursor = result.Version, result.ChangedCursor
		} else if result.Unchanged || result.Version != firstVersion {
			return RouteSnapshot{}, errors.Join(ErrControlUnavailable, ErrRouteSnapshotMoved)
		}
		if result.Unchanged {
			break
		}
		pages = append(pages, result.Routes)
		total += len(result.Routes)
		if result.NextCursor == "" {
			break
		}
		request.Version, request.Since, request.Cursor = "", "", result.NextCursor
	}
	request.Version = heldVersion
	if result.Unchanged {
		c.routesMu.Lock()
		defer c.routesMu.Unlock()
		if request.Version == "" || result.Version != request.Version {
			return RouteSnapshot{}, ErrControlUnavailable
		}
		c.routesQuiet, c.routesCursor = time.Now(), firstCursor
		held := c.routesHeld
		held.Routes = append([]RouteAssignment(nil), held.Routes...)
		return held, nil
	}
	joined := make([]routeAssignmentWire, 0, total)
	for _, page := range pages {
		joined = append(joined, page...)
	}
	result.Routes = joined
	// A canonical request is always a complete snapshot.  Treat a missing or
	// false completion marker as an unavailable control response rather than
	// allowing a truncated route list to revoke the last-known-good registry.
	if processEpoch != "" && (result.Complete == nil || !*result.Complete) {
		return RouteSnapshot{}, ErrControlUnavailable
	}
	complete := result.Complete != nil && *result.Complete
	routes := make([]RouteAssignment, 0, len(result.Routes))
	canonical := false
	for _, wire := range result.Routes {
		isCanonical := wire.AssignmentID != "" || wire.Kind == "tunnel_http_wss" || wire.Kind == "tunnel_tcp" || wire.Kind == "tunnel_udp" || wire.Kind == "tunnel_private_tcp" || wire.ConfigContentHash != ""
		if isCanonical {
			canonical = true
		}
		originAddress := wire.OriginAddress
		if !isCanonical && originAddress == "" {
			originAddress = wire.Target.Address
		}
		matchType := wire.MatchType
		// The durable store calls its server-owned endpoint match "managed".
		// The edge matcher uses the more explicit "managed_exact" name to
		// distinguish it from customer exact and wildcard bindings. Normalize
		// that persistence vocabulary at the control boundary.
		if isCanonical && matchType == "managed" {
			matchType = "managed_exact"
		}
		assignment := RouteAssignment{
			RouteID: wire.RouteID, Revision: wire.Revision, Environment: wire.Environment, AccountID: wire.AccountID,
			HostID: wire.HostID, MachineIdentityPublicKey: wire.MachineIdentityPublicKey, MachineIdentityThumbprint: wire.MachineIdentityThumbprint,
			TunnelID: wire.TunnelID, ResourceID: wire.ResourceID, ConnectorID: wire.ConnectorID, Generation: wire.Generation,
			ConnectorSessionID: wire.ConnectorSessionID, ConnectorProcessGeneration: wire.ConnectorProcessGeneration,
			ConfigGeneration: wire.ConfigGeneration, ConfigContentHash: wire.ConfigContentHash,
			AssignmentID: wire.AssignmentID, AssignmentGeneration: wire.AssignmentGeneration,
			EdgeFailureDomain: wire.EdgeFailureDomain, EdgeProcessEpoch: wire.EdgeProcessEpoch,
			NodeID: wire.NodeID, Kind: wire.Kind, PublicHost: wire.PublicHost, MatchType: matchType,
			MatchHostname: wire.MatchHostname, WildcardSuffix: wire.WildcardSuffix, PathPrefix: wire.PathPrefix,
			Priority: wire.Priority, Protocol: wire.Protocol, OriginScheme: wire.OriginScheme, AccessMode: wire.AccessMode,
			PublicTCPListenerID: wire.PublicTCPListenerID, PublicTCPPort: wire.PublicTCPPort, Entry: wire.Entry,
			ViewerPolicyGeneration: wire.ViewerPolicyGeneration, Temporary: wire.Temporary, OriginAddress: originAddress,
			PreserveHost: wire.PreserveHost, HostOverride: wire.HostOverride, RewriteRules: wire.RewriteRules, DomainBindings: append([]DomainBinding(nil), wire.DomainBindings...), State: wire.State,
			DesiredState: wire.DesiredState, ObservedState: wire.ObservedState, TargetHost: wire.Target.Host,
			TargetPort: wire.Target.Port, TargetRouteID: wire.Target.RouteID,
			TargetConnectorSessionID:  wire.Target.ConnectorSessionID,
			TargetConnectorProcessGen: wire.Target.ConnectorProcessGeneration,
			TargetConfigGeneration:    wire.Target.ConfigGeneration,
			RouteState:                wire.RouteState, RouteReason: wire.RouteReason, Canonical: isCanonical,
		}
		routes = append(routes, assignment)
	}
	// A successful complete response with an explicit process epoch is the
	// canonical desired set, even when the server includes retained legacy
	// rows in the same document. The worker filters those rows into its
	// independent legacy registry. Legacy callers omit the epoch and retain
	// their old empty behavior.
	if complete && processEpoch != "" {
		canonical = true
	}
	snapshot := RouteSnapshot{Routes: routes, Complete: complete, Canonical: canonical}
	if processEpoch != "" {
		c.routesMu.Lock()
		if len(result.ChangedRouteIDs) > 0 {
			// The held answer has no version of its own now: the next read that no change woke is a whole one.
			held := slices.DeleteFunc(slices.Clone(c.routesHeld.Routes), func(r RouteAssignment) bool { return slices.Contains(result.ChangedRouteIDs, r.RouteID) })
			snapshot.Routes, result.Version = append(held, routes...), ""
		}
		c.routesVersion, c.routesHeld, c.routesCursor, c.routesQuiet = result.Version, snapshot, firstCursor, time.Time{}
		c.routesMu.Unlock()
		snapshot.Routes = slices.Clone(snapshot.Routes)
	}
	return snapshot, nil
}

func (c *HTTPClient) Revocations(ctx context.Context) ([]byte, error) {
	return c.trustDocument(ctx, "/v1/trust/revocations", connectorprotocol.MaximumSnapshotBytes)
}

func (c *HTTPClient) JWKS(ctx context.Context) ([]byte, error) {
	return c.trustDocument(ctx, "/v1/trust/jwks", maxControlDocument)
}

// heldRequest answers a background request here while the server refuses this node's credential: each would only be
// refused too, and every loop asked every interval for as long as that lasted. The heartbeat (and the registration it
// may need) keeps asking on the node worker's backoff and ends it; the ingress decisions have a backoff of their own.
// Maintenance holds every one of them the same way.
func (c *HTTPClient) heldRequest(path string) error {
	if c.maintenance.On() && !nodeStatePath(path) {
		return &RequestFailure{Path: path, Status: http.StatusServiceUnavailable, Category: "http_status", Err: ErrControlUnavailable, Cause: ErrMaintenance}
	}
	if !c.credentialRefused.Load() || nodeStatePath(path) || path == ingressDecisionsPath {
		return nil
	}
	return &RequestFailure{Path: path, Status: http.StatusUnauthorized, Category: "http_status", Err: ErrControlUnavailable, Cause: ErrCredentialRefused}
}

// nodeStatePath: the server refuses these with 401 only for the credential itself. Other paths also answer 401 to a
// process it has not recorded as registered or ready.
func nodeStatePath(path string) bool {
	return path == "/v1/nodes/register" || path == "/v1/nodes/heartbeat"
}

func (c *HTTPClient) trustDocument(ctx context.Context, path string, maximum int64) (data []byte, resultErr error) {
	if err := c.heldRequest(path); err != nil {
		return nil, err
	}
	ctx, finish := c.startRequest(ctx, "dependency_health", path)
	defer func() { finish(resultErr) }()
	endpoint := c.base.ResolveReference(&url.URL{Path: path})
	var response *http.Response
	var err error
	for attempt := 1; ; attempt++ {
		request, buildErr := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if buildErr != nil {
			return nil, ErrControlInvalid
		}
		request.Header.Set("Authorization", "Bearer "+c.credential)
		c.applyTraceHeaders(ctx, request.Header)
		request.Header.Set("Accept", "application/json")
		if response, err = c.client.Do(request); err == nil || !resendAfterCut(ctx, attempt, err) {
			break
		}
	}
	if err != nil {
		return nil, &RequestFailure{Path: path, Category: "transport", SupportReference: controlReference(ctx), Err: ErrControlUnavailable, Cause: err}
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, responseFailure(ctx, path, response, maxControlDocument)
	}
	data, err = io.ReadAll(io.LimitReader(response.Body, maximum+1))
	if err != nil {
		return nil, &RequestFailure{Path: path, Category: "transport", SupportReference: controlReference(ctx), Err: ErrControlUnavailable, Cause: err}
	}
	if len(data) == 0 || int64(len(data)) > maximum {
		return nil, ErrControlUnavailable
	}
	return data, nil
}

// routeObservationBatch is how many routes one observation request reports. The server applies a request in one
// transaction (several statements per route): 1,000 routes in one request took over 5 s, the edge's control timeout, so
// the request was cancelled, rolled back and sent again, and no route was ever reported ready (F21-168). Batches are
// independent and idempotent: each commits on its own, so a failure loses only the batches after it.
const routeObservationBatch = 100

func (c *HTTPClient) ObserveRoutes(ctx context.Context, nodeID string, routes []RouteObservation) error {
	if c.silent.Load() {
		return nil
	}
	for start := 0; start < len(routes) || start == 0; start += routeObservationBatch {
		end := min(start+routeObservationBatch, len(routes))
		if err := c.post(ctx, "/v1/edge/routes/observations", struct {
			NodeID string             `json:"edge_node_id"`
			Routes []RouteObservation `json:"routes"`
		}{NodeID: nodeID, Routes: routes[start:end]}, nil); err != nil {
			return err
		}
	}
	return nil
}

// Peers returns the managed edge nodes this node may link to (the server's peer directory) and this node's own
// region; a self-hosted node gets none. The response is read tolerantly: a field a newer server adds is ignored.
func (c *HTTPClient) Peers(ctx context.Context, nodeID, epoch string) (nodemesh.PeersResponse, error) {
	request := nodemesh.PeersRequest{NodeID: nodeID, ProcessEpoch: epoch}
	if request.Validate() != nil {
		return nodemesh.PeersResponse{}, ErrControlInvalid
	}
	if err := c.awaitNodeReady(ctx); err != nil {
		return nodemesh.PeersResponse{}, err
	}
	var output nodemesh.PeersResponse
	if err := c.postNodeWithMaximumAndIdentity(ctx, nodemesh.PeersPath, nodeID, epoch, request, &output, maxControlDocument); err != nil {
		return nodemesh.PeersResponse{}, err
	}
	return output, nil
}

// Holders returns one page of the server's snapshot of which nodes hold which names; page is the previous
// answer's Next ("" for the first).
func (c *HTTPClient) Holders(ctx context.Context, nodeID, epoch, page string, limit int) (nodemesh.HoldersResponse, error) {
	request := nodemesh.HoldersRequest{NodeID: nodeID, ProcessEpoch: epoch, Page: page, Limit: limit}
	if request.Validate() != nil {
		return nodemesh.HoldersResponse{}, ErrControlInvalid
	}
	if err := c.awaitNodeReady(ctx); err != nil {
		return nodemesh.HoldersResponse{}, err
	}
	var output nodemesh.HoldersResponse
	if err := c.postNodeWithMaximumAndIdentity(ctx, nodemesh.HoldersPath, nodeID, epoch, request, &output, 16<<20); err != nil {
		return nodemesh.HoldersResponse{}, err
	}
	if len(output.Holders) > request.PageLimit() {
		return nodemesh.HoldersResponse{}, ErrControlUnavailable
	}
	return output, nil
}

func (c *HTTPClient) post(ctx context.Context, path string, input, output any) error {
	return c.postNode(ctx, path, "", input, output)
}

func (c *HTTPClient) postNode(ctx context.Context, path, nodeID string, input, output any) error {
	return c.postNodeWithMaximum(ctx, path, nodeID, input, output, maxControlDocument)
}

func (c *HTTPClient) postNodeWithMaximum(ctx context.Context, path, nodeID string, input, output any, maximum int) error {
	return c.postNodeWithMaximumAndIdentity(ctx, path, nodeID, "", input, output, maximum)
}

// postNodeWithMaximumAndIdentity carries the process epoch alongside the
// node header for internal node-scoped exchanges. The server must still
// derive the authenticated principal independently; these headers are only
// a binding check and are never an authority by themselves.
func (c *HTTPClient) postNodeWithMaximumAndIdentity(ctx context.Context, path, nodeID, processEpoch string, input, output any, maximum int) (resultErr error) {
	operation := "control_reconcile"
	if path == "/v1/edge/usage-reports" {
		operation = "usage_delivery"
	} else if strings.Contains(path, "carrier") {
		operation = "connector_attach"
	} else if strings.Contains(path, "/nodes/") || strings.Contains(path, "/trust/") {
		operation = "dependency_health"
	}
	if err := c.heldRequest(path); err != nil {
		return err
	}
	ctx, finish := c.startRequest(ctx, operation, path)
	defer func() { finish(resultErr) }()
	if maximum <= 0 || maximum > connectorprotocol.MaximumSnapshotBytes {
		return ErrControlInvalid
	}
	payload, err := json.Marshal(input)
	if err != nil || len(payload) > maximum {
		return ErrControlInvalid
	}
	httpClient := c.client
	if path == CertificateDistributionRequestPath {
		httpClient = c.onDemand
	} else if path == ingressDecisionsPath {
		httpClient = c.ingress
	} else if path == runtimewire.EdgeTunnelChangesPath {
		httpClient = c.longPoll
	}
	var response *http.Response
	for attempt := 1; ; attempt++ {
		request, buildErr := c.nodeRequest(ctx, path, nodeID, processEpoch, payload)
		if buildErr != nil {
			return buildErr
		}
		response, err = httpClient.Do(request)
		// Every node request but register is a read, an idempotent state report (heartbeat,
		// observations, distribution ack), or deduplicated by the server (usage operation id,
		// on-demand issuance). Register is not resent: replaying it resets this process's
		// readiness on the server.
		if err == nil || path == "/v1/nodes/register" || !resendAfterCut(ctx, attempt, err) {
			break
		}
	}
	if err != nil {
		return &RequestFailure{Path: path, Category: "transport", SupportReference: controlReference(ctx), Err: ErrControlUnavailable, Cause: err}
	}
	defer response.Body.Close()
	maintenanceOn := false
	if nodeStatePath(path) {
		c.credentialRefused.Store(response.StatusCode == http.StatusUnauthorized)
		if maintenanceOn, err = c.answered(response); err != nil {
			return &RequestFailure{Path: path, Category: "transport", SupportReference: controlReference(ctx), Err: ErrControlUnavailable, Cause: err}
		}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		failure := responseFailure(ctx, path, response, int64(maximum))
		switch {
		case maintenanceOn:
			failure.Cause = ErrMaintenance
		case nodeStatePath(path) && response.StatusCode == http.StatusUnauthorized:
			failure.Cause = ErrCredentialRefused
		case response.StatusCode == http.StatusUpgradeRequired:
			failure.Err = ErrUpdateRequired
		case path == "/v1/nodes/heartbeat" && response.StatusCode == http.StatusConflict:
			failure.Err = ErrNodeObservationStale
		case path == "/v1/nodes/register" && response.StatusCode == http.StatusConflict:
			failure.Err = ErrNodeRefused
		case path == CertificateDistributionRequestPath && response.StatusCode == http.StatusConflict:
			failure.Err = ErrCertificateNotIssuedYet
		case path == InspectorAccessPath && response.StatusCode == http.StatusForbidden:
			failure.Err = ErrInspectorAccessDenied
		}
		return failure
	}
	if output == nil || response.StatusCode == http.StatusNoContent {
		_, err = io.Copy(io.Discard, io.LimitReader(response.Body, int64(maximum)+1))
		return err
	}
	limited := io.LimitReader(response.Body, int64(maximum)+1)
	data, err := io.ReadAll(limited)
	defer clearControlBytes(data)
	if err != nil {
		return &RequestFailure{Path: path, Category: "transport", SupportReference: controlReference(ctx), Err: ErrControlUnavailable, Cause: err}
	}
	if len(data) > maximum {
		return ErrControlUnavailable
	}
	if err := strictjson.DecodeResponse(data, output, 64); err != nil {
		return &RequestFailure{Path: path, Status: response.StatusCode, Category: "response_invalid", SupportReference: controlReference(ctx), Err: ErrControlUnavailable, Cause: err}
	}
	return nil
}

// answered tells the maintenance state what the server answered. Only a 503 is read for it; its body stays readable.
func (c *HTTPClient) answered(response *http.Response) (maintenanceOn bool, err error) {
	var body []byte
	if response.StatusCode == http.StatusServiceUnavailable {
		if body, err = io.ReadAll(io.LimitReader(response.Body, 16<<10)); err != nil {
			return false, err
		}
		_ = response.Body.Close()
		response.Body = io.NopCloser(bytes.NewReader(body))
	}
	c.maintenance.Answered(response.StatusCode, body)
	return c.maintenance.On() && response.StatusCode == http.StatusServiceUnavailable, nil
}

// AwaitServer returns at once unless the server is in maintenance, or was when it last answered; it then asks every interval
// until a server answers normally. The edge serves the maintenance page meanwhile.
func (c *HTTPClient) AwaitServer(ctx context.Context, interval time.Duration) error {
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base.ResolveReference(&url.URL{Path: "/v1/trust/jwks"}).String(), nil)
		if err != nil {
			return ErrControlInvalid
		}
		request.Header.Set("Authorization", "Bearer "+c.credential)
		if response, requestErr := c.client.Do(request); requestErr == nil {
			_, _ = c.answered(response)
			_ = response.Body.Close()
		}
		if !c.maintenance.On() {
			return nil // also when nobody answers: the start then fails on its own first request, as in any outage
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

// nodeRequest builds one attempt of a node request. A distribution request is signed per attempt,
// so a resend carries a fresh single-use nonce, never the one the server may already have seen.
func (c *HTTPClient) nodeRequest(ctx context.Context, path, nodeID, processEpoch string, payload []byte) (*http.Request, error) {
	endpoint := c.base.ResolveReference(&url.URL{Path: path})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(payload))
	if err != nil {
		return nil, documentFailure{sentinel: ErrControlInvalid, cause: err}
	}
	request.Header.Set("Authorization", "Bearer "+c.credential)
	c.applyTraceHeaders(ctx, request.Header)
	if nodeID != "" {
		request.Header.Set("X-Paperboat-Edge-Node-ID", nodeID)
	}
	if processEpoch != "" {
		request.Header.Set("X-Paperboat-Edge-Process-Epoch", processEpoch)
	}
	distribution := path == CertificateDistributionPullPath || path == CertificateDistributionAckPath || path == CertificateDistributionRequestPath
	if nodeID != "" && distribution {
		signer := c.distributionRequestSigner()
		if signer == nil {
			return nil, ErrControlInvalid
		}
		proof, err := signer.SignDistributionRequest(ctx, http.MethodPost, path, payload)
		if err != nil {
			return nil, err
		}
		headers, err := distributionProofHeaders(proof)
		if err != nil {
			return nil, err
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	return request, nil
}

// controlAttempts bounds the sends of one control request whose connection a server rollout cut.
const controlAttempts = 3

// resendAfterCut reports whether an idempotent control request is sent again after attempt failed,
// and waits out the backoff first. Only a connection closed before any answer is resent: a Caddy
// reload closes its kept-alive client connections, and net/http resends a request written onto one
// only when it is replayable (transport.go shouldRetryRequest), never a signed distribution request,
// and never on a fresh connection. The backoff lets the client drop the old proxy's closed
// connections, so the resend dials the new one. Timeouts are not resent. Prior art: tailscale
// control/controlclient/auto.go rebuilds each control request after util/backoff instead of
// treating one cut as an outage.
func resendAfterCut(ctx context.Context, attempt int, err error) bool {
	if attempt >= controlAttempts || !(errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)) {
		return false
	}
	timer := time.NewTimer(time.Duration(attempt) * 100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

type controlTraceKey struct{}
type controlCorrelation struct{ trace, reference string }

func controlReference(ctx context.Context) string {
	correlation, _ := ctx.Value(controlTraceKey{}).(controlCorrelation)
	return correlation.reference
}

func clearControlBytes(value []byte) {
	for index := range value {
		value[index] = 0
	}
}

// startRequest keeps the attempt callback and trace under the HTTP owner. The
// final runtime owner decides whether a failed attempt ends the service. call names the exact request (its fixed API
// path), so one call's failures are told apart from another's successes under the same operation.
func (c *HTTPClient) startRequest(ctx context.Context, operation, call string) (context.Context, func(error)) {
	finish := func(string, string) {}
	if c.controlTrace != nil {
		trace, reference, end := c.controlTrace(ctx, operation)
		finish = end
		ctx = context.WithValue(ctx, controlTraceKey{}, controlCorrelation{trace: trace, reference: reference})
	}
	return ctx, func(err error) {
		outcome, code := "success", "ok"
		if err == nil && c.controlRecovered != nil {
			c.controlRecovered(call)
		}
		if err != nil {
			outcome, code = "failed", "unavailable"
			var status interface{ DiagnosticStatus() int }
			if errors.Is(err, context.Canceled) {
				outcome, code = "canceled", "shutdown"
			} else if errors.Is(err, ErrControlInvalid) || errors.Is(err, ErrNodeObservationStale) || errors.As(err, &status) && status.DiagnosticStatus() >= 400 && status.DiagnosticStatus() < 500 {
				outcome, code = "rejected", "invalid"
			}
			if expectedAnswer(err) {
				if outcome == "failed" {
					outcome, code = "rejected", "invalid"
				}
			} else if c.controlFailure != nil && !c.silent.Load() {
				reference := controlReference(ctx)
				var answered *RequestFailure
				if errors.As(err, &answered) && answered.SupportReference != "" {
					reference = answered.SupportReference // the server's own, when it answered under another
				}
				c.controlFailure(ctx, call, reference, err)
				code = "control_request_failed"
			}
		}
		finish(outcome, code)
	}
}

func (c *HTTPClient) applyTraceHeaders(ctx context.Context, headers http.Header) {
	correlation, _ := ctx.Value(controlTraceKey{}).(controlCorrelation)
	if correlation.trace != "" {
		headers.Set("sentry-trace", correlation.trace)
	}
	if correlation.reference != "" {
		headers.Set("Support-Reference", correlation.reference)
	}
}
