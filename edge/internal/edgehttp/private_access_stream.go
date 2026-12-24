package edgehttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	yamux "github.com/libp2p/go-yamux/v5"
	runtimeadmission "github.com/pinksaucepasta/paperboat/shared/admission"
	"github.com/pinksaucepasta/paperboat/shared/safego"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/maintenance"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

var ErrPrivateAccessStreamInvalid = errors.New("invalid private access stream bridge")

type PrivateAccessTarget interface {
	OpenPrivateAccessTarget(context.Context, connectorprotocol.PrivateAccessRequest) (io.ReadWriteCloser, error)
}

type privateAccessTargetWithLifetime interface {
	OpenPrivateAccessTargetWithLifetime(context.Context, context.Context, connectorprotocol.PrivateAccessRequest) (io.ReadWriteCloser, error)
}

func (f PrivateAccessTargetFunc) OpenPrivateAccessTarget(ctx context.Context, request connectorprotocol.PrivateAccessRequest) (io.ReadWriteCloser, error) {
	if f == nil {
		return nil, ErrPrivateAccessStreamInvalid
	}
	return f(ctx, request)
}

// defaultPrivateAccessStreams is how many private streams one accessor carrier holds open at once: a bound per client (one
// carrier), not on the node (Tailscale's derper bounds each client's queue and leaves the node unbounded).
const defaultPrivateAccessStreams = 256

type PrivateAccessStreamBridgeConfig struct {
	OnFailure        func(context.Context, string, error)
	Authorizer       control.PrivateAccessGrantAuthorizer
	Target           PrivateAccessTarget
	MaximumStreams   int
	AuthorizeTimeout time.Duration
	OpenTimeout      time.Duration
	// IdleTimeout closes a private TCP stream after this long without data in either direction;
	// zero means no limit (F21-37).
	IdleTimeout time.Duration
	Clock       func() time.Time
	// Maintenance ends every stream when it goes on.
	Maintenance *maintenance.State
	// Changes tells open streams that access to their route changed.
	Changes *AccessChanges
}

type PrivateAccessStreamBridge struct {
	onFailure        func(context.Context, string, error)
	authorizer       control.PrivateAccessGrantAuthorizer
	target           PrivateAccessTarget
	maximum          int
	authorizeTimeout time.Duration
	openTimeout      time.Duration
	idleTimeout      time.Duration
	clock            func() time.Time
	maintenance      *maintenance.State
	changes          *AccessChanges
}

func NewPrivateAccessStreamBridge(config PrivateAccessStreamBridgeConfig) (*PrivateAccessStreamBridge, error) {
	if config.Authorizer == nil || config.Target == nil {
		return nil, ErrPrivateAccessStreamInvalid
	}
	if config.MaximumStreams == 0 {
		config.MaximumStreams = defaultPrivateAccessStreams
	}
	if config.AuthorizeTimeout == 0 {
		config.AuthorizeTimeout = 10 * time.Second
	}
	if config.OpenTimeout == 0 {
		config.OpenTimeout = 10 * time.Second
	}
	if config.MaximumStreams < 1 || config.AuthorizeTimeout <= 0 || config.AuthorizeTimeout > time.Minute || config.OpenTimeout <= 0 || config.OpenTimeout > time.Minute {
		return nil, ErrPrivateAccessStreamInvalid
	}
	if config.Clock == nil {
		config.Clock = func() time.Time { return time.Now().UTC() }
	}
	return &PrivateAccessStreamBridge{onFailure: config.OnFailure, authorizer: config.Authorizer, target: config.Target, maximum: config.MaximumStreams, authorizeTimeout: config.AuthorizeTimeout, openTimeout: config.OpenTimeout, idleTimeout: config.IdleTimeout, clock: config.Clock, maintenance: config.Maintenance, changes: config.Changes}, nil
}

