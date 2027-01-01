package tunnellease

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
)

// nativePrivateTCPFailure keeps the exact failed stage and original cause while
// presenting the existing safe access error to callers.
type nativePrivateTCPFailure struct {
	stage  string
	public error
	cause  error
}

func (e *nativePrivateTCPFailure) Error() string           { return e.public.Error() }
func (e *nativePrivateTCPFailure) Unwrap() error           { return e.cause }
func (e *nativePrivateTCPFailure) Is(target error) bool    { return target == e.public }
func (e *nativePrivateTCPFailure) DiagnosticStage() string { return e.stage }

// DiagnosticReach is why the machine could not be reached (errorreport.ReachCause), "" when no typed cause applies.
func (e *nativePrivateTCPFailure) DiagnosticReach() string {
	switch {
	case e.public == context.DeadlineExceeded:
		return string(errorreport.ReachTimeout)
	case e.public == ErrPrivateTCPAccessAuthentication || e.public == ErrPrivateTCPAccessForbidden:
		return string(errorreport.ReachGrantRefused)
	}
	var reach interface{ DiagnosticReach() string }
	if errors.As(e.cause, &reach) {
		return reach.DiagnosticReach()
	}
	return ""
}

func nativePrivateTCPFailed(ctx context.Context, stage string, err error) error {
	if ctx.Err() != nil {
		err = errors.Join(ctx.Err(), err)
	}
	public := mapNativePrivateTCPAccessError(err)
	if errors.Is(err, context.Canceled) {
		public = context.Canceled
	} else if errors.Is(err, context.DeadlineExceeded) {
		public = context.DeadlineExceeded
	}
	return &nativePrivateTCPFailure{stage: stage, public: public, cause: err}
}

type NativePrivateGrantIssuer interface {
	IssueNativePrivateGrant(context.Context, api.NativePrivateGrantRequest) (api.NativePrivateGrant, error)
}

type NativePrivateTCPAccessConfig struct {
	Grants NativePrivateGrantIssuer
	// DialSession opens a session to the grant's machine at the installation generation the grant names.
	DialSession func(ctx context.Context, machineID string, generation uint64) (NativePrivateSession, error)
	// DialKnown is DialSession without a new grant, and without the server: an exit node in use goes on with it. nil: it does not.
	DialKnown func(ctx context.Context, machineID string, generation uint64) (NativePrivateSession, error)
	// DialPackets is DialSession for a session that carries UDP packets; nil offers no UDP.
	DialPackets  func(ctx context.Context, machineID string, generation uint64) (NativePrivateSession, error)
	Now          func() time.Time
	MaximumBytes uint64
}

type NativePrivateSession interface {
	OpenAuthorized(context.Context, streamauth.Header, string, string) (net.Conn, error)
	Close() error
}

// NativePrivateTCPAccess is injectable into stable hostd. It owns no network
// engine: Task 20 supplies the one shared native session owner.
type NativePrivateTCPAccess struct {
	config NativePrivateTCPAccessConfig
	exits  exitAccess
}

func NewNativePrivateTCPAccess(config NativePrivateTCPAccessConfig) (*NativePrivateTCPAccess, error) {
	if config.Grants == nil || config.DialSession == nil {
		return nil, ErrPrivateTCPClientInvalid
	}
	if config.Now == nil {
		config.Now = func() time.Time { return serverclock.Now().UTC() }
	}
	if config.MaximumBytes == 0 {
		config.MaximumBytes = 1 << 40
	}
	return &NativePrivateTCPAccess{config: config}, nil
}

// errNativePrivateGrantInstallation refuses a grant that names no machine installation to dial.
var errNativePrivateGrantInstallation = errors.New("the private access grant names no machine installation")

