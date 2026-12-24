package localapi

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/appidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/liveconnections"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	hostconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type serviceContextKey struct{}

// requestCause prefers the service's stop cause: httpServer.Close can cancel a
// request with plain Canceled before the service context's cause reaches it.
func requestCause(ctx context.Context) error {
	if service, ok := ctx.Value(serviceContextKey{}).(context.Context); ok && service.Err() != nil {
		return context.Cause(service)
	}
	return context.Cause(ctx)
}

var errLocalServiceStopping = errors.New("local Paperboat service is restarting")

const (
	maxHeaderBytes = 32 << 10
	maxJSONBytes   = 1 << 20
)

type SnapshotSource interface {
	Snapshot(context.Context) (Snapshot, error)
}

type SnapshotWatcher interface {
	Watch(context.Context, uint64) (Snapshot, error)
}

type CompletionSource interface {
	Completions(context.Context) (CompletionSnapshot, error)
}

type ObservationSink interface {
	PublishObservation(context.Context, Peer, TransportObservation) error
}

type PeerStreamBroker interface {
	OpenPeerStream(context.Context, Peer, PeerStreamRequest) (net.Conn, error)
}

type PeerProbeBroker interface {
	ProbePeer(context.Context, Peer, PeerStreamRequest) (PeerProbeResult, error)
}

type InspectorBroker interface {
	InspectorRequest(context.Context, Peer, InspectorRequest) (InspectorResult, error)
}

// InspectorBrokerFunc adapts a function to InspectorBroker.
type InspectorBrokerFunc func(context.Context, Peer, InspectorRequest) (InspectorResult, error)

func (f InspectorBrokerFunc) InspectorRequest(ctx context.Context, peer Peer, request InspectorRequest) (InspectorResult, error) {
	return f(ctx, peer, request)
}

type FileTransferBroker interface {
	PrepareFileTransfer(context.Context, Peer, FileTransferRequest) (FileTransferResult, error)
	OpenFileTransferStream(context.Context, Peer, string) (net.Conn, error)
	ReleaseFileTransfer(Peer, string) error
}

type StaleSocketAuthority interface {
	CanRemoveStaleSocket(context.Context, string) bool
}

type ReadAuthorizer func(Peer) bool

type ServerConfig struct {
	SocketPath string
	OwnerUID   int
	OwnerGID   int
	// OwnerSID is the enrolled Windows owner. Windows uses it in the named-pipe
	// DACL and verifies every accepted client process token against it.
	// Unix callers leave it empty and use OwnerUID/OwnerGID.
	OwnerSID     string
	Source       SnapshotSource
	Completions  CompletionSource
	Observations ObservationSink
	PeerStreams  PeerStreamBroker
	// SignedOut reads current local authentication state without waiting for the
	// control plane. Typed credential refusals are returned directly.
	SignedOut func(context.Context) bool
	// CredentialsEnded reports that this computer's sign-in is gone (pb logout, or a session the server rejected). The
	// daemon polls it for every open peer stream and closes them all within a second of it turning true, so no managed
	// session outlives the sign-in on a path the host could not close (a relayed close frame can be eaten).
	CredentialsEnded func() bool
	// CredentialsEndedPoll is how often an open peer stream checks CredentialsEnded; zero means one second.
	CredentialsEndedPoll time.Duration
	PeerProbes           PeerProbeBroker
	InspectorRequests    InspectorBroker
	RecordingControl     func(context.Context, Peer, RecordingControlRequest) (RecordingControlResult, error)
	RelayInventory       func(context.Context) (RelayInventory, error)
	// Listening, when set, is called once the socket accepts connections (after listen, chmod and the
	// identity check). The socket file appears earlier, at bind, so its existence is not readiness.
	Listening            func()
	FileTransfers        FileTransferBroker
	VaultCustody         *VaultCustodyStore
	Authorize            ReadAuthorizer
	AuthorizeDiagnostics ReadAuthorizer
	Diagnostics          DiagnosticService
	Stale                StaleSocketAuthority
	Timeout              time.Duration
	WatchDuration        time.Duration
	MaxWatchEvents       int
	// RecordCause keeps the cause text of a failed peer request locally (owner-only, never uploaded): the
	// diagnostic event carries only the error's type chain. Optional.
	RecordCause func(operation, supportReference string, err error)
	// WorkerOpenSSH counts the managed SSH connections a separate worker process bridges. The Windows daemon sets it so
	// /v1/connections also reports them (an update ends those too); the Unix updater service asks the worker itself. A
	// worker that cannot answer adds zero. Optional.
	WorkerOpenSSH func(context.Context) (int, error)
	// Whois asks the worker who an open private connection to an app of this machine belongs to (GET /v1/whois). Optional.
	Whois func(ctx context.Context, network string, address netip.AddrPort) (appidentity.Visitor, error)
	// RecipeEnroll enrolls this machine from a recipe token (POST /v1/local/recipe/enroll). Only root may call it:
	// paperboatd on an administrator's recipe bind. Optional.
	RecipeEnroll func(context.Context, RecipeEnrollRequest) (RecipeEnrollResult, error)
	// HostFileTransfers counts the incoming file transfers the host side serves now (GET /v1/local/busy). Optional.
	HostFileTransfers func(context.Context) (int, error)
	// UpdateGate forwards paperboatd's update gate request (POST /v1/local/update-gate, JSON in and out) to the
	// worker's gate, which fences and drains file transfers before a swap. Root only. Optional.
	UpdateGate    func(ctx context.Context, request []byte) ([]byte, error)
	MachineEvents func(context.Context, MachineEventPush) error
	// Identity answers GET /v1/local/identity (the enrolled machine ID and sign-in state) for paperboatd. Optional.
	Identity func(context.Context) (LocalIdentity, error)
	// ServerRelay sends this user's pb commands' server requests over the daemon's open connection (NewServerRelay).
	// Optional.
	ServerRelay http.Handler
	// LAN answers GET /v1/lan-routes and POST /v1/lan-streams: the one PAC + proxy and ssh reach published LAN
	// services, subnets and the exit node through it. Optional: without it there are no LAN routes.
	LAN LANBroker
}

type Server struct {
	config  ServerConfig
	cleanup func() error
	// activeTransfers counts the file-transfer streams this server bridges now (GET /v1/local/busy). A pointer so
	// a copy of the server (tests) shares it.
	activeTransfers *atomic.Int64
}

type peerContextKey struct{}