func (b *PrivateAccessStreamBridge) Serve(ctx context.Context, server *datacarrier.Server) error {
	if b == nil || ctx == nil || server == nil {
		return ErrPrivateAccessStreamInvalid
	}
	ctx, cancel := context.WithCancel(ctx)
	permits := make(chan struct{}, b.maximum)
	var streams sync.WaitGroup
	defer func() { cancel(); streams.Wait() }()
	for {
		select {
		case permits <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		case <-server.Done():
			return nil
		}
		stream, metadata, err := server.AcceptAccessStream(ctx)
		if err != nil {
			<-permits
			if requestCanceled(ctx, err) {
				return errors.Join(ctx.Err(), err)
			}
			select {
			case <-server.Done():
				if requestErrorLeaves(err, func(leaf error) bool { return leaf == datacarrier.ErrCarrierClosed || leaf == net.ErrClosed }, true) {
					return nil
				}
				return err
			default:
				return err
			}
		}
		streams.Add(1)
		identity := server.Identity()
		go func() {
			defer safego.Report()
			defer streams.Done()
			defer func() { <-permits }()
			b.serveStream(ctx, stream, metadata, identity)
		}()
	}
}

func (b *PrivateAccessStreamBridge) serveStream(parent context.Context, stream *datacarrier.Stream, metadata connectorprotocol.StreamOpen, identity datacarrier.Identity) (result error) {
	if stream == nil {
		return ErrPrivateAccessStreamInvalid
	}
	parent, cancelParent := b.maintenance.Serving(parent)
	defer cancelParent()
	closeDone := make(chan struct{})
	stopClose := context.AfterFunc(parent, func() { defer close(closeDone); _ = stream.Close() })
	defer func() {
		if !stopClose() {
			<-closeDone
		}
	}()
	phase := "private_stream_open"
	observeCtx := parent
	streamClosed := false
	defer func() {
		if !streamClosed {
			if closeErr := stream.Close(); closeErr != nil {
				result = errors.Join(result, closeErr)
			}
		}
		b.observe(observeCtx, phase, result)
	}()
	now := b.clock().UTC()
	open, err := connectorprotocol.ReadPrivateAccessOpen(stream, now)
	if err != nil || !privateAccessMetadataMatches(metadata, open.Request, identity) {
		slog.Warn("private_access_open_refused", "read_error", err != nil, "route_id", open.Request.RouteID,
			"host_match", identity.HostID == open.Request.MachineID, "tunnel_match", identity.TunnelID == metadata.TunnelID,
			"connector_match", identity.ConnectorID == metadata.ConnectorID, "session_match", identity.SessionID == metadata.SessionID && metadata.SessionID == open.Request.CarrierSessionID,
			"process_generation", fmt.Sprintf("%d/%d/%d", identity.ProcessGeneration, metadata.ProcessGeneration, open.Request.ProcessGeneration),
			"generation", fmt.Sprintf("%d/%d/%d", identity.Generation, metadata.Generation, open.Request.ConfigGeneration),
			"kind", string(metadata.Kind), "request_match", metadata.RouteID == open.Request.RouteID && metadata.RequestID == open.Request.RequestID && metadata.AccountID == open.Request.AccountID)
		writeErr := connectorprotocol.WritePrivateAccessResult(stream, connectorprotocol.PrivateAccessResult{Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessKind, Status: http.StatusUnauthorized})
		return errors.Join(err, writeErr)
	}
	authorizeCtx, cancelAuthorize := context.WithTimeout(parent, b.authorizeTimeout)
	decision, err := b.authorizer.AuthorizePrivateAccessGrant(authorizeCtx, open.Grant, open.Request)
	cancelAuthorize()
	if err != nil {
		phase = "private_stream_authorize"
		writeErr := connectorprotocol.WritePrivateAccessResult(stream, connectorprotocol.PrivateAccessResult{Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessKind, Status: privateAccessErrorStatus(err)})
		if writeErr == nil {
			return err
		}
		return errors.Join(err, writeErr)
	}
	if !decision.Allowed || !decision.ExpiresAt.After(b.clock().UTC()) {
		return connectorprotocol.WritePrivateAccessResult(stream, connectorprotocol.PrivateAccessResult{Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessKind, Status: http.StatusForbidden})
	}
	lease, err := runtimeadmission.Admit(parent, decision.ExpiresAt, nil)
	if err != nil {
		return err
	}
	lifetime := lease.Context()
	cancelLifetime := lease.Close
	lifetime = context.WithValue(lifetime, privateIngressDecisionKey{}, decision.Ingress)
	observeCtx = lifetime
	defer cancelLifetime()
	openCtx, cancelOpen := context.WithTimeout(lifetime, b.openTimeout)
	var target io.ReadWriteCloser
	if lifetimeTarget, ok := b.target.(privateAccessTargetWithLifetime); ok {
		target, err = lifetimeTarget.OpenPrivateAccessTargetWithLifetime(openCtx, lifetime, open.Request)
	} else {
		target, err = b.target.OpenPrivateAccessTarget(openCtx, open.Request)
	}
	cancelOpen()
	phase = "private_stream_target"
	if err != nil || target == nil {
		if err == nil {
			err = ErrPrivateAccessStreamInvalid
		}
		if target != nil {
			err = errors.Join(err, target.Close())
		}
		return errors.Join(err, connectorprotocol.WritePrivateAccessResult(stream, connectorprotocol.PrivateAccessResult{Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessKind, Status: http.StatusServiceUnavailable}))
	}
	targetClosed := false
	defer func() {
		if !targetClosed {
			if closeErr := target.Close(); closeErr != nil {
				result = errors.Join(result, closeErr)
			}
		}
	}()
	phase = "private_stream_result"
	if err := connectorprotocol.WritePrivateAccessResult(stream, connectorprotocol.PrivateAccessResult{Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessKind, Status: http.StatusOK, ExpiresAt: decision.ExpiresAt}); err != nil {
		return err
	}
	stopStream := lease.Bind(stream)
	defer stopStream()
	stopTarget := lease.Bind(target)
	defer stopTarget()
	notices, stopNotices := b.changes.watch(open.Request.RouteID)
	defer stopNotices()
	stopWatch := lease.PollNotified(notices, func(check context.Context) error {
		next, e := b.authorizer.RevalidatePrivateAccessGrant(check, open.Grant, open.Request, decision.DecisionID)
		if errors.Is(e, control.ErrPrivateAccessGrantForbidden) || errors.Is(e, control.ErrPrivateAccessGrantUnauthorized) && (next.Reason == "machine_revoked" || next.Reason == "identity_invalid") {
			return runtimeadmission.ErrRevoked
		}
		if e != nil {
			return e
		}
		prior := decision
		prior.ExpiresAt = next.ExpiresAt
		if prior.Ingress != nil {
			if next.Ingress == nil {
				return runtimeadmission.ErrRevoked
			}
			d := *prior.Ingress
			o := connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: d.Binding.AccountID, TunnelID: d.Binding.TunnelID, ConnectorID: d.ConnectorID, SessionID: d.SessionID, ProcessGeneration: d.ProcessGeneration, Generation: d.ConfigGeneration, RouteID: d.Binding.RouteID, RequestID: open.Request.RequestID, Kind: "http_browser"}
			if d.Revalidate(*next.Ingress, o, d.EdgeNodeID, d.EdgeProcessEpoch, time.Now().UTC()) != nil {
				return runtimeadmission.ErrRevoked
			}
		}
		prior.Ingress, next.Ingress = nil, nil
		if !next.Allowed || prior != next {
			return runtimeadmission.ErrRevoked
		}
		return nil
	})
	defer stopWatch()
	phase = "private_stream_copy"
	copyDone := make(chan error, 2)
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	go func() {
		defer safego.Report()
		_, err := io.Copy(trafficWriter{target, "ingress"}, activityReader{stream, &last})
		copyDone <- err
	}()
	go func() {
		defer safego.Report()
		_, err := io.Copy(trafficWriter{stream, "egress"}, activityReader{target, &last})
		copyDone <- err
	}()
	if b.idleTimeout > 0 && open.Request.Protocol == "tcp" {
		stopIdle := closeWhenIdle(b.idleTimeout, &last, make(chan struct{}), func() {
			_ = target.Close()
			_ = stream.Close()
		})
		defer stopIdle()
	}
	var first error
	completed := 0
	select {
	case first = <-copyDone:
		completed++
	case <-lifetime.Done():
		first = lifetime.Err()
	}
	cancelLifetime()
	closeErr := errors.Join(target.Close(), stream.Close())
	targetClosed = true
	streamClosed = true
	result = errors.Join(first, closeErr)
	for completed < 2 {
		result = errors.Join(result, <-copyDone)
		completed++
	}
	return result
}

