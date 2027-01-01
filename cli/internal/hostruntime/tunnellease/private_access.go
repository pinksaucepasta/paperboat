package tunnellease

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	lifetime "github.com/pinksaucepasta/paperboat/shared/admission"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machinecontrol"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatetunnelproxy"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"golang.org/x/net/idna"
)

func newAttachmentTraceID(noun string) (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return noun + "_" + id.String(), nil
}

const (
	privateAccessGrantKind = connectorprotocol.PrivateAccessGrantKind
	privateAccessGrantPath = "/v1/edge/private-access/grants"
	privateAccessMaxBody   = 64 << 10
	privateAccessGrantTTL  = 2 * time.Minute
)

var ErrPrivateAccessInvalid = errors.New("invalid private tunnel access configuration")

type privateAccessGrantIssue = connectorprotocol.PrivateAccessGrantIssue

type privateAccessGrantResponse = connectorprotocol.PrivateAccessGrantResponse

type privateAccessGrantClient struct {
	endpoint *url.URL
	auth     privateAccessMachineAuth
	client   *http.Client
	now      func() time.Time
}

type privateAccessMachineAuth interface {
	Token(context.Context) (string, error)
	Proof(context.Context, string, string, string, []byte) ([]byte, error)
}

func newPrivateAccessGrantClient(controlURL string, auth privateAccessMachineAuth, transport http.RoundTripper) (*privateAccessGrantClient, error) {
	endpoint, err := url.Parse(strings.TrimSpace(controlURL))
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" || auth == nil {
		return nil, ErrPrivateAccessInvalid
	}
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + privateAccessGrantPath
	if transport == nil {
		transport = httptransport.Default()
	}
	return &privateAccessGrantClient{
		endpoint: endpoint, auth: auth, now: func() time.Time { return serverclock.Now().UTC() },
		client: &http.Client{Transport: errorreport.TransportOperation(transport, endpoint.String(), "private_authorization"), Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return ErrPrivateAccessInvalid }},
	}, nil
}