func NewServer(config ServerConfig) (*Server, error) {
	if config.Source == nil {
		return nil, ErrInvalidConfig
	}
	if config.Timeout == 0 {
		config.Timeout = 5 * time.Second
	}
	if config.Timeout <= 0 || config.Timeout > time.Minute {
		return nil, ErrInvalidConfig
	}
	if config.WatchDuration == 0 {
		config.WatchDuration = 10 * time.Minute
	}
	if config.CredentialsEndedPoll == 0 {
		config.CredentialsEndedPoll = time.Second
	}
	if config.MaxWatchEvents == 0 {
		config.MaxWatchEvents = 1024
	}
	if config.WatchDuration <= 0 || config.WatchDuration > time.Hour || config.MaxWatchEvents < 1 || config.MaxWatchEvents > 65_536 {
		return nil, ErrInvalidConfig
	}
	if err := validateServerConfig(config); err != nil {
		return nil, err
	}
	if config.Authorize == nil {
		config.Authorize = defaultReadAuthorizer(config)
	}
	if config.AuthorizeDiagnostics == nil {
		config.AuthorizeDiagnostics = defaultReadAuthorizer(config)
	}
	return &Server{config: config, cleanup: func() error { return nil }, activeTransfers: new(atomic.Int64)}, nil
}

func (s *Server) Run(ctx context.Context) (runErr error) {
	parent := ctx
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(parent))
	propagationDone := make(chan struct{})
	defer func() { cancel(context.Canceled); <-propagationDone }()
	go func() {
		defer close(propagationDone)
		select {
		case <-parent.Done():
			cancel(errLocalServiceStopping)
		case <-ctx.Done():
		}
	}()
	listener, err := s.listen(ctx)
	if err != nil {
		return localListenerFailure{cause: err}
	}
	if s.config.Listening != nil {
		s.config.Listening()
	}
	defer func() {
		closeErr := listener.Close()
		if errors.Is(closeErr, net.ErrClosed) {
			closeErr = nil
		}
		runErr = errors.Join(runErr, closeErr, s.cleanup())
	}()
	httpServer := &http.Server{
		Handler:           httpaccess.Wrap(httpaccess.Options{Server: "local_api", FailuresOnly: true}, s.handler()),
		ErrorLog:          log.New(localServerLog{ctx: ctx}, "", 0),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: s.config.Timeout,
		ReadTimeout:       s.config.Timeout,
		WriteTimeout:      0,
		IdleTimeout:       s.config.Timeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ConnContext: func(parent context.Context, connection net.Conn) context.Context {
			peer, err := peerIdentity(connection)
			if err != nil {
				peer = Peer{UID: -1, GID: -1, PID: -1}
			}
			return context.WithValue(context.WithValue(parent, peerContextKey{}, peer), serviceContextKey{}, parent)
		},
	}
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		// A daemon stop must interrupt in-flight local setup requests immediately;
		// graceful Shutdown can otherwise wait for a peer dial until systemd's
		// stop deadline. Hijacked application streams own their separate bridge
		// lifetime and are closed by their transport lease.
		_ = httpServer.Close()
	}()
	defer func() { cancel(context.Canceled); <-shutdownDone }()
	err = httpServer.Serve(listener)
	if ctx.Err() != nil && errors.Is(err, http.ErrServerClosed) {
		<-shutdownDone
		return ctx.Err()
	}
	return err
}

type localListenerFailure struct{ cause error }

func (localListenerFailure) Error() string           { return "local API listener could not start" }
func (failure localListenerFailure) Unwrap() error   { return failure.cause }
func (localListenerFailure) DiagnosticStage() string { return "listener_bind" }
func (localListenerFailure) DiagnosticCode() string  { return "local_gateway_failed" }

func (s *Server) handler() http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		request = request.WithContext(diagnostics.ReconnectRequest(request.Context(), request.Header))
		if reference := request.Header.Get(supportref.Header); supportref.Valid(reference) {
			request = request.WithContext(supportref.WithContext(request.Context(), reference))
		}
		defer func() {
			if failure := recover(); failure != nil {
				if failure != http.ErrAbortHandler {
					errorreport.Current().CaptureFailure(request.Context(), "paperboatd", "diagnostic", "process", "process_panic", localHandlerPanic{})
				}
				// net/http aborts this response without logging the panic value,
				// stack, request address, or any user-controlled handler state.
				panic(http.ErrAbortHandler)
			}
		}()
		requestID := request.Header.Get("X-Paperboat-Request-ID")
		if !validRequestID(requestID) {
			requestID = localRequestID()
		}
		writer.Header().Set("X-Paperboat-Request-ID", requestID)
		writer.Header().Set("Cache-Control", "no-store")
		peer, ok := request.Context().Value(peerContextKey{}).(Peer)
		if request.URL.Path == "/v1/machine-events" {
			if !ok || !s.ownsPeer(peer) {
				writeError(writer, http.StatusForbidden, requestID, "permission_denied", "local API access denied")
				return
			}
			s.machineEvents(writer, request, requestID)
			return
		}
		if request.URL.Path == "/v1/vault-custody" || request.URL.Path == "/v1/vault-custody/handoff" {
			if !ok || !s.ownsPeer(peer) {
				writeError(writer, http.StatusForbidden, requestID, "permission_denied", "local API access denied")
				return
			}
			if request.URL.Path == "/v1/vault-custody/handoff" {
				s.serveVaultCustodyHandoff(writer, request, requestID)
				return
			}
			s.serveVaultCustody(writer, request, requestID)
			return
		}
		if !ok || !s.config.Authorize(peer) {
			writeError(writer, http.StatusForbidden, requestID, "permission_denied", "local API access denied")
			return
		}
		if request.URL.Path == "/v1/diagnostics" || request.URL.Path == "/v1/diagnostics/bugreport-marker" || request.URL.Path == "/v1/bugreports" || request.URL.Path == "/v1/reporting-drops" || request.URL.Path == "/v1/reporting-handoff" {
			if !s.config.AuthorizeDiagnostics(peer) {
				writeError(writer, http.StatusForbidden, requestID, "permission_denied", "diagnostic access denied")
				return
			}
			s.serveDiagnostics(writer, request, requestID)
			return
		}
		if request.URL.Path == "/v1/inventory/refresh" {
			s.refreshInventory(writer, request, requestID, peer)
			return
		}
		if request.URL.Path == "/v1/telemetry/refresh" {
			s.refreshTelemetry(writer, request, requestID, peer)
			return
		}
		if request.URL.Path == "/v1/watch" {
			s.watch(writer, request, requestID)
			return
		}
		if request.URL.Path == "/v1/observations/transport" {
			s.observeTransport(writer, request, requestID, peer)
			return
		}
		if request.URL.Path == "/v1/local/identity" {
			s.identity(writer, request, requestID)
			return
		}
		if request.URL.Path == "/v1/completions" {
			s.completions(writer, request, requestID)
			return
		}
		if request.URL.Path == "/v1/peer-streams" {
			s.peerStream(writer, request, requestID, peer)
			return
		}
		if request.URL.Path == "/v1/peer-probes" {
			s.peerProbe(writer, request, requestID, peer)
			return
		}
		if request.URL.Path == "/v1/recording-control" {
			s.recordingControl(writer, request, requestID, peer)
			return
		}
		if request.URL.Path == "/v1/inspector-requests" {
			s.inspectorRequest(writer, request, requestID, peer)
			return
		}
		if request.URL.Path == "/v1/connections" {
			s.openConnections(writer, request, requestID)
			return
		}
		if request.URL.Path == "/v1/whois" {
			s.whois(writer, request, requestID, peer)
			return
		}
		if request.URL.Path == "/v1/local/busy" {
			s.busy(writer, request, requestID, peer)
			return
		}
		if request.URL.Path == UpdateGatePath {
			s.updateGate(writer, request, requestID, peer)
			return
		}
		if request.URL.Path == "/v1/local/recipe/enroll" {
			s.recipeEnroll(writer, request, requestID, peer)
			return
		}
		if request.URL.Path == "/v1/relay-inventory" {
			s.relayInventory(writer, request, requestID)
			return
		}
		if strings.HasPrefix(request.URL.Path, serverRelayPath+"/") && s.config.ServerRelay != nil {
			s.config.ServerRelay.ServeHTTP(writer, request)
			return
		}
		if request.URL.Path == "/v1/file-transfers" {
			s.fileTransfer(writer, request, requestID, peer)
			return
		}
		if request.URL.Path == "/v1/file-transfer-streams" {
			s.fileTransferStream(writer, request, requestID, peer)
			return
		}
		if request.URL.Path == lanRoutesPath {
			s.lanRoutes(writer, request, requestID)
			return
		}
		if request.URL.Path == lanStreamsPath {
			s.lanStream(writer, request, requestID, peer)
			return
		}
		if request.URL.Path != "/v1/snapshot" || request.URL.RawQuery != "" {
			writeError(writer, http.StatusNotFound, requestID, "not_found", "local API resource not found")
			return
		}
		if request.Method != http.MethodGet {
			writer.Header().Set("Allow", http.MethodGet)
			writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "local API method not allowed")
			return
		}
		if request.ContentLength != 0 || request.Header.Get("Content-Type") != "" {
			writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "snapshot request must not contain a body")
			return
		}
		requestCtx, cancel := context.WithTimeout(request.Context(), s.config.Timeout)
		defer cancel()
		snapshot, err := s.config.Source.Snapshot(requestCtx)
		if err == nil {
			err = snapshot.Validate()
		}
		if err != nil {
			errorreport.Current().CaptureFailure(requestCtx, "paperboatd", "status", "local_gateway", "local_gateway_failed", err)
			writeError(writer, http.StatusServiceUnavailable, requestID, "snapshot_unavailable", "local snapshot is unavailable")
			return
		}
		encoded, err := json.Marshal(snapshot)
		if err != nil || len(encoded) > maxSnapshotBytes {
			if err == nil {
				err = ErrInvalidResponse
			}
			errorreport.Current().CaptureFailure(requestCtx, "paperboatd", "status", "local_gateway", "local_gateway_failed", err)
			writeError(writer, http.StatusServiceUnavailable, requestID, "snapshot_unavailable", "local snapshot is unavailable")
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
		_, _ = writer.Write(append(encoded, '\n'))
	})
}