func privateAccessMetadataMatches(metadata connectorprotocol.StreamOpen, request connectorprotocol.PrivateAccessRequest, identity datacarrier.Identity) bool {
	wantKind := connectorprotocol.PrivateAccessHTTP
	if request.Protocol == "tcp" {
		wantKind = connectorprotocol.PrivateAccessTCP
	}
	return identity.AccountID == request.AccountID && identity.HostID == request.MachineID && identity.TunnelID == metadata.TunnelID && identity.ConnectorID == metadata.ConnectorID && identity.SessionID == metadata.SessionID && identity.ProcessGeneration == metadata.ProcessGeneration && identity.Generation == metadata.Generation && metadata.Kind == wantKind && metadata.AccountID == request.AccountID && metadata.RouteID == request.RouteID && metadata.SessionID == request.CarrierSessionID && metadata.ProcessGeneration == request.ProcessGeneration && metadata.Generation == request.ConfigGeneration && metadata.RequestID == request.RequestID
}

func privateAccessErrorStatus(err error) int {
	switch {
	case errors.Is(err, control.ErrPrivateAccessGrantUnauthorized):
		return http.StatusUnauthorized
	case errors.Is(err, control.ErrPrivateAccessGrantForbidden):
		return http.StatusForbidden
	default:
		return http.StatusServiceUnavailable
	}
}