func (c *privateAccessGrantClient) issue(ctx context.Context, request privateAccessGrantIssue) (privateAccessGrantResponse, error) {
	if c == nil || ctx == nil {
		return privateAccessGrantResponse{}, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	body, err := json.Marshal(request)
	if err != nil {
		return privateAccessGrantResponse{}, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	token, err := c.auth.Token(ctx)
	if err != nil {
		if errors.Is(err, machinecontrol.ErrInvalid) || errors.Is(err, ErrPrivateAccessInvalid) {
			return privateAccessGrantResponse{}, privatetunnelproxy.ErrAccessAuthentication
		}
		return privateAccessGrantResponse{}, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	proof, err := c.auth.Proof(ctx, request.IdempotencyKey, http.MethodPost, c.endpoint.Path, body)
	if err != nil {
		if errors.Is(err, machinecontrol.ErrInvalid) || errors.Is(err, ErrPrivateAccessInvalid) {
			return privateAccessGrantResponse{}, privatetunnelproxy.ErrAccessAuthentication
		}
		return privateAccessGrantResponse{}, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return privateAccessGrantResponse{}, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	httpRequest.Header.Set("Authorization", "Bearer "+token)
	httpRequest.Header.Set("X-Paperboat-Machine-Identity", token)
	httpRequest.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "application/json")
	response, err := c.client.Do(httpRequest)
	if err != nil {
		return privateAccessGrantResponse{}, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.CopyN(io.Discard, response.Body, privateAccessMaxBody)
		switch response.StatusCode {
		case http.StatusUnauthorized:
			return privateAccessGrantResponse{}, privatetunnelproxy.ErrAccessAuthentication
		case http.StatusForbidden:
			return privateAccessGrantResponse{}, privatetunnelproxy.ErrAccessForbidden
		default:
			return privateAccessGrantResponse{}, privatetunnelproxy.ErrAccessTemporarilyUnavailable
		}
	}
	if response.Header.Get("Content-Type") != "application/json" {
		return privateAccessGrantResponse{}, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, privateAccessMaxBody+1))
	if readErr != nil || len(raw) == 0 || len(raw) > privateAccessMaxBody {
		return privateAccessGrantResponse{}, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var result privateAccessGrantResponse
	if decoder.Decode(&result) != nil || decoder.Decode(&struct{}{}) != io.EOF || result.Schema != connectorprotocol.PrivateAccessSchema || result.Kind != privateAccessGrantKind || result.Request.Validate(c.now()) != nil || result.Grant == "" || result.ExpiresAt != result.Request.ExpiresAt || result.RequestID != request.RequestID || result.CorrelationID != request.CorrelationID {
		return privateAccessGrantResponse{}, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	return result, nil
}

type privateAccessRoute struct {
	accessor  *accessorAdmission
	otherEdge *accessorAdmission // accessor's route on the other edge of the pair, tried when accessor's edge fails
	matchType string
}

// PrivateAccessSource is the stable hostd-owned PAC and CONNECT source. It
// publishes only currently attached private names and reauthorizes every
// opened stream with the renewable machine credential.
type PrivateAccessSource struct {
	revoked chan struct{}

	grants    *privateAccessGrantClient
	discovery *accessorDiscoveryClient
	sessions  *MachineAttachmentSessionSource
	now       func() time.Time

	mu     sync.RWMutex
	closed bool
	routes map[string]privateAccessRoute
}

func (s *PrivateAccessSource) configureAccessor(discovery *accessorDiscoveryClient, sessions *MachineAttachmentSessionSource) error {
	if s == nil || discovery == nil || sessions == nil {
		return ErrPrivateAccessInvalid
	}
	s.discovery = discovery
	s.sessions = sessions
	return nil
}

func newPrivateAccessSource(grants *privateAccessGrantClient) (*PrivateAccessSource, error) {
	if grants == nil {
		return nil, ErrPrivateAccessInvalid
	}
	return &PrivateAccessSource{
		grants: grants, now: func() time.Time { return serverclock.Now().UTC() },
		routes: make(map[string]privateAccessRoute),
	}, nil
}

func (s *PrivateAccessSource) Snapshot(ctx context.Context) ([]privatetunnelproxy.AccessRoute, error) {
	if s == nil {
		return nil, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	if s.discovery != nil {
		admissions, err := s.discovery.snapshot(ctx)
		if err != nil {
			return nil, err
		}
		next := make(map[string]privateAccessRoute, len(admissions))
		for _, a := range admissions {
			if a.Protocol != "http" || !a.ExpiresAt.After(s.now()) { // a held list outlives a tunnel that ends meanwhile
				continue
			}
			rawHost := a.Hostname
			matchType := privatetunnelproxy.AccessMatchExact
			if strings.HasPrefix(rawHost, "*.") {
				matchType = privatetunnelproxy.AccessMatchOneLabelWildcard
				rawHost = strings.TrimPrefix(rawHost, "*.")
			}
			host, err := privateAccessEndpointHost("https://" + rawHost)
			if err != nil {
				return nil, privatetunnelproxy.ErrAccessTemporarilyUnavailable
			}
			copy := a
			key := host
			if matchType == privatetunnelproxy.AccessMatchOneLabelWildcard {
				key = "*." + host
			}
			if existing, exists := next[key]; exists {
				if existing.accessor.RouteID == a.RouteID {
					existing.otherEdge = &copy // the same route through the other edge of the pair
					next[key] = existing
					continue
				}
				return nil, privatetunnelproxy.ErrAccessTemporarilyUnavailable
			}
			next[key] = privateAccessRoute{accessor: &copy, matchType: matchType}
		}
		s.mu.Lock()
		if !s.closed {
			s.routes = next
		}
		s.mu.Unlock()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return nil, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	routes := make([]privatetunnelproxy.AccessRoute, 0, len(s.routes))
	for host, entry := range s.routes {
		routes = append(routes, privatetunnelproxy.AccessRoute{MatchType: entry.matchType, Hostname: strings.TrimPrefix(host, "*.")})
	}
	return routes, nil
}

// OpenPrivateTCP opens one freshly authorized private_access_tcp stream for
// the exact server-discovered durable route. The route ID is safe metadata;
// no origin address or reusable credential crosses this seam.
func (s *PrivateAccessSource) OpenPrivateTCP(ctx context.Context, routeID string) (io.ReadWriteCloser, error) {
	if s == nil || ctx == nil || routeID == "" || s.discovery == nil || s.sessions == nil {
		return nil, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if closed {
		return nil, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	admissions, err := s.discovery.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return eitherEdge(ctx, privateTCPAdmissions(admissions, routeID, s.now()), func(a accessorAdmission) (io.ReadWriteCloser, error) {
		return s.openAccessorProtocol(ctx, "", a, "tcp")
	})
}

// privateTCPAdmissions is the route's live admission on each edge of the account's pair, in the server's order.
func privateTCPAdmissions(admissions []accessorAdmission, routeID string, now time.Time) []accessorAdmission {
	var edges []accessorAdmission
	for _, a := range admissions {
		if a.RouteID == routeID && a.ResourceKind == "tunnel" && a.Protocol == "private_tcp" && a.ExpiresAt.After(now) {
			edges = append(edges, a)
		}
	}
	return edges
}

// eitherEdge opens the route through the first edge that takes it: an edge that is down, restarting or refusing
// leaves the other edge of the pair, as a browser reaches a public temporary tunnel through either edge's address.
func eitherEdge(ctx context.Context, edges []accessorAdmission, open func(accessorAdmission) (io.ReadWriteCloser, error)) (io.ReadWriteCloser, error) {
	err := error(privatetunnelproxy.ErrAccessForbidden)
	for _, a := range edges {
		var stream io.ReadWriteCloser
		if stream, err = open(a); err == nil || ctx.Err() != nil {
			return stream, err
		}
	}
	return nil, err
}

func (s *PrivateAccessSource) Open(ctx context.Context, host string) (io.ReadWriteCloser, error) {
	if s == nil || ctx == nil {
		return nil, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	normalized, err := privateAccessEndpointHost("https://" + host)
	if err != nil {
		return nil, privatetunnelproxy.ErrAccessForbidden
	}
	s.mu.RLock()
	entry, ok := s.routes[normalized]
	if !ok {
		for key, candidate := range s.routes {
			if candidate.matchType == privatetunnelproxy.AccessMatchOneLabelWildcard && oneLabelPrivateMatch(normalized, strings.TrimPrefix(key, "*.")) {
				entry, ok = candidate, true
				break
			}
		}
	}
	closed := s.closed
	s.mu.RUnlock()
	if closed {
		return nil, privatetunnelproxy.ErrAccessTemporarilyUnavailable
	}
	if !ok {
		return nil, privatetunnelproxy.ErrAccessForbidden
	}
	edges := []accessorAdmission{*entry.accessor}
	if entry.otherEdge != nil {
		edges = append(edges, *entry.otherEdge)
	}
	return eitherEdge(ctx, edges, func(a accessorAdmission) (io.ReadWriteCloser, error) { return s.openAccessor(ctx, normalized, a) })
}

func oneLabelPrivateMatch(host, suffix string) bool {
	prefix, ok := strings.CutSuffix(host, "."+suffix)
	return ok && prefix != "" && !strings.Contains(prefix, ".")
}

func (s *PrivateAccessSource) openAccessor(ctx context.Context, host string, a accessorAdmission) (io.ReadWriteCloser, error) {
	admissionHost := a.Hostname
	hostMatches := admissionHost == host
	if strings.HasPrefix(admissionHost, "*.") {
		hostMatches = oneLabelPrivateMatch(host, strings.TrimPrefix(admissionHost, "*."))
	}
	if s.sessions == nil || a.Protocol != "http" || !hostMatches || !a.ExpiresAt.After(s.now()) {
		return nil, privatetunnelproxy.ErrAccessForbidden
	}
	return s.openAccessorProtocol(ctx, host, a, "http")
}

func (s *PrivateAccessSource) openAccessorProtocol(ctx context.Context, host string, a accessorAdmission, protocol string) (io.ReadWriteCloser, error) {
	if protocol != "http" && protocol != "tcp" || a.Protocol != map[string]string{"http": "http", "tcp": "private_tcp"}[protocol] {
		return nil, privateAccessStageFailure(ctx, "admission", privatetunnelproxy.ErrAccessForbidden, 0)
	}
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if closed {
		return nil, privateAccessStageFailure(ctx, "closed", nil, 0)
	}
	session, err := s.sessions.AcquirePrivateAccessCarrier(ctx, AccessorCarrierAdmission{AccountID: a.AccountID, MachineID: a.MachineID, AccessorPublicKey: a.AccessorPublicKey, AccessorThumbprint: a.AccessorThumbprint, TunnelID: a.TunnelID, CarrierConnectorID: a.CarrierConnectorID, CarrierSessionID: a.CarrierSessionID, ProcessGeneration: a.ProcessGeneration, ConfigGeneration: a.ConfigGeneration, EdgeNodeID: a.EdgeNodeID, EdgeProcessEpoch: a.EdgeProcessEpoch, EdgeCarrierServerSPKISHA256: a.EdgeCarrierServerSPKISHA256, EdgeCarrierServerCertificateChainPEM: a.EdgeCarrierServerCertificateChainPEM, EdgeEndpoints: a.EdgeEndpoints, EdgeAddress: a.EdgeAddress, ExpiresAt: a.ExpiresAt})
	if err != nil {
		return nil, privateAccessStageFailure(ctx, "carrier_acquire", err, 0)
	}
	id, err := newPrivateAccessIdentifier()
	if err != nil {
		_ = session.Release(context.WithoutCancel(ctx))
		return nil, privateAccessStageFailure(ctx, "identifier", err, 0)
	}
	requestID, err := newAttachmentTraceID("request")
	if err != nil {
		_ = session.Release(context.WithoutCancel(ctx))
		return nil, privateAccessStageFailure(ctx, "request_trace", err, 0)
	}
	correlationID, err := newAttachmentTraceID("correlation")
	if err != nil {
		_ = session.Release(context.WithoutCancel(ctx))
		return nil, privateAccessStageFailure(ctx, "correlation_trace", err, 0)
	}
	expires := s.now().Add(privateAccessGrantTTL)
	if a.ExpiresAt.Before(expires) {
		expires = a.ExpiresAt
	}
	expires = expires.UTC().Truncate(time.Second)
	audience, method, path, kind := "paperboat-tunnel-http", http.MethodConnect, "/", connectorprotocol.PrivateAccessHTTP
	if protocol == "tcp" {
		audience, method, path, kind = "paperboat-tunnel-tcp", "", "", connectorprotocol.PrivateAccessTCP
	}
	issue := privateAccessGrantIssue{ResourceKind: a.ResourceKind, ResourceID: a.ResourceID, RouteID: a.RouteID, Audience: audience, ExpiresAt: expires, Nonce: "nonce_" + id, ConnectorID: a.ConnectorID, CarrierSessionID: a.CarrierSessionID, RouteGeneration: a.RouteGeneration, ProcessGeneration: a.ProcessGeneration, ConfigGeneration: a.ConfigGeneration, SessionGeneration: a.SessionGeneration, AssignmentGeneration: a.AssignmentGeneration, EdgeNodeID: a.EdgeNodeID, EdgeProcessEpoch: a.EdgeProcessEpoch, Protocol: protocol, Method: method, Host: host, Path: path, IdempotencyKey: "access_" + id, RequestID: requestID, CorrelationID: correlationID}
	grant, err := s.grants.issue(ctx, issue)
	if err != nil {
		_ = session.Release(context.WithoutCancel(ctx))
		return nil, privateAccessStageFailure(ctx, "grant_issue", err, 0)
	}
	if !privateAccessRequestMatchesIssue(grant.Request, issue) || grant.Request.AccountID != a.AccountID || grant.Request.MachineID != a.MachineID {
		_ = session.Release(context.WithoutCancel(ctx))
		return nil, privateAccessStageFailure(ctx, "grant_binding", nil, 0)
	}
	stream, err := session.Active.OpenStream(ctx, connector.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: session.Identity.AccountID, TunnelID: session.Identity.TunnelID, ConnectorID: session.Identity.ConnectorID, SessionID: session.Identity.SessionID, ProcessGeneration: session.Identity.ProcessGeneration, Generation: session.Identity.Generation, RouteID: a.RouteID, RequestID: issue.RequestID, Kind: kind})
	if err != nil {
		_ = session.Release(context.WithoutCancel(ctx))
		return nil, privateAccessStageFailure(ctx, "stream_open", err, 0)
	}
	if err = connectorprotocol.WritePrivateAccessOpen(stream, connectorprotocol.PrivateAccessOpen{Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessKind, Grant: grant.Grant, Request: grant.Request}); err != nil {
		_ = stream.Close()
		_ = session.Release(context.WithoutCancel(ctx))
		return nil, privateAccessStageFailure(ctx, "stream_write", err, 0)
	}
	result, err := connectorprotocol.ReadPrivateAccessResult(stream, s.now())
	if err != nil || result.Status != http.StatusOK || result.ExpiresAt.After(grant.Request.ExpiresAt) {
		_ = stream.Close()
		_ = session.Release(context.WithoutCancel(ctx))
		if result.Status == 401 {
			return nil, privateAccessStageFailure(ctx, "stream_result", privatetunnelproxy.ErrAccessAuthentication, result.Status)
		}
		if result.Status == 403 {
			return nil, privateAccessStageFailure(ctx, "stream_result", privatetunnelproxy.ErrAccessForbidden, result.Status)
		}
		return nil, privateAccessStageFailure(ctx, "stream_result", err, result.Status)
	}
	return newPrivateAccessorStream(ctx, stream, s.revocation(), session.Release)
}

type privateAccessorStream struct {
	io.ReadWriteCloser
	once    sync.Once
	release func(context.Context) error
	lease   *lifetime.Lease
	err     error
}

func newPrivateAccessorStream(ctx context.Context, stream io.ReadWriteCloser, revoked <-chan struct{}, release func(context.Context) error) (*privateAccessorStream, error) {
	// The remote acceptance reply already checked credential validity. The
	// opening request's setup context does not own the accepted connection.
	lease, err := lifetime.Admit(context.WithoutCancel(ctx), time.Time{}, revoked)
	s := &privateAccessorStream{ReadWriteCloser: stream, release: release, lease: lease}
	if err != nil {
		return nil, errors.Join(err, s.Close())
	}
	lease.Bind(s)
	return s, nil
}
func (s *privateAccessorStream) Close() error {
	s.once.Do(func() {
		if s.lease != nil {
			s.lease.Close()
		}
		s.err = s.ReadWriteCloser.Close()
		if s.release != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s.err = errors.Join(s.err, s.release(ctx))
		}
	})
	return s.err
}
func (s *PrivateAccessSource) revocation() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revoked == nil {
		s.revoked = make(chan struct{})
		if s.closed {
			close(s.revoked)
		}
	}
	return s.revoked
}

func (s *PrivateAccessSource) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if !s.closed && s.revoked != nil {
		close(s.revoked)
	}
	s.closed = true
	s.routes = make(map[string]privateAccessRoute)
	s.mu.Unlock()
}

func privateAccessEndpointHost(endpoint string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.Port() != "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != "" && parsed.Path != "/" {
		return "", ErrPrivateAccessInvalid
	}
	host := parsed.Hostname()
	if strings.TrimSpace(host) != host || strings.ContainsAny(host, "\r\n\x00 /?#:*") || net.ParseIP(host) != nil {
		return "", ErrPrivateAccessInvalid
	}
	host = strings.TrimSuffix(host, ".")
	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil || ascii == "" || len(ascii) > 253 || strings.Contains(ascii, "..") {
		return "", ErrPrivateAccessInvalid
	}
	for _, label := range strings.Split(ascii, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", ErrPrivateAccessInvalid
		}
	}
	return strings.ToLower(ascii), nil
}

func newPrivateAccessIdentifier() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func privateAccessRequestMatchesIssue(got connectorprotocol.PrivateAccessRequest, want privateAccessGrantIssue) bool {
	return got.ResourceKind == want.ResourceKind && got.ResourceID == want.ResourceID && got.RouteID == want.RouteID && got.Audience == want.Audience && got.ExpiresAt.Equal(want.ExpiresAt) && got.Nonce == want.Nonce && got.ConnectorID == want.ConnectorID && got.CarrierSessionID == want.CarrierSessionID && got.RouteGeneration == want.RouteGeneration && got.ProcessGeneration == want.ProcessGeneration && got.ConfigGeneration == want.ConfigGeneration && got.SessionGeneration == want.SessionGeneration && got.AssignmentGeneration == want.AssignmentGeneration && got.EdgeNodeID == want.EdgeNodeID && got.EdgeProcessEpoch == want.EdgeProcessEpoch && got.Protocol == want.Protocol && got.Method == want.Method && got.Host == want.Host && got.Path == want.Path && got.IdempotencyKey == want.IdempotencyKey && got.RequestID == want.RequestID && got.CorrelationID == want.CorrelationID
}

var _ privatetunnelproxy.AccessSource = (*PrivateAccessSource)(nil)

// Emit only bounded diagnostic categories, never credentials, origin addresses,
// payloads or raw transport errors.
func privateAccessStageFailure(ctx context.Context, stage string, err error, status int) error {
	result := privatetunnelproxy.ErrAccessTemporarilyUnavailable
	switch {
	case errors.Is(err, privatetunnelproxy.ErrAccessAuthentication):
		result = privatetunnelproxy.ErrAccessAuthentication
	case errors.Is(err, privatetunnelproxy.ErrAccessForbidden):
		result = privatetunnelproxy.ErrAccessForbidden
	}
	diagnosticErr := err
	if status >= 400 && status <= 599 {
		statusFailure := errorreport.HTTPStatusFailure(&http.Response{StatusCode: status})
		switch {
		case err == nil, err == privatetunnelproxy.ErrAccessAuthentication, err == privatetunnelproxy.ErrAccessForbidden:
			diagnosticErr = statusFailure
		case status < 500:
			diagnosticErr = errors.Join(statusFailure, err)
		}
	}
	if diagnosticErr == nil && stage == "grant_binding" {
		diagnosticErr = ErrMachineAttachmentSessionInvalid
	}
	if diagnosticErr != nil {
		if status == 0 && (err == privatetunnelproxy.ErrAccessAuthentication || err == privatetunnelproxy.ErrAccessForbidden) {
			errorreport.Current().Observe(ctx, "paperboat-daemon", "tunnel_attachment", "rejected", 0)
		} else {
			logAttachmentFailure(ctx, stage, diagnosticErr)
		}
	}
	return result
}