func (s *Server) fileTransfer(writer http.ResponseWriter, request *http.Request, requestID string, peer Peer) {
	if request.Method != http.MethodPost || request.URL.RawQuery != "" || request.Header.Get("Content-Type") != "application/json" || request.ContentLength < 0 || request.ContentLength > maxJSONBytes || s.config.FileTransfers == nil {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "file transfer request is invalid")
		return
	}
	var value FileTransferRequest
	err := decodeStrictJSON(io.LimitReader(request.Body, maxJSONBytes+1), &value)
	if err == nil {
		err = value.Validate(serverclock.Now().UTC())
	}
	if err != nil {
		if !writeCredentialExpired(writer, requestID, err) {
			writeError(writer, http.StatusBadRequest, requestID, "invalid_file_transfer", "file transfer key request is invalid")
		}
		return
	}
	result, err := s.config.FileTransfers.PrepareFileTransfer(request.Context(), peer, value)
	if err != nil || result.Handle == "" {
		if err == nil {
			err = ErrInvalidResponse
		}
		if result.Handle != "" {
			_ = s.config.FileTransfers.ReleaseFileTransfer(peer, result.Handle)
		}
		errorreport.Current().CaptureFailure(request.Context(), "paperboatd", "transfer", "stream_open", "file_transfer_failed", err)
		s.recordCause(request.Context(), "transfer", err)
		if writeServerRefusal(writer, requestID, err) {
			return
		}
		writeErrorReference(writer, http.StatusServiceUnavailable, requestID, "file_transfer_unavailable", "file transfer setup failed; retry the transfer", supportref.FromError(err))
		return
	}
	hijacker, ok := writer.(http.Hijacker)
	if !ok {
		if result.Handle != "" {
			_ = s.config.FileTransfers.ReleaseFileTransfer(peer, result.Handle)
		}
		writeError(writer, http.StatusInternalServerError, requestID, "upgrade_unavailable", "local stream upgrade is unavailable")
		return
	}
	local, buffered, err := hijacker.Hijack()
	if err != nil {
		if result.Handle != "" {
			_ = s.config.FileTransfers.ReleaseFileTransfer(peer, result.Handle)
		}
		return
	}
	if err := local.SetDeadline(time.Time{}); err != nil {
		_ = local.Close()
		if result.Handle != "" {
			_ = s.config.FileTransfers.ReleaseFileTransfer(peer, result.Handle)
		}
		return
	}
	headers := "HTTP/1.1 200 OK\r\nX-Paperboat-Protocol: " + ProtocolV1 + "\r\nX-Paperboat-Transfer-Handle: " + result.Handle + "\r\nConnection: close\r\n"
	if _, err = buffered.WriteString(headers + "\r\n"); err != nil || buffered.Flush() != nil {
		_ = local.Close()
		if result.Handle != "" {
			_ = s.config.FileTransfers.ReleaseFileTransfer(peer, result.Handle)
		}
		return
	}
	go func() {
		defer local.Close()
		defer s.config.FileTransfers.ReleaseFileTransfer(peer, result.Handle)
		ctx, cancel := context.WithCancel(context.WithoutCancel(request.Context()))
		defer cancel()
		watchControlHangup(ctx, local, peer, cancel)
	}()
}