type PrivateAccessHTTPTarget struct {
	Address     string
	Dialer      *net.Dialer
	Connections *PrivateAccessConnectionRegistry
}

func (t PrivateAccessHTTPTarget) OpenPrivateAccessTarget(ctx context.Context, request connectorprotocol.PrivateAccessRequest) (io.ReadWriteCloser, error) {
	if ctx == nil || request.Protocol != "http" {
		return nil, ErrPrivateAccessStreamInvalid
	}
	host, port, err := net.SplitHostPort(t.Address)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || !ip.IsLoopback() || port == "" || port == "0" {
		return nil, ErrPrivateAccessStreamInvalid
	}
	dialer := t.Dialer
	if dialer == nil {
		dialer = &net.Dialer{}
	}
	connection, err := dialer.DialContext(ctx, "tcp", t.Address)
	if err != nil {
		return nil, err
	}
	if t.Connections == nil {
		_ = connection.Close()
		return nil, ErrPrivateAccessStreamInvalid
	}
	var token uint64
	if request.ResourceKind == "tunnel" {
		d, ok := ctx.Value(privateIngressDecisionKey{}).(*connectorprotocol.IngressDecision)
		if !ok || d == nil {
			_ = connection.Close()
			return nil, ErrPrivateAccessStreamInvalid
		}
		token, err = t.Connections.RegisterIngress(connection.LocalAddr().String(), request, request.ExpiresAt, *d)
	} else {
		token, err = t.Connections.Register(connection.LocalAddr().String(), request, request.ExpiresAt)
	}
	if err != nil {
		_ = connection.Close()
		return nil, err
	}
	return &registeredPrivateConnection{Conn: connection, registry: t.Connections, address: connection.LocalAddr().String(), token: token}, nil
}

var _ PrivateAccessTarget = PrivateAccessHTTPTarget{}

// PrivateAccessRouteTarget keeps HTTP on the private TLS listener and sends raw
// TCP only to the exact authenticated durable private_tcp carrier route. The HTTP
// matcher never holds private TCP rules, so the exact assignment comes from the
// durable admissions this edge serves.
type PrivateAccessRouteTarget struct {
	HTTP       PrivateAccessTarget
	Admissions interface {
		Snapshot() []datacarrier.DurableAdmission
	}
	Carriers *DataCarrierRouteRegistry
}

func (t PrivateAccessRouteTarget) OpenPrivateAccessTarget(ctx context.Context, request connectorprotocol.PrivateAccessRequest) (io.ReadWriteCloser, error) {
	return t.OpenPrivateAccessTargetWithLifetime(ctx, ctx, request)
}

func (t PrivateAccessRouteTarget) OpenPrivateAccessTargetWithLifetime(openCtx, lifetimeCtx context.Context, request connectorprotocol.PrivateAccessRequest) (io.ReadWriteCloser, error) {
	if request.Protocol == "http" {
		if t.HTTP == nil {
			return nil, ErrPrivateAccessStreamInvalid
		}
		return t.HTTP.OpenPrivateAccessTarget(openCtx, request)
	}
	if request.Protocol != "tcp" || request.ResourceKind != "tunnel" || request.Audience != "paperboat-tunnel-tcp" || t.Admissions == nil || t.Carriers == nil {
		return nil, ErrPrivateAccessStreamInvalid
	}
	matched, err := privateTCPRule(privateTCPAdmissionRules(t.Admissions.Snapshot(), request.RouteID), request)
	if err != nil {
		return nil, err
	}
	return t.Carriers.openExactAssignmentWithTimeout(openCtx, lifetimeCtx, matched, request.RequestID)
}