func (a *NativePrivateTCPAccess) openGrant(ctx context.Context, operationID string, grant api.NativePrivateGrant) (net.Conn, error) {
	conn, _, err := a.openStream(ctx, operationID, grant, "private_tcp", a.config.DialSession)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

// openStream opens the grant's stream and waits until its machine has admitted it and reached the target.
func (a *NativePrivateTCPAccess) openStream(ctx context.Context, operationID string, grant api.NativePrivateGrant, consumer string, dial func(context.Context, string, uint64) (NativePrivateSession, error)) (*nativePrivateTCPConnection, string, error) {
	binding, err := grant.Binding()
	if err != nil {
		return nil, "", nativePrivateTCPFailed(ctx, "grant_issue", err)
	}
	streamID := nativePrivateOperationID()
	header, err := streamauth.NewNativePrivate(operationID, consumer, streamID, grant.Credential, grant.ExpiresAt, a.config.MaximumBytes, binding)
	if err != nil {
		return nil, "", nativePrivateTCPFailed(ctx, "grant_issue", err)
	}
	conn, err := a.openHeader(ctx, header, grant, dial)
	return conn, streamID, err
}

// errAccessRefused is the machine's own no to the access, unlike one that cannot be reached or answer now.
var errAccessRefused = errors.New("the machine refused this access")

// refusedUnavailable is the reply byte of a machine that cannot decide now (hostruntime/server privateTCPRefusals).
const refusedUnavailable = 2

// openHeader opens header's stream on the grant's machine and waits for the machine's answer.
func (a *NativePrivateTCPAccess) openHeader(ctx context.Context, header streamauth.Header, grant api.NativePrivateGrant, dial func(context.Context, string, uint64) (NativePrivateSession, error)) (*nativePrivateTCPConnection, error) {
	if grant.Target.InstallationGeneration < 1 {
		return nil, nativePrivateTCPFailed(ctx, "grant_issue", errNativePrivateGrantInstallation)
	}
	if dial == nil {
		return nil, nativePrivateTCPFailed(ctx, "peer_connect", ErrPrivateTCPClientInvalid)
	}
	session, err := dial(ctx, grant.Target.MachineID, uint64(grant.Target.InstallationGeneration))
	if err != nil {
		return nil, nativePrivateTCPFailed(ctx, "peer_connect", err)
	}
	connection, err := session.OpenAuthorized(ctx, header, grant.Target.AccessSessionID, "private_access")
	if err != nil {
		_ = session.Close()
		return nil, nativePrivateTCPFailed(ctx, "stream_open", err)
	}
	stopCancel := context.AfterFunc(ctx, func() { _ = connection.Close(); _ = session.Close() })
	defer stopCancel()
	// A socket deadline runs on the local clock; the grant's expiry is the server's.
	wait := grant.ExpiresAt.Sub(a.config.Now())
	if wait > 10*time.Second {
		wait = 10 * time.Second
	}
	deadline := time.Now().Add(wait)
	if err = connection.SetReadDeadline(deadline); err != nil {
		_ = connection.Close()
		_ = session.Close()
		return nil, nativePrivateTCPFailed(ctx, "target_connect", err)
	}
	var ready [1]byte
	_, err = io.ReadFull(connection, ready[:])
	var refusal *native.AdmissionRefusal
	if errors.As(native.TypedAdmissionRefusal(err), &refusal) && refusal.Code == native.AdmissionDenied {
		err = errors.Join(err, errAccessRefused)
	}
	err = errors.Join(err, connection.SetReadDeadline(time.Time{}))
	if err != nil || ready[0] != 0 {
		_ = connection.Close()
		_ = session.Close()
		if ctx.Err() != nil {
			err = errors.Join(ctx.Err(), err)
		}
		if err == nil {
			err = ErrPrivateTCPClientUnavailable
			if failure, ok := nativeprivate.TargetFailureOf(ready[0]); ok {
				err = errors.Join(err, failure) // the machine was reached; its target was not
			} else if ready[0] != refusedUnavailable {
				err = errors.Join(err, errAccessRefused)
			}
		}
		return nil, nativePrivateTCPFailed(ctx, "target_connect", err)
	}
	if ctx.Err() != nil {
		_ = connection.Close()
		_ = session.Close()
		return nil, nativePrivateTCPFailed(ctx, "target_connect", ctx.Err())
	}
	return &nativePrivateTCPConnection{Conn: connection, session: session}, nil
}

func mapNativePrivateTCPAccessError(err error) error {
	var apiErr *api.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusUnauthorized:
			return ErrPrivateTCPAccessAuthentication
		case http.StatusForbidden, http.StatusNotFound:
			return ErrPrivateTCPAccessForbidden
		}
	}
	return mapPrivateTCPAccessError(err)
}

func (a *NativePrivateTCPAccess) issue(ctx context.Context, request api.NativePrivateGrantRequest) (api.NativePrivateGrant, error) {
	if a == nil || a.config.Grants == nil {
		return api.NativePrivateGrant{}, ErrPrivateTCPClientInvalid
	}
	return a.config.Grants.IssueNativePrivateGrant(ctx, request)
}

func nativePrivateOperationID() string {
	return "operation_" + uuid.NewString()
}

type nativePrivateTCPConnection struct {
	net.Conn
	session  NativePrivateSession
	once     sync.Once
	closeErr error
}

// Path is how the machine is reached (direct, regional_relay), "unknown" when the session cannot say.
func (c *nativePrivateTCPConnection) Path() string {
	if p, ok := c.session.(interface{ Path() string }); ok {
		return p.Path()
	}
	return "unknown"
}