func (s *Server) fileTransferStream(writer http.ResponseWriter, request *http.Request, requestID string, peer Peer) {
	if request.Method != http.MethodPost || request.URL.RawQuery != "" || request.ContentLength != 0 || request.Header.Get("Content-Type") != "" || s.config.FileTransfers == nil {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "file transfer stream request is invalid")
		return
	}
	handle := request.Header.Get("X-Paperboat-Transfer-Handle")
	if !safeValue(handle) {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_file_transfer", "file transfer stream request is invalid")
		return
	}
	stream, err := s.config.FileTransfers.OpenFileTransferStream(request.Context(), peer, handle)
	var unknown TransferLeaseUnknownError
	if errors.As(err, &unknown) {
		writeError(writer, http.StatusNotFound, requestID, unknown.LocalAPICode(), "file transfer lease is unknown; prepare a new lease and resume")
		return
	}
	if err != nil || stream == nil {
		if err == nil {
			err = ErrInvalidResponse
		}
		if stream != nil {
			_ = stream.Close()
		}
		errorreport.Current().CaptureFailure(request.Context(), "paperboatd", "transfer", "stream_open", "file_transfer_failed", err)
		s.recordCause(request.Context(), "transfer", err)
		if writeServerRefusal(writer, requestID, err) {
			return
		}
		writeErrorReference(writer, http.StatusServiceUnavailable, requestID, "file_transfer_stream_unavailable", "file transfer stream could not open; refresh the target and retry the transfer", supportref.FromError(err))
		return
	}
	hijacker, ok := writer.(http.Hijacker)
	if !ok {
		_ = stream.Close()
		writeError(writer, http.StatusInternalServerError, requestID, "upgrade_unavailable", "local stream upgrade is unavailable")
		return
	}
	local, buffered, err := hijacker.Hijack()
	if err != nil {
		_ = stream.Close()
		return
	}
	if err := local.SetDeadline(time.Time{}); err != nil {
		_ = local.Close()
		_ = stream.Close()
		return
	}
	if _, err = buffered.WriteString("HTTP/1.1 200 OK\r\nX-Paperboat-Protocol: " + ProtocolV1 + "\r\nConnection: close\r\n\r\n"); err != nil || buffered.Flush() != nil {
		_ = local.Close()
		_ = stream.Close()
		return
	}
	streamCtx, cancel := context.WithCancel(context.WithoutCancel(request.Context()))
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		watchPeerHangup(streamCtx, local, peer, cancel)
	}()
	transfers := s.transfers()
	transfers.Add(1)
	go func() {
		defer safego.Report()
		defer transfers.Add(-1)
		bridgePeerStream(streamCtx, local, stream)
		cancel()
		<-watchDone
	}()
}

func (s *Server) peerProbe(writer http.ResponseWriter, request *http.Request, requestID string, peer Peer) {
	if request.Method != http.MethodPost || request.URL.RawQuery != "" || request.Header.Get("Content-Type") != "application/json" || request.ContentLength < 0 || request.ContentLength > maxJSONBytes || s.config.PeerProbes == nil {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "peer probe request is invalid")
		return
	}
	var value PeerStreamRequest
	if err := decodeStrictJSON(io.LimitReader(request.Body, maxJSONBytes+1), &value); err != nil || value.Consumer != "health_probe" || value.Validate(serverclock.Now().UTC()) != nil {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_peer_probe", "peer probe request is invalid")
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), serverclock.Until(value.Deadline))
	defer cancel()
	result, err := s.config.PeerProbes.ProbePeer(ctx, peer, value)
	if err != nil {
		if IsPermissionFailure(err) {
			writeError(writer, http.StatusForbidden, requestID, "permission_denied", "peer probe authority was denied; refresh the target and its authorization")
			return
		}
		// The plan limit explains a timed-out probe too: without a relay the peer cannot be reached.
		if writeServerRefusal(writer, requestID, err) {
			return
		}
		if errors.Is(err, context.DeadlineExceeded) {
			writeError(writer, http.StatusGatewayTimeout, requestID, "deadline_exceeded", "peer probe deadline expired")
			return
		}
		errorreport.Current().CaptureFailure(request.Context(), "paperboatd", "peer_probe", "peer_connect", "native_private_failed", err)
		s.recordCause(request.Context(), "peer_probe", err)
		writeErrorReference(writer, http.StatusServiceUnavailable, requestID, "peer_probe_unavailable", "peer probe failed; check target connectivity with pb doctor", supportref.FromError(err))
		return
	}
	if !validNativeProbePath(result.Path) || result.RTTNanoseconds < 0 {
		writeError(writer, http.StatusServiceUnavailable, requestID, "peer_probe_unavailable", "peer probe is unavailable")
		return
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, requestID, "peer_probe_unavailable", "peer probe is unavailable")
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	_, _ = writer.Write(append(encoded, '\n'))
}

const (
	maxInspectorBodyBytes     = 64 << 10
	maxInspectorResponseBytes = 4 << 20 // a 2 MiB payload, base64 encoded, plus the envelope
)