// privateTCPAdmissionRules turns the active admissions of one route into exact carrier rules. The
// server authorized the grant for a private TCP route, so kind and access mode are that route's.
func privateTCPAdmissionRules(admissions []datacarrier.DurableAdmission, routeID string) []route.RouteRule {
	var rules []route.RouteRule
	for _, a := range admissions {
		if a.RouteID != routeID || a.State != "active" {
			continue
		}
		rules = append(rules, route.RouteRule{ID: a.RouteID, RouteID: a.RouteID, AssignmentID: a.AssignmentID, AssignmentGeneration: a.AssignmentGeneration,
			RouteGeneration: a.RouteGeneration, ConfigContentHash: a.ConfigContentHash, AccountID: a.Identity.AccountID, HostID: a.Identity.HostID,
			TunnelID: a.Identity.TunnelID, ConnectorID: a.Identity.ConnectorID, ConnectorSessionID: a.Identity.SessionID,
			ConnectorProcessGeneration: a.Identity.ProcessGeneration, ConfigGeneration: a.Identity.Generation, Node: a.EdgeNodeID,
			EdgeProcessEpoch: a.EdgeProcessEpoch, Kind: route.TunnelPrivateTCP, Protocol: "private_tcp", AccessMode: "private"})
	}
	return rules
}

func privateTCPRule(rules []route.RouteRule, request connectorprotocol.PrivateAccessRequest) (route.RouteRule, error) {
	var matched *route.RouteRule
	for i := range rules {
		rule := &rules[i]
		if privateTCPRuleMatches(*rule, request) {
			if matched != nil {
				return route.RouteRule{}, ErrPrivateAccessStreamInvalid
			}
			matched = rule
		}
	}
	if matched == nil {
		return route.RouteRule{}, ErrPrivateAccessStreamInvalid
	}
	return *matched, nil
}

// An engine route's TunnelID is its carrier binding (not the tunnel) and it has no lease session
// generation; the route id, carrier session and generations pin it, and the server already bound the
// route to the granted tunnel when it authorized the grant.
func privateTCPRuleMatches(rule route.RouteRule, request connectorprotocol.PrivateAccessRequest) bool {
	return rule.RouteID == request.RouteID && rule.Kind == route.TunnelPrivateTCP && rule.AccountID == request.AccountID && rule.ConnectorID == request.ConnectorID && rule.ConnectorSessionID == request.CarrierSessionID && rule.RouteGeneration == request.RouteGeneration && rule.ConnectorProcessGeneration == request.ProcessGeneration && rule.ConfigGeneration == request.ConfigGeneration && rule.AssignmentGeneration == request.AssignmentGeneration && rule.Node == request.EdgeNodeID && rule.EdgeProcessEpoch == request.EdgeProcessEpoch && rule.AccessMode == "private" && rule.Protocol == "private_tcp"
}

var _ PrivateAccessTarget = PrivateAccessRouteTarget{}

func (b *PrivateAccessStreamBridge) observe(ctx context.Context, phase string, err error) {
	if err == nil || b.onFailure == nil {
		return
	}
	if requestCanceled(ctx, err) || requestErrorLeaves(err, func(leaf error) bool {
		if reset, ok := leaf.(*yamux.StreamError); ok && reset != nil && ctxErr(ctx) == context.Canceled && reset.ErrorCode == 0 {
			return true
		}
		return leaf == io.EOF || leaf == context.Canceled || ctxErr(ctx) == context.Canceled && (leaf == net.ErrClosed || leaf == io.ErrClosedPipe || leaf == datacarrier.ErrCarrierClosed || leaf == yamux.ErrStreamReset || leaf == yamux.ErrStreamClosed || leaf == yamux.ErrSessionShutdown)
	}, true) {
		return
	}
	current := err
	for depth := 0; current != nil && depth < 8; depth++ {
		if attempt, ok := current.(*control.RequestFailure); ok && attempt != nil {
			return
		}
		wrapper, ok := current.(interface{ Unwrap() error })
		if !ok {
			break
		}
		current = wrapper.Unwrap()
	}
	slog.Warn("private_access_stream_failed", "phase", phase, "error", err.Error())
	b.onFailure(ctx, phase, err)
}

type PrivateAccessTargetFunc func(context.Context, connectorprotocol.PrivateAccessRequest) (io.ReadWriteCloser, error)