// CloseWrite ends this side's stream and leaves the other side's answer readable, as a TCP half-close does.
func (c *nativePrivateTCPConnection) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Close()
}

func (c *nativePrivateTCPConnection) Close() error {
	c.once.Do(func() { c.closeErr = errors.Join(c.Conn.Close(), c.session.Close()) })
	return c.closeErr
}

// serviceAnnouncementWait and serviceAnnouncementAttempts bound waiting for a just-started service:
// the machine announces a new listener within about 2 s (one tick of its fast scan).
var serviceAnnouncementWait = 2 * time.Second

const serviceAnnouncementAttempts = 8

func serviceNotAnnounced(err error) bool {
	var refused *api.APIError
	return errors.As(err, &refused) && refused.Code == "service_not_announced"
}

// DialMachine obtains a fresh exact-port grant before consulting network reachability.
func (a *NativePrivateTCPAccess) DialMachine(ctx context.Context, machineID string, port int) (net.Conn, error) {
	operation, grant, err := a.machineGrant(ctx, machineID, port, "tcp")
	if err != nil {
		return nil, err
	}
	return a.openGrant(ctx, operation, grant)
}

// BlockedPort asks the server, once, whether an access rule closes a machine's port to this user; nil for every other answer.
func BlockedPort(ctx context.Context, grants NativePrivateGrantIssuer, machineID string, port int) *lanroute.Refusal {
	_, err := grants.IssueNativePrivateGrant(ctx, api.NativePrivateGrantRequest{OperationID: nativePrivateOperationID(), ResourceKind: "machine_service", ResourceID: machineID, RouteID: "tcp:" + strconv.Itoa(port), Protocol: "tcp"})
	return lanroute.PortBlocked(err, port)
}

// BlockedPort is BlockedPort with this access's own grants.
func (a *NativePrivateTCPAccess) BlockedPort(ctx context.Context, machineID string, port int) *lanroute.Refusal {
	return BlockedPort(ctx, a.config.Grants, machineID, port)
}

// machineGrant obtains access to one port of a machine, in one protocol.
func (a *NativePrivateTCPAccess) machineGrant(ctx context.Context, machineID string, port int, protocol string) (string, api.NativePrivateGrant, error) {
	var none api.NativePrivateGrant
	if a == nil || ctx == nil || machineID == "" || port < 1 || port > 65535 {
		return "", none, ErrPrivateTCPClientInvalid
	}
	operation := nativePrivateOperationID()
	route := protocol + ":" + strconv.Itoa(port)
	request := api.NativePrivateGrantRequest{OperationID: operation, ResourceKind: "machine_service", ResourceID: machineID, RouteID: route, Protocol: protocol}
	grant, err := a.issue(ctx, request)
	// A service that just started is allowed but not yet announced by its machine (the first
	// seconds after an origin starts). The server says so with 409 service_not_announced; wait for
	// the announcement instead of failing the connection.
	for attempt := 1; serviceNotAnnounced(err) && attempt < serviceAnnouncementAttempts; attempt++ {
		timer := time.NewTimer(serviceAnnouncementWait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", none, nativePrivateTCPFailed(ctx, "grant_issue", errors.Join(err, ctx.Err()))
		case <-timer.C:
		}
		grant, err = a.issue(ctx, request)
	}
	if err != nil {
		failure := nativePrivateTCPFailed(ctx, "grant_issue", err)
		if due := lanroute.SignInDue(failure); due != nil {
			return "", none, due
		}
		if blocked := lanroute.PortBlocked(failure, port); blocked != nil {
			return "", none, blocked
		}
		return "", none, failure
	}
	raw, err := grant.Binding()
	if err != nil {
		return "", none, nativePrivateTCPFailed(ctx, "grant_issue", err)
	}
	binding, err := nativeprivate.Decode(raw, a.config.Now())
	if err != nil || binding.ResourceKind != "machine_service" || binding.ResourceID != machineID || binding.OwnerEndpointID != machineID || binding.RouteID != route || grant.Credential == "" || grant.Target.AccessSessionID == "" {
		return "", none, &nativePrivateTCPFailure{stage: "grant_issue", public: ErrPrivateTCPAccessForbidden, cause: errors.Join(ErrPrivateTCPAccessForbidden, err)}
	}
	return operation, grant, nil
}