func (s *Server) inspectorRequest(writer http.ResponseWriter, request *http.Request, requestID string, peer Peer) {
	if request.Method != http.MethodPost || request.URL.RawQuery != "" || request.Header.Get("Content-Type") != "application/json" || request.ContentLength < 0 || request.ContentLength > maxJSONBytes || s.config.InspectorRequests == nil {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "inspector request is invalid")
		return
	}
	var value InspectorRequest
	if err := decodeStrictJSON(io.LimitReader(request.Body, maxJSONBytes+1), &value); err != nil || !strings.HasPrefix(value.Path, "/v1/inspector/") || len(value.Body) > maxInspectorBodyBytes || value.Grant == "" || (value.Method != http.MethodGet && value.Method != http.MethodPost && value.Method != http.MethodPut && value.Method != http.MethodDelete) {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_inspector_request", "inspector request is invalid")
		return
	}
	result, err := s.config.InspectorRequests.InspectorRequest(request.Context(), peer, value)
	if err != nil {
		if IsPermissionFailure(err) {
			writeError(writer, http.StatusForbidden, requestID, "permission_denied", "inspector authority was denied; refresh the target and its authorization")
			return
		}
		if writeServerRefusal(writer, requestID, err) {
			return
		}
		if errors.Is(err, context.DeadlineExceeded) {
			writeError(writer, http.StatusGatewayTimeout, requestID, "deadline_exceeded", "inspector request deadline expired")
			return
		}
		errorreport.Current().CaptureFailure(request.Context(), "paperboatd", "inspector", "peer_connect", "native_private_failed", err)
		s.recordCause(request.Context(), "inspector", err)
		writeErrorReference(writer, http.StatusServiceUnavailable, requestID, "inspector_unavailable", "inspector request failed; check target connectivity with pb doctor", supportref.FromError(err))
		return
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > maxInspectorResponseBytes {
		writeError(writer, http.StatusServiceUnavailable, requestID, "inspector_unavailable", "inspector response is unavailable")
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	_, _ = writer.Write(append(encoded, '\n'))
}

func (s *Server) peerStream(writer http.ResponseWriter, request *http.Request, requestID string, peer Peer) {
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", http.MethodPost)
		writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "peer stream method not allowed")
		return
	}
	if request.URL.RawQuery != "" || request.Header.Get("Content-Type") != "application/json" || request.ContentLength < 0 || request.ContentLength > maxJSONBytes || s.config.PeerStreams == nil {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "peer stream request is invalid")
		return
	}
	var value PeerStreamRequest
	if err := decodeStrictJSON(io.LimitReader(request.Body, maxJSONBytes+1), &value); err != nil {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_peer_stream", "peer stream request is invalid")
		return
	}
	if err := value.ValidatePending(serverclock.Now().UTC()); err != nil {
		if !writeCredentialExpired(writer, requestID, err) {
			writeError(writer, http.StatusBadRequest, requestID, "invalid_peer_stream", "peer stream request is invalid")
		}
		return
	}
	received := time.Now()
	recordPeerStreamStep(request.Context(), "request_received", value, 0)
	setupCtx, cancelSetup := context.WithCancelCause(context.WithoutCancel(request.Context()))
	processExit, closeProcessExit := watchProcessExit(peer.PID)
	setupDone := make(chan struct{})
	go func() {
		defer close(setupDone)
		select {
		case <-processExit:
			// A peer process dying during shutdown still reads Canceled here;
			// wire classification below uses setupCause, not this value.
			cancelSetup(context.Canceled)
		case <-request.Context().Done():
			cancelSetup(requestCause(request.Context()))
		case <-setupCtx.Done():
		}
	}()
	stream, err := s.config.PeerStreams.OpenPeerStream(setupCtx, peer, value)
	setupCause := context.Cause(setupCtx)
	if request.Context().Err() != nil {
		setupCause = requestCause(request.Context()) // the watcher may not have run yet
	}
	cancelSetup(context.Canceled)
	<-setupDone
	closeProcessExit()
	if err != nil || stream == nil {
		if err == nil {
			err = ErrInvalidResponse
		}
		if stream != nil {
			_ = stream.Close()
		}
		if normalPeerStreamTermination(err) {
			// The peer ended the stream the ordinary way (it closed it, or has no stdin EOF): counted, not an exception.
			// The caller below still answers as before (exec_start_uncertain stays what pb exec retries on).
			errorreport.Current().ObserveFailure(request.Context(), "paperboatd", "peer_stream", "stream_open", "native_private_failed", err)
		} else if !peerReconnectRequired(err) {
			errorreport.Current().CaptureFailure(request.Context(), "paperboatd", "peer_stream", "stream_open", "native_private_failed", err)
		}
		s.recordCause(request.Context(), "peer_stream", err)
		if writeServerRefusal(writer, requestID, err) || writeCredentialExpired(writer, requestID, err) {
			return
		}
		var noResume ResumeUnavailableError
		if errors.As(err, &noResume) {
			writeError(writer, http.StatusConflict, requestID, noResume.LocalAPICode(), noResume.Error())
			return
		}
		if s.config.SignedOut != nil && s.config.SignedOut(request.Context()) {
			writeError(writer, http.StatusUnauthorized, requestID, AuthenticationRequiredCode, "this machine is signed out of Paperboat")
			return
		}
		message := "peer stream could not open; refresh the target and check connectivity with pb doctor"
		code := "peer_stream_unavailable"
		var transport interface{ TransportRetryable() bool }
		if errors.As(err, &transport) && transport.TransportRetryable() {
			code = "peer_transport_unavailable"
		}
		if value.Consumer == "terminal" && setupCause == errLocalServiceStopping && onlyServiceCancellation(err) {
			code = "peer_transport_unavailable"
		}
		var coded interface{ LocalAPICode() string }
		if errors.As(err, &coded) {
			if refusal := coded.LocalAPICode(); (value.Consumer == "exec" || value.Consumer == "terminal") && wire.StartRefusal(refusal) {
				// A refusal to act on, not a failed service: 409.
				writeError(writer, http.StatusConflict, requestID, refusal, "the machine refused to record; nothing was started")
				return
			}
			switch coded.LocalAPICode() {
			case "peer_setup_unconfirmed":
				message = "the connection to the machine did not finish setting up; try again"
			case "terminal_service_unavailable":
				if value.Consumer == "terminal" {
					code = "terminal_service_unavailable"
					message = "The machine's terminal service isn't responding. Retry; run pb doctor if this continues."
				}
			case "exec_start_uncertain":
				code = "exec_start_uncertain"
				message = "remote execution start outcome is uncertain; check the execution status before starting it again"
			case "exec_cwd_unavailable":
				code = "exec_cwd_unavailable"
				message = "the working directory does not exist on the target or is outside its workspace"
			case "environment_unavailable":
				code = "environment_unavailable"
				message = "Managed environment variables could not be delivered on the target. Check ENV delivery and retry."
			case "resource_limit":
				if value.Consumer == "exec" {
					code = "exec_limit_reached"
					message = "The target is already running as many commands as it accepts at once. Wait for one to finish, then retry."
				} else {
					code = "terminal_session_limit_reached"
					message = hostconfig.TerminalCeilingMessage()
				}
			}
		}
		writeErrorReference(writer, http.StatusServiceUnavailable, requestID, code, message, supportref.FromError(err))
		return
	}
	hijacker, ok := writer.(http.Hijacker)
	if !ok {
		_ = stream.Close()
		writeError(writer, http.StatusInternalServerError, requestID, "upgrade_unavailable", "local stream upgrade is unavailable")
		return
	}
	local, buffered, err := hijacker.Hijack()
	if err != nil {
		_ = stream.Close()
		return
	}
	if err := local.SetDeadline(time.Time{}); err != nil {
		_ = local.Close()
		_ = stream.Close()
		return
	}
	if _, err = buffered.WriteString("HTTP/1.1 200 OK\r\nX-Paperboat-Protocol: " + ProtocolV1 + "\r\nConnection: close\r\n\r\n"); err != nil || buffered.Flush() != nil {
		_ = local.Close()
		_ = stream.Close()
		return
	}
	recordPeerStreamStep(request.Context(), "upgraded", value, time.Since(received))
	// Admission already validated the credential deadline. The hijacked stream
	// is canceled by either endpoint closing, not by credential expiry.
	streamCtx, cancel := context.WithCancel(context.WithoutCancel(request.Context()))
	go watchPeerHangup(streamCtx, local, peer, cancel)
	if s.config.CredentialsEnded != nil {
		go watchCredentialsEnded(streamCtx, cancel, s.config.CredentialsEnded, s.config.CredentialsEndedPoll)
	}
	go func() {
		defer safego.Report()
		defer cancel()
		if value.Consumer == "ssh" {
			defer liveconnections.TrackSSH()()
		}
		bridgePeerStream(streamCtx, local, stream)
	}()
}

func watchCredentialsEnded(ctx context.Context, cancel context.CancelFunc, ended func() bool, poll time.Duration) {
	defer safego.Report()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ended() {
				cancel()
				return
			}
		}
	}
}

type localHandlerPanic struct{}

func (localHandlerPanic) Error() string { return "local API handler panic" }

type localServerLog struct{ ctx context.Context }

func (writer localServerLog) Write(content []byte) (int, error) {
	// net/http diagnostics may contain arbitrary request and panic data.
	// Record a finite fallback classification without inspecting that content.
	errorreport.Current().ObserveFailure(writer.ctx, "paperboatd", "diagnostic", "local_gateway", "local_gateway_failed", errors.New("local HTTP server failure"))
	return len(content), nil
}

func bridgePeerStream(ctx context.Context, local, remote net.Conn) {
	done := make(chan error, 2)
	copyOne := func(destination, source net.Conn) {
		defer safego.Report()
		_, err := io.Copy(destination, source)
		if closer, ok := destination.(interface{ CloseWrite() error }); ok {
			err = errors.Join(err, closer.CloseWrite())
		}
		done <- err
	}
	go copyOne(remote, local)
	go copyOne(local, remote)
	var failure error
	closed := false
	closeEndpoints := func() {
		if !closed {
			closed = true
			failure = errors.Join(failure, local.Close(), remote.Close())
		}
	}
	ended := false // one direction ended cleanly and the stream was closed on purpose; the other copy then only reports that close
	canceled := ctx.Done()
	for completed := 0; completed < 2; {
		select {
		case err := <-done:
			completed++
			if !ended {
				failure = errors.Join(failure, err)
			}
			if err != nil {
				closeEndpoints()
			} else if localCannotHalfClose {
				ended = true
				closeEndpoints()
			}
		case <-canceled:
			failure = errors.Join(failure, ctx.Err())
			canceled = nil
			closeEndpoints()
		}
	}
	closeEndpoints()
	if failure != nil && !normalPeerStreamTermination(failure) {
		errorreport.Current().CaptureFailure(ctx, "paperboatd", "peer_stream", "delivery", "native_private_failed", failure)
	}
}

func (s *Server) openConnections(writer http.ResponseWriter, request *http.Request, requestID string) {
	if request.Method != http.MethodGet {
		writer.Header().Set("Allow", http.MethodGet)
		writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "open connections method not allowed")
		return
	}
	if request.URL.RawQuery != "" || request.ContentLength != 0 || request.Header.Get("Content-Type") != "" {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "open connections request is invalid")
		return
	}
	current := liveconnections.Current()
	if s.config.WorkerOpenSSH != nil {
		workerCtx, cancel := context.WithTimeout(request.Context(), WorkerOpenSSHTimeout)
		worker, err := s.config.WorkerOpenSSH(workerCtx)
		cancel()
		if err == nil && worker > 0 {
			current.SSH += worker
		}
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	_ = json.NewEncoder(writer).Encode(OpenConnections{Schema: OpenConnectionsSchemaV1, SSH: current.SSH, Forwards: current.Forwards})
}

// busy answers GET /v1/local/busy for paperboatd's updater: true while a managed SSH stream (this host's own outgoing
// ones or the incoming ones the worker bridges), an access forward or a file transfer is in progress. An update restarts the host
// child and would end them.
// busy is GET /v1/local/busy: the login user and paperboatd (its updater) may ask, nobody else.
func (s *Server) busy(writer http.ResponseWriter, request *http.Request, requestID string, peer Peer) {
	if !s.ownsPeer(peer) && !peerIsRoot(peer) {
		writeError(writer, http.StatusForbidden, requestID, "permission_denied", "busy is for this account and the Paperboat service")
		return
	}
	if request.Method != http.MethodGet {
		writer.Header().Set("Allow", http.MethodGet)
		writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "busy method not allowed")
		return
	}
	if request.URL.RawQuery != "" || request.ContentLength != 0 || request.Header.Get("Content-Type") != "" {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "busy request is invalid")
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	_ = json.NewEncoder(writer).Encode(s.Busy(request.Context()))
}

var detachedTransfers atomic.Int64

func (s *Server) transfers() *atomic.Int64 {
	if s.activeTransfers == nil {
		return &detachedTransfers // a Server not made by NewServer (tests)
	}
	return s.activeTransfers
}

// recipeEnrollMaxBytes bounds the enroll body: a session and a recipe key.
const recipeEnrollMaxBytes = 16 << 10

// recipeEnroll is POST /v1/local/recipe/enroll: the login user's own host child, asked only by paperboatd (root; the
// same user in user mode). Another process of the login user could enroll the machine into its own account. The body
// holds a session and private keys: nothing here logs it.
func (s *Server) recipeEnroll(writer http.ResponseWriter, request *http.Request, requestID string, peer Peer) {
	if request.Method != http.MethodPost || request.URL.RawQuery != "" || request.Header.Get("Content-Type") != "application/json" || request.ContentLength < 0 || request.ContentLength > recipeEnrollMaxBytes {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "recipe enroll request is invalid")
		return
	}
	if !peerIsRoot(peer) {
		writeError(writer, http.StatusForbidden, requestID, "permission_denied", "recipe enrollment is for the Paperboat service")
		return
	}
	var value RecipeEnrollRequest
	if err := decodeStrictJSON(io.LimitReader(request.Body, recipeEnrollMaxBytes+1), &value); err != nil || !validRecipeEnrollRequest(value) {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_recipe_token", "recipe enroll request is invalid")
		return
	}
	if s.config.RecipeEnroll == nil {
		writeError(writer, http.StatusServiceUnavailable, requestID, "recipe_enroll_unavailable", "recipe enrollment is unavailable")
		return
	}
	result, err := s.config.RecipeEnroll(request.Context(), value)
	if err == nil && !validRecipeEnrollResult(result) {
		err = ErrInvalidResponse
	}
	if err != nil {
		s.recordCause(request.Context(), "recipe_enroll", err)
		var notKept *recipeenv.NotKeptError
		if errors.As(err, &notKept) {
			status, message := http.StatusServiceUnavailable, strings.Join(strings.Fields(notKept.Message), " ")
			if notKept.Refused {
				status = http.StatusConflict
			}
			if !safeText(message) {
				message = "recipe enrollment failed before this computer kept its sign-in"
			}
			writeError(writer, status, requestID, RecipeNotKeptCode, message)
			return
		}
		if writeServerRefusal(writer, requestID, err) {
			return
		}
		writeErrorReference(writer, http.StatusServiceUnavailable, requestID, "recipe_enroll_failed", "recipe enrollment failed", supportref.FromError(err))
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	_ = json.NewEncoder(writer).Encode(result)
}

// UpdateGatePath is the work-socket route paperboatd's updater and installer drain file transfers through.
const UpdateGatePath = "/v1/local/update-gate"

// UpdateGateNotReadyCode is the 503 code of a gate whose worker is not ready yet (hostdproto.ErrUpdateGateNotReady);
// a plain 503 "unavailable" means no worker runs at all.
const UpdateGateNotReadyCode = "update_gate_not_ready"

// UpdateGateDrainTimeoutCode is the 409 code of a drain whose transfers did not end in time (hostdproto.ErrUpdateGateDrainTimeout).
const UpdateGateDrainTimeoutCode = "update_gate_drain_timeout"