// DialLAN obtains a fresh grant for one LAN target (a published service's host:port, or an exit node's destination) and
// opens a stream through its machine, which checks and dials it. It is the route table's lanroute.Dialer.
func (a *NativePrivateTCPAccess) DialLAN(ctx context.Context, target lanroute.Target) (net.Conn, error) {
	if target.Kind == nativeprivate.KindExit {
		return a.dialExit(ctx, target)
	}
	conn, _, err := a.dialGranted(ctx, target, 0)
	return conn, err
}

// dialGranted gives the server at most wait for the grant; 0: as long as ctx lasts.
func (a *NativePrivateTCPAccess) dialGranted(ctx context.Context, target lanroute.Target, wait time.Duration) (net.Conn, api.NativePrivateGrant, error) {
	asking := ctx
	if wait > 0 {
		bounded, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		asking = bounded
	}
	operation, grant, err := a.lanGrant(asking, target, "tcp")
	if err != nil {
		return nil, grant, err
	}
	conn, err := a.openGrant(ctx, operation, grant)
	if err != nil {
		return nil, grant, lanDialError(err)
	}
	return conn, grant, nil
}

// lanGrant obtains access to one LAN target, in one protocol.
func (a *NativePrivateTCPAccess) lanGrant(ctx context.Context, target lanroute.Target, protocol string) (string, api.NativePrivateGrant, error) {
	var none api.NativePrivateGrant
	_, port, err := net.SplitHostPort(target.Address)
	if a == nil || ctx == nil || target.MachineID == "" || err != nil || !nativeprivate.LAN(target.Kind) || (target.Kind == nativeprivate.KindLANService) != (target.ServiceID != "") {
		return "", none, ErrPrivateTCPClientInvalid
	}
	operation := nativePrivateOperationID()
	request := api.NativePrivateGrantRequest{OperationID: operation, ResourceKind: target.Kind, ResourceID: target.MachineID, RouteID: protocol + ":" + port, Protocol: protocol, ServiceID: target.ServiceID, TargetAddress: target.Address, Workspace: target.Workspace}
	grant, err := a.issue(ctx, request)
	if err != nil {
		return "", none, lanDialError(nativePrivateTCPFailed(ctx, "grant_issue", err))
	}
	raw, err := grant.Binding()
	if err != nil {
		return "", none, nativePrivateTCPFailed(ctx, "grant_issue", err)
	}
	binding, err := nativeprivate.Decode(raw, a.config.Now())
	if err != nil || binding.ResourceKind != target.Kind || binding.ResourceID != target.MachineID || binding.OwnerEndpointID != target.MachineID || binding.RouteID != request.RouteID || binding.TargetAddress != target.Address || grant.Credential == "" || grant.Target.AccessSessionID == "" {
		return "", none, &nativePrivateTCPFailure{stage: "grant_issue", public: ErrPrivateTCPAccessForbidden, cause: errors.Join(ErrPrivateTCPAccessForbidden, err)}
	}
	return operation, grant, nil
}

// lanDialError joins the route table's reason onto a failed LAN dial, so every surface names the same cause.
func lanDialError(err error) error {
	var refused *api.APIError
	var target nativeprivate.TargetFailure
	var staged interface{ DiagnosticStage() string }
	switch {
	case errors.Is(err, context.Canceled):
		return err
	case errors.As(err, &refused) && (refused.Code == "service_not_published" || refused.Status == http.StatusNotFound):
		return errors.Join(err, lanroute.ErrNotPublished)
	case errors.As(err, &refused) && refused.Code == "machine_offline":
		return errors.Join(err, lanroute.ErrOffline)
	case errors.As(err, &refused) && refused.Code == "denied_by_rule", errors.As(err, &target) && target == nativeprivate.TargetDenied:
		return errors.Join(err, lanroute.ErrBlocked)
	case errors.As(err, &refused) && refused.Status == http.StatusForbidden:
		return errors.Join(err, lanroute.ErrNoAccess)
	case errors.As(err, &target) && target == nativeprivate.TargetMoved:
		return errors.Join(err, lanroute.ErrMoved)
	case errors.As(err, &target) && target == nativeprivate.TargetElsewhere:
		return errors.Join(err, lanroute.ErrElsewhere)
	case errors.As(err, &target) && target == nativeprivate.TargetTwoNetworks:
		return errors.Join(err, lanroute.ErrTwoNetworks)
	case errors.As(err, &target) && target == nativeprivate.TargetRefused:
		return errors.Join(err, lanroute.ErrPortClosed)
	case errors.As(err, &target):
		return errors.Join(err, lanroute.ErrNotAnswering)
	case errors.As(err, &staged) && staged.DiagnosticStage() == "peer_connect":
		return errors.Join(err, lanroute.ErrOffline)
	}
	return err
}