// maxUpdateGateRequest bounds one gate request body (the gate's own frame is far smaller).
const maxUpdateGateRequest = 8 << 10

// updateGate is POST /v1/local/update-gate: paperboatd (root) only, since it closes file-transfer admission.
func (s *Server) updateGate(writer http.ResponseWriter, request *http.Request, requestID string, peer Peer) {
	if !peerIsRoot(peer) {
		writeError(writer, http.StatusForbidden, requestID, "permission_denied", "the update gate is for the Paperboat service")
		return
	}
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", http.MethodPost)
		writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "update gate method not allowed")
		return
	}
	if s.config.UpdateGate == nil {
		writeError(writer, http.StatusServiceUnavailable, requestID, "unavailable", "no update gate runs here")
		return
	}
	body, err := io.ReadAll(io.LimitReader(request.Body, maxUpdateGateRequest+1))
	if err != nil || len(body) > maxUpdateGateRequest || request.URL.RawQuery != "" {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "update gate request is invalid")
		return
	}
	answer, err := s.config.UpdateGate(request.Context(), body)
	if errors.Is(err, os.ErrNotExist) { // no worker runs yet: nothing it serves can be drained
		writeError(writer, http.StatusServiceUnavailable, requestID, "unavailable", "the host has no worker running")
		return
	}
	if errors.Is(err, hostdproto.ErrUpdateGateNotReady) { // a handover is under way: the caller waits for it
		writeError(writer, http.StatusServiceUnavailable, requestID, UpdateGateNotReadyCode, err.Error())
		return
	}
	if errors.Is(err, hostdproto.ErrUpdateGateDrainTimeout) {
		writeError(writer, http.StatusConflict, requestID, UpdateGateDrainTimeoutCode, err.Error())
		return
	}
	if err != nil {
		writeError(writer, http.StatusConflict, requestID, "update_gate_refused", err.Error())
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	_, _ = writer.Write(answer)
}

// Busy is what GET /v1/local/busy answers.
func (s *Server) Busy(ctx context.Context) LocalBusy {
	ssh := liveconnections.Current().SSH
	if ssh == 0 && s.config.WorkerOpenSSH != nil {
		workerCtx, cancel := context.WithTimeout(ctx, WorkerOpenSSHTimeout)
		worker, err := s.config.WorkerOpenSSH(workerCtx)
		cancel()
		if err == nil && worker > 0 {
			ssh += worker
		}
	}
	if ssh > 0 {
		return LocalBusy{Busy: true, Reason: BusySSHStream}
	}
	// An open access forward (pb tunnel, private access) ends with the host child too (win-diff-3 F1a).
	if liveconnections.Current().Forwards > 0 {
		return LocalBusy{Busy: true, Reason: BusyForward}
	}
	transfers := s.transfers().Load()
	if transfers == 0 && s.config.HostFileTransfers != nil {
		if count, err := s.config.HostFileTransfers(ctx); err == nil && count > 0 {
			transfers = int64(count)
		}
	}
	if transfers > 0 {
		return LocalBusy{Busy: true, Reason: BusyFileTransfer}
	}
	return LocalBusy{}
}

func (s *Server) relayInventory(writer http.ResponseWriter, request *http.Request, requestID string) {
	if request.Method != http.MethodGet {
		writer.Header().Set("Allow", http.MethodGet)
		writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "relay inventory method not allowed")
		return
	}
	if request.URL.RawQuery != "" || request.ContentLength != 0 || request.Header.Get("Content-Type") != "" || s.config.RelayInventory == nil {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "relay inventory request is invalid")
		return
	}
	requestCtx, cancel := context.WithTimeout(request.Context(), 45*time.Second)
	defer cancel()
	inventory, err := s.config.RelayInventory(requestCtx)
	if err == nil {
		err = inventory.Validate()
	}
	if err != nil {
		errorreport.Current().CaptureFailure(requestCtx, "paperboatd", "relay", "local_gateway", "local_gateway_failed", err)
		writeError(writer, http.StatusServiceUnavailable, requestID, "relay_inventory_unavailable", "verified relay inventory is unavailable")
		return
	}
	encoded, err := json.Marshal(inventory)
	if err != nil || len(encoded) > maxJSONBytes {
		if err == nil {
			err = ErrInvalidResponse
		}
		errorreport.Current().CaptureFailure(requestCtx, "paperboatd", "relay", "local_gateway", "local_gateway_failed", err)
		writeError(writer, http.StatusServiceUnavailable, requestID, "relay_inventory_unavailable", "verified relay inventory is unavailable")
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	_, _ = writer.Write(append(encoded, '\n'))
}

func (s *Server) completions(writer http.ResponseWriter, request *http.Request, requestID string) {
	if request.Method != http.MethodGet {
		writer.Header().Set("Allow", http.MethodGet)
		writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "completion method not allowed")
		return
	}
	if request.URL.RawQuery != "" || request.ContentLength != 0 || request.Header.Get("Content-Type") != "" || s.config.Completions == nil {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "completion request is invalid")
		return
	}
	requestCtx, cancel := context.WithTimeout(request.Context(), s.config.Timeout)
	defer cancel()
	snapshot, err := s.config.Completions.Completions(requestCtx)
	if err == nil {
		err = snapshot.Validate()
	}
	if err != nil {
		errorreport.Current().CaptureFailure(requestCtx, "paperboatd", "status", "local_gateway", "local_gateway_failed", err)
		writeError(writer, http.StatusServiceUnavailable, requestID, "completion_unavailable", "completion inventory is unavailable")
		return
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil || len(encoded) > maxJSONBytes {
		if err == nil {
			err = ErrInvalidResponse
		}
		errorreport.Current().CaptureFailure(requestCtx, "paperboatd", "status", "local_gateway", "local_gateway_failed", err)
		writeError(writer, http.StatusServiceUnavailable, requestID, "completion_unavailable", "completion inventory is unavailable")
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	_, _ = writer.Write(append(encoded, '\n'))
}

func (s *Server) observeTransport(writer http.ResponseWriter, request *http.Request, requestID string, peer Peer) {
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", http.MethodPost)
		writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "transport observation method not allowed")
		return
	}
	if request.URL.RawQuery != "" || request.Header.Get("Content-Type") != "application/json" || request.ContentLength < 0 || request.ContentLength > maxJSONBytes || s.config.Observations == nil {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "transport observation request is invalid")
		return
	}
	requestCtx, cancel := context.WithTimeout(request.Context(), s.config.Timeout)
	defer cancel()
	var observation TransportObservation
	if err := decodeStrictJSON(io.LimitReader(request.Body, maxJSONBytes+1), &observation); err != nil || observation.Validate() != nil {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_observation", "transport observation is invalid")
		return
	}
	if err := s.config.Observations.PublishObservation(requestCtx, peer, observation); err != nil {
		if errors.Is(err, ErrStaleObservation) {
			writeError(writer, http.StatusConflict, requestID, "stale_observation", "transport observation is stale")
			return
		}
		if errors.Is(err, ErrObservationLimit) {
			writeError(writer, http.StatusTooManyRequests, requestID, "observation_limit", "transport observation capacity is exhausted")
			return
		}
		writeError(writer, http.StatusServiceUnavailable, requestID, "observation_unavailable", "transport observation could not be committed")
		errorreport.Current().CaptureFailure(requestCtx, "paperboatd", "runtime_observation", "local_gateway", "local_gateway_failed", err)
		return
	}
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	writer.WriteHeader(http.StatusNoContent)
}

func (s *Server) watch(writer http.ResponseWriter, request *http.Request, requestID string) {
	if request.Method != http.MethodGet {
		writer.Header().Set("Allow", http.MethodGet)
		writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "local API method not allowed")
		return
	}
	if request.ContentLength != 0 || request.Header.Get("Content-Type") != "" || request.Header.Get("Accept") != "application/x-ndjson" {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "watch request is invalid")
		return
	}
	values := request.URL.Query()
	afterValues, ok := values["after"]
	if !ok || len(afterValues) != 1 || len(values) != 1 {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "watch cursor is required")
		return
	}
	after, err := strconv.ParseUint(afterValues[0], 10, 64)
	if err != nil {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "watch cursor is invalid")
		return
	}
	watcher, ok := s.config.Source.(SnapshotWatcher)
	if !ok {
		writeError(writer, http.StatusNotImplemented, requestID, "capability_required", "snapshot watch is unavailable")
		return
	}
	flusher, ok := writer.(http.Flusher)
	if !ok {
		writeError(writer, http.StatusInternalServerError, requestID, "stream_unavailable", "snapshot watch stream is unavailable")
		return
	}
	watchCtx, cancel := context.WithTimeout(request.Context(), s.config.WatchDuration)
	defer cancel()
	writer.Header().Set("Content-Type", "application/x-ndjson")
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	writer.WriteHeader(http.StatusOK)
	flusher.Flush()
	for count := 0; count < s.config.MaxWatchEvents; count++ {
		snapshot, err := watcher.Watch(watchCtx, after)
		if err != nil {
			if err != context.Canceled && err != context.DeadlineExceeded {
				errorreport.Current().CaptureFailure(watchCtx, "paperboatd", "status", "local_gateway", "local_gateway_failed", err)
			}
			return
		}
		if err := snapshot.Validate(); err != nil {
			errorreport.Current().CaptureFailure(watchCtx, "paperboatd", "status", "local_gateway", "local_gateway_failed", err)
			return
		}
		if snapshot.Generation <= after {
			errorreport.Current().CaptureFailure(watchCtx, "paperboatd", "status", "local_gateway", "local_gateway_failed", ErrInvalidResponse)
			return
		}
		event := StatusEvent{Schema: StatusEventSchemaV1, Snapshot: snapshot}
		encoded, err := json.Marshal(event)
		if err != nil || len(encoded) > maxSnapshotBytes {
			if err == nil {
				err = ErrInvalidResponse
			}
			errorreport.Current().CaptureFailure(watchCtx, "paperboatd", "status", "local_gateway", "local_gateway_failed", err)
			return
		}
		if _, err := writer.Write(append(encoded, '\n')); err != nil {
			errorreport.Current().ObserveFailure(watchCtx, "paperboatd", "status", "delivery", "local_gateway_failed", err)
			return
		}
		flusher.Flush()
		after = snapshot.Generation
	}
}

func writeError(writer http.ResponseWriter, status int, requestID, code, message string) {
	writeErrorReference(writer, status, requestID, code, message, "")
}

// writeErrorReference is writeError for a failure whose error may carry the reference another producer recorded it
// under (a server's answer, supportref.FromError): pb shows and reports that one instead of its own; "" when none.
func writeErrorReference(writer http.ResponseWriter, status int, requestID, code, message, reference string) {
	message = FitText(message)
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(struct {
		Schema    string `json:"schema"`
		Code      string `json:"code"`
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
		Reference string `json:"support_reference,omitempty"`
	}{ProtocolV1, code, message, requestID, reference})
}

func localRequestID() string {
	return "request_" + uuid.NewString()
}

func validRequestID(value string) bool {
	return safeValue(value)
}

// Shutdown is retryable only when the returned failure contains cancellation
// leaves exclusively. An inner refusal or uncertain mutation remains decisive.
func onlyServiceCancellation(err error) bool {
	pending := []error{err}
	for visited := 0; len(pending) != 0; visited++ {
		if visited >= 16 {
			return false
		}
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if current == nil {
			return false
		}
		switch e := current.(type) {
		case interface{ Unwrap() []error }:
			children := e.Unwrap()
			if len(children) == 0 {
				return false
			}
			pending = append(pending, children...)
		case interface{ Unwrap() error }:
			pending = append(pending, e.Unwrap())
		default:
			if !reflect.TypeOf(current).Comparable() {
				return false
			}
			if current != context.Canceled && current != errLocalServiceStopping {
				return false
			}
		}
	}
	return err != nil
}

func (s *Server) recordCause(ctx context.Context, operation string, err error) {
	if s.config.RecordCause != nil && err != nil {
		s.config.RecordCause(operation, supportref.FromContext(ctx), err)
	}
}

// writeCredentialExpired answers a credential already past its server-clock expiry with its own code,
// so the user is told the access expired (and the clock offset) instead of "request is invalid".
func writeCredentialExpired(writer http.ResponseWriter, requestID string, err error) bool {
	var expired CredentialExpiredError
	if !errors.As(err, &expired) {
		return false
	}
	writeError(writer, http.StatusUnauthorized, requestID, "credential_expired", expired.Error())
	return true
}

// recordPeerStreamStep records that a peer stream request reached the daemon and when it was upgraded, so a stream that
// never opened is provable from the daemon's events. One event per step per request: bounded, off the data path.
func recordPeerStreamStep(ctx context.Context, step string, value PeerStreamRequest, took time.Duration) {
	recorder := diagnostics.FromContext(ctx)
	if recorder == nil {
		return
	}
	fields := map[string]string{"step": step, "component": value.Consumer}
	if value.OperationID != "" && len(value.OperationID) <= 128 {
		fields["operation"] = value.OperationID
	}
	if step == "upgraded" {
		fields["duration_ms"] = strconv.FormatInt(took.Milliseconds(), 10)
	}
	_ = recorder.RecordWithSupportReference("peer_stream", step, "info", supportref.FromContext(ctx), fields)
}

// peerReconnectRequired reports a peer connection that closed or was lost (the target restarted or updated). The caller
// answers peer_transport_unavailable and the CLI reconnects, so it is not reported as a fault (GlitchTip GO-6M).
func peerReconnectRequired(err error) bool {
	var reconnect interface{ ReconnectRequired() bool }
	return errors.As(err, &reconnect) && reconnect.ReconnectRequired()
}
