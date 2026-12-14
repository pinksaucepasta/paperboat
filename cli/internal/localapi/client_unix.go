package localapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

var ErrTransportUnavailable = errors.New("local API transport unavailable")

func localDialFailure(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrPermission) {
		return err
	}
	return errors.Join(ErrTransportUnavailable, err)
}

type FileTransferLease struct {
	Handle    string
	control   net.Conn
	client    *Client
	transport *http.Transport
	once      sync.Once
	err       error
}

func (l *FileTransferLease) OpenTransferStream(ctx context.Context) (net.Conn, error) {
	if l == nil || l.client == nil || !safeValue(l.Handle) {
		return nil, net.ErrClosed
	}
	return l.client.OpenFileTransferStream(ctx, l.Handle)
}

func (l *FileTransferLease) RoundTrip(request *http.Request) (*http.Response, error) {
	if l == nil || l.transport == nil {
		return nil, net.ErrClosed
	}
	return l.transport.RoundTrip(request)
}

func (l *FileTransferLease) CloseIdleConnections() {
	if l != nil && l.transport != nil {
		l.transport.CloseIdleConnections()
	}
}

func (l *FileTransferLease) Close() error {
	if l == nil {
		return nil
	}
	l.once.Do(func() {
		if l.transport != nil {
			l.transport.CloseIdleConnections()
		}
		if l.control != nil {
			l.err = l.control.Close()
		}
	})
	return l.err
}

type Client struct {
	http    *http.Client
	timeout time.Duration
	socket  string
	dialer  func(context.Context) (net.Conn, error) // the HTTP transport's dial, also used for streams
}

type supportReferenceTransport struct{ base http.RoundTripper }

func (t supportReferenceTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	diagnostics.ReconnectHeaders(request.Context(), request.Header)
	if reference := supportref.FromContext(request.Context()); reference != "" {
		request.Header.Set(supportref.Header, reference)
	}
	return t.base.RoundTrip(request)
}

func (c *Client) Watch(ctx context.Context, after uint64) (<-chan Snapshot, <-chan error) {
	updates := make(chan Snapshot, 1)
	errorsOut := make(chan error, 1)
	go func() {
		defer safego.Report()
		defer close(updates)
		defer close(errorsOut)
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://paperboat.local/v1/watch?after="+strconv.FormatUint(after, 10), nil)
		if err != nil {
			errorsOut <- err
			return
		}
		request.Header.Set("Accept", "application/x-ndjson")
		request.Header.Set("X-Paperboat-Request-ID", localRequestID())
		response, err := c.http.Do(request)
		if err != nil {
			errorsOut <- err
			return
		}
		defer response.Body.Close()
		if response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
			errorsOut <- ErrVersionMismatch
			return
		}
		if response.StatusCode != http.StatusOK {
			errorsOut <- decodeRemoteError(response)
			return
		}
		if response.Header.Get("Content-Type") != "application/x-ndjson" {
			errorsOut <- ErrInvalidResponse
			return
		}
		scanner := bufio.NewScanner(response.Body)
		scanner.Buffer(make([]byte, 64<<10), maxSnapshotBytes+1)
		cursor := after
		for scanner.Scan() {
			var event StatusEvent
			if err := decodeStrictJSON(bytes.NewReader(scanner.Bytes()), &event); err != nil || event.Schema != StatusEventSchemaV1 || event.Snapshot.Validate() != nil || event.Snapshot.Generation <= cursor {
				errorsOut <- ErrInvalidResponse
				return
			}
			cursor = event.Snapshot.Generation
			select {
			case updates <- cloneSnapshot(event.Snapshot):
			case <-ctx.Done():
				errorsOut <- ctx.Err()
				return
			}
		}
		if err := scanner.Err(); err != nil {
			errorsOut <- err
			return
		}
		errorsOut <- io.EOF
	}()
	return updates, errorsOut
}

func newClient(socketPath string, timeout time.Duration) *Client {
	return newClientWithDial(socketPath, timeout, func(ctx context.Context) (net.Conn, error) {
		return dialLocal(ctx, socketPath, timeout)
	})
}

func newClientWithDial(socketPath string, timeout time.Duration, dial func(context.Context) (net.Conn, error)) *Client {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		connection, err := dial(ctx)
		return connection, localDialFailure(err) // a daemon that is not listening is ErrTransportUnavailable for every request, not only streams
	}, DisableCompression: true, MaxConnsPerHost: 4, MaxIdleConnsPerHost: 4, IdleConnTimeout: timeout}
	return &Client{http: &http.Client{Transport: supportReferenceTransport{base: transport}}, timeout: timeout, socket: socketPath, dialer: dial}
}

func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	if c == nil {
		return nil, net.ErrClosed
	}
	return c.dialer(ctx)
}

// OpenPeerStream upgrades one authenticated local Unix HTTP request into a
// full-duplex byte stream owned by the daemon's peer transport manager.
func (c *Client) OpenPeerStream(ctx context.Context, value PeerStreamRequest) (net.Conn, error) {
	if c == nil || ctx == nil || value.ValidatePending(serverclock.Now().UTC()) != nil {
		return nil, ErrInvalidConfig
	}
	body, err := json.Marshal(value)
	if err != nil || len(body) > maxJSONBytes {
		return nil, ErrInvalidConfig
	}
	connection, err := c.dial(ctx)
	if err != nil {
		return nil, localDialFailure(err)
	}
	stopWatching := watchStreamSetup(ctx, connection)
	defer stopWatching()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://paperboat.local/v1/peer-streams", bytes.NewReader(body))
	if err != nil {
		_ = connection.Close()
		return nil, streamSetupFailure(ctx, err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	if reference := supportref.FromContext(ctx); reference != "" {
		request.Header.Set(supportref.Header, reference)
	}
	diagnostics.ReconnectHeaders(ctx, request.Header)
	request.Header.Set("Connection", "close")
	if err := request.Write(connection); err != nil {
		_ = connection.Close()
		return nil, streamSetupFailure(ctx, err)
	}
	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, request)
	if err != nil {
		_ = connection.Close()
		return nil, streamSetupFailure(ctx, err)
	}
	if response.StatusCode != http.StatusOK || response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return nil, decodeRemoteError(response)
		}
		return nil, ErrVersionMismatch
	}
	return &peerStreamConn{Conn: connection, reader: response.Body}, nil
}

func (c *Client) PrepareFileTransfer(ctx context.Context, value FileTransferRequest) (*FileTransferLease, error) {
	if c == nil || ctx == nil || value.Validate(serverclock.Now().UTC()) != nil {
		return nil, ErrInvalidConfig
	}
	body, err := json.Marshal(value)
	if err != nil || len(body) > maxJSONBytes {
		return nil, ErrInvalidConfig
	}
	connection, err := c.dial(ctx)
	if err != nil {
		return nil, localDialFailure(err)
	}
	stopWatching := watchStreamSetup(ctx, connection)
	defer stopWatching()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://paperboat.local/v1/file-transfers", bytes.NewReader(body))
	if err != nil {
		_ = connection.Close()
		return nil, streamSetupFailure(ctx, err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	if reference := supportref.FromContext(ctx); reference != "" {
		request.Header.Set(supportref.Header, reference)
	}
	request.Header.Set("Connection", "close")
	if err := request.Write(connection); err != nil {
		_ = connection.Close()
		return nil, streamSetupFailure(ctx, err)
	}
	response, err := http.ReadResponse(bufio.NewReader(connection), request)
	if err != nil {
		_ = connection.Close()
		return nil, streamSetupFailure(ctx, err)
	}
	if response.StatusCode != http.StatusOK || response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		defer response.Body.Close()
		_ = connection.Close()
		if response.StatusCode != http.StatusOK {
			return nil, decodeRemoteError(response)
		}
		return nil, ErrVersionMismatch
	}
	handle := response.Header.Get("X-Paperboat-Transfer-Handle")
	if !safeValue(handle) {
		_ = response.Body.Close()
		_ = connection.Close()
		return nil, ErrInvalidResponse
	}
	lease := &FileTransferLease{Handle: handle, control: connection, client: c}
	lease.transport = &http.Transport{
		Proxy:                 nil,
		ForceAttemptHTTP2:     false,
		MaxConnsPerHost:       2,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: 3 * time.Second,
		DialTLSContext: func(streamCtx context.Context, _, _ string) (net.Conn, error) {
			return c.OpenFileTransferStream(streamCtx, handle)
		},
	}
	return lease, nil
}

func (c *Client) OpenFileTransferStream(ctx context.Context, handle string) (net.Conn, error) {
	if c == nil || ctx == nil || !safeValue(handle) {
		return nil, ErrInvalidConfig
	}
	connection, err := c.dial(ctx)
	if err != nil {
		return nil, localDialFailure(err)
	}
	stopWatching := watchStreamSetup(ctx, connection)
	defer stopWatching()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://paperboat.local/v1/file-transfer-streams", nil)
	if err != nil {
		_ = connection.Close()
		return nil, streamSetupFailure(ctx, err)
	}
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	if reference := supportref.FromContext(ctx); reference != "" {
		request.Header.Set(supportref.Header, reference)
	}
	request.Header.Set("X-Paperboat-Transfer-Handle", handle)
	request.Header.Set("Connection", "close")
	if err := request.Write(connection); err != nil {
		_ = connection.Close()
		return nil, streamSetupFailure(ctx, err)
	}
	response, err := http.ReadResponse(bufio.NewReader(connection), request)
	if err != nil {
		_ = connection.Close()
		return nil, streamSetupFailure(ctx, err)
	}
	if response.StatusCode != http.StatusOK || response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		defer response.Body.Close()
		_ = connection.Close()
		if response.StatusCode != http.StatusOK {
			return nil, decodeRemoteError(response)
		}
		return nil, ErrVersionMismatch
	}
	return &peerStreamConn{Conn: connection, reader: response.Body}, nil
}

func streamSetupFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return errors.Join(ctx.Err(), err)
	}
	return err
}

// Only setup borrows the caller's lifetime. Join an in-flight close before
// returning so no cancellation worker survives ownership of the upgraded stream.
func watchStreamSetup(ctx context.Context, connection net.Conn) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		_ = connection.Close()
	})
	return func() {
		if !stop() {
			<-done
		}
	}
}

type peerStreamConn struct {
	net.Conn
	reader io.ReadCloser
}

func (c *peerStreamConn) Read(value []byte) (int, error) { return c.reader.Read(value) }
func (c *peerStreamConn) Close() error                   { return errors.Join(c.Conn.Close(), c.reader.Close()) }
func (c *peerStreamConn) CloseWrite() error {
	if closer, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return closer.CloseWrite()
	}
	return net.ErrClosed
}

// snapshotTimeoutFloor is the least time a snapshot request gets, whatever the client's (often 1-2 s dial) timeout:
// the daemon answers from memory in milliseconds, so this only ends a daemon that accepted the request and never
// answered, which used to hang pb status and the updater's probe for good (issue #141). Like Tailscale's
// LocalClient, a caller's own shorter deadline still applies.
var snapshotTimeoutFloor = 10 * time.Second // a variable for tests

// ErrDaemonNotAnswering is a local daemon that accepted a request but did not answer in time.
var ErrDaemonNotAnswering = errors.New("the Paperboat daemon did not answer in time; run `pb doctor`")

func (c *Client) Snapshot(ctx context.Context) (Snapshot, error) {
	requestCtx, cancel := context.WithTimeout(ctx, max(c.timeout, snapshotTimeoutFloor))
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, "http://paperboat.local/v1/snapshot", nil)
	if err != nil {
		return Snapshot{}, err
	}
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	response, err := c.http.Do(request)
	// Only this request's own deadline means the daemon stopped answering; a caller's deadline or cancellation stays itself.
	notAnswering := func() bool { return ctx.Err() == nil && errors.Is(requestCtx.Err(), context.DeadlineExceeded) }
	if err != nil {
		if notAnswering() {
			return Snapshot{}, errors.Join(ErrDaemonNotAnswering, err)
		}
		return Snapshot{}, err
	}
	defer response.Body.Close()
	if response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		return Snapshot{}, ErrVersionMismatch
	}
	limited := io.LimitReader(response.Body, maxSnapshotBytes+1)
	if response.StatusCode != http.StatusOK {
		return Snapshot{}, decodeRemoteErrorReader(response.StatusCode, limited)
	}
	if response.Header.Get("Content-Type") != "application/json" {
		return Snapshot{}, ErrInvalidResponse
	}
	var snapshot Snapshot
	if err := decodeStrictJSON(limited, &snapshot); err != nil || snapshot.Validate() != nil {
		if err != nil && notAnswering() { // headers came, the body stalled
			return Snapshot{}, errors.Join(ErrDaemonNotAnswering, err)
		}
		return Snapshot{}, ErrInvalidResponse
	}
	return snapshot, nil
}

func (c *Client) Completions(ctx context.Context) (CompletionSnapshot, error) {
	requestCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, "http://paperboat.local/v1/completions", nil)
	if err != nil {
		return CompletionSnapshot{}, err
	}
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	response, err := c.http.Do(request)
	if err != nil {
		return CompletionSnapshot{}, err
	}
	defer response.Body.Close()
	if response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		return CompletionSnapshot{}, ErrVersionMismatch
	}
	limited := io.LimitReader(response.Body, maxJSONBytes+1)
	if response.StatusCode != http.StatusOK {
		return CompletionSnapshot{}, decodeRemoteErrorReader(response.StatusCode, limited)
	}
	if response.Header.Get("Content-Type") != "application/json" {
		return CompletionSnapshot{}, ErrInvalidResponse
	}
	var snapshot CompletionSnapshot
	if err := decodeStrictJSON(limited, &snapshot); err != nil || snapshot.Validate() != nil {
		return CompletionSnapshot{}, ErrInvalidResponse
	}
	return snapshot, nil
}

func (c *Client) Diagnostics(ctx context.Context) (DiagnosticSnapshot, error) {
	var snapshot DiagnosticSnapshot
	if err := c.getJSON(ctx, "/v1/diagnostics", &snapshot); err != nil {
		return DiagnosticSnapshot{}, err
	}
	if snapshot.Validate() != nil {
		return DiagnosticSnapshot{}, ErrInvalidResponse
	}
	return snapshot, nil
}

func (c *Client) RecordBugreportMarker(ctx context.Context, phase string) error {
	marker := BugreportMarker{Schema: BugreportMarkerSchemaV1, Phase: phase}
	if marker.Validate() != nil {
		return ErrInvalidConfig
	}
	body, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	requestCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, "http://paperboat.local/v1/diagnostics/bugreport-marker", bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		return ErrVersionMismatch
	}
	if response.StatusCode != http.StatusNoContent {
		return decodeRemoteError(response)
	}
	return nil
}

func (c *Client) CreateBugreport(ctx context.Context) (diagnostics.Bundle, error) {
	requestCtx, cancel := context.WithTimeout(ctx, bugreportTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, "http://paperboat.local/v1/bugreports", nil)
	if err != nil {
		return diagnostics.Bundle{}, err
	}
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	response, err := c.http.Do(request)
	if err != nil {
		return diagnostics.Bundle{}, err
	}
	defer response.Body.Close()
	if response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		return diagnostics.Bundle{}, ErrVersionMismatch
	}
	limited := io.LimitReader(response.Body, maxJSONBytes+1)
	if response.StatusCode != http.StatusOK {
		return diagnostics.Bundle{}, decodeRemoteErrorReader(response.StatusCode, limited)
	}
	if response.Header.Get("Content-Type") != "application/json" {
		return diagnostics.Bundle{}, ErrInvalidResponse
	}
	var bundle diagnostics.Bundle
	if err := decodeStrictJSON(limited, &bundle); err != nil || bundle.Validate() != nil {
		return diagnostics.Bundle{}, ErrInvalidResponse
	}
	return bundle, nil
}

// ReportingDrops is what this machine's services dropped since each started. A daemon from before the route answers
// an error.
func (c *Client) ReportingDrops(ctx context.Context) (procdiag.Report, error) {
	requestCtx, cancel := context.WithTimeout(ctx, reportingDropsTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, "http://paperboat.local/v1/reporting-drops", nil)
	if err != nil {
		return procdiag.Report{}, err
	}
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	response, err := c.http.Do(request)
	if err != nil {
		return procdiag.Report{}, err
	}
	defer response.Body.Close()
	if response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		return procdiag.Report{}, ErrVersionMismatch
	}
	limited := io.LimitReader(response.Body, maxJSONBytes+1)
	if response.StatusCode != http.StatusOK {
		return procdiag.Report{}, decodeRemoteErrorReader(response.StatusCode, limited)
	}
	var report procdiag.Report
	if response.Header.Get("Content-Type") != "application/json" || decodeStrictJSON(limited, &report) != nil {
		return procdiag.Report{}, ErrInvalidResponse
	}
	return report, nil
}

// HandOffReports gives the daemon the error-reporting envelopes this process would post at exit. An error means the
// daemon did not take them; the caller sends them itself. The whole call, dial included, is ReportingHandoffTimeout.
func (c *Client) HandOffReports(ctx context.Context, envelopes [][]byte) error {
	handoff := ReportingHandoff{Schema: ReportingHandoffSchemaV1, Envelopes: envelopes}
	if handoff.Validate() != nil {
		return ErrInvalidConfig
	}
	body, err := json.Marshal(handoff)
	if err != nil || len(body) > maxHandoffRequestBytes {
		return ErrInvalidConfig
	}
	requestCtx, cancel := context.WithTimeout(ctx, ReportingHandoffTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, "http://paperboat.local/v1/reporting-handoff", bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		return ErrVersionMismatch
	}
	if response.StatusCode != http.StatusNoContent {
		return decodeRemoteError(response)
	}
	return nil
}

// reportingDropsTimeout is above the second the daemon waits for hostd and the worker.
const reportingDropsTimeout = 3 * time.Second

func (c *Client) ProbePeer(ctx context.Context, value PeerStreamRequest) (PeerProbeResult, error) {
	var result PeerProbeResult
	if c == nil || ctx == nil || value.Consumer != "health_probe" || value.Validate(serverclock.Now().UTC()) != nil {
		return result, ErrInvalidConfig
	}
	body, err := json.Marshal(value)
	if err != nil || len(body) > maxJSONBytes {
		return result, ErrInvalidConfig
	}
	requestCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, "http://paperboat.local/v1/peer-probes", bytes.NewReader(body))
	if err != nil {
		return result, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	response, err := c.http.Do(request)
	if err != nil {
		return result, err
	}
	defer response.Body.Close()
	if response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		return result, ErrVersionMismatch
	}
	if response.StatusCode != http.StatusOK {
		return result, decodeRemoteError(response)
	}
	if response.Header.Get("Content-Type") != "application/json" || decodeStrictJSON(io.LimitReader(response.Body, maxJSONBytes+1), &result) != nil || !validNativeProbePath(result.Path) || result.RTTNanoseconds < 0 {
		return PeerProbeResult{}, ErrInvalidResponse
	}
	return result, nil
}

// InspectorRequest sends one inspector call through the daemon, which owns the native peer
// session for this identity.
func (c *Client) InspectorRequest(ctx context.Context, value InspectorRequest) (InspectorResult, error) {
	var result InspectorResult
	if c == nil || ctx == nil || value.Grant == "" || !strings.HasPrefix(value.Path, "/v1/inspector/") {
		return result, ErrInvalidConfig
	}
	body, err := json.Marshal(value)
	if err != nil || len(body) > maxJSONBytes {
		return result, ErrInvalidConfig
	}
	deadline := 50 * time.Second
	if c.timeout > deadline {
		deadline = c.timeout
	}
	requestCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, "http://paperboat.local/v1/inspector-requests", bytes.NewReader(body))
	if err != nil {
		return result, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	response, err := c.http.Do(request)
	if err != nil {
		return result, err
	}
	defer response.Body.Close()
	if response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		return result, ErrVersionMismatch
	}
	if response.StatusCode != http.StatusOK {
		return result, decodeRemoteError(response)
	}
	if response.Header.Get("Content-Type") != "application/json" || decodeStrictJSON(io.LimitReader(response.Body, maxInspectorResponseBytes+1), &result) != nil || result.Status < 100 || result.Status > 599 || len(result.Payload) > 2<<20 {
		return InspectorResult{}, ErrInvalidResponse
	}
	return result, nil
}

func (c *Client) getJSON(ctx context.Context, path string, destination any) error {
	requestCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, "http://paperboat.local"+path, nil)
	if err != nil {
		return err
	}
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		return ErrVersionMismatch
	}
	limited := io.LimitReader(response.Body, maxJSONBytes+1)
	if response.StatusCode != http.StatusOK {
		return decodeRemoteErrorReader(response.StatusCode, limited)
	}
	if response.Header.Get("Content-Type") != "application/json" || decodeStrictJSON(limited, destination) != nil {
		return ErrInvalidResponse
	}
	return nil
}

func (c *Client) RelayInventory(ctx context.Context) (RelayInventory, error) {
	var inventory RelayInventory
	if err := c.getJSON(ctx, "/v1/relay-inventory", &inventory); err != nil {
		return RelayInventory{}, err
	}
	if inventory.Validate() != nil {
		return RelayInventory{}, ErrInvalidResponse
	}
	return inventory, nil
}

// OpenConnections reports the SSH-family streams and access forwards the daemon carries now. An
// older daemon does not know the route and answers not_found.
func (c *Client) OpenConnections(ctx context.Context) (OpenConnections, error) {
	var result OpenConnections
	if err := c.getJSON(ctx, "/v1/connections", &result); err != nil {
		return OpenConnections{}, err
	}
	if result.Schema != OpenConnectionsSchemaV1 || result.SSH < 0 || result.Forwards < 0 {
		return OpenConnections{}, ErrInvalidResponse
	}
	return result, nil
}

// Busy asks the host child whether an SSH stream or a file transfer is in progress (paperboatd's updater waits).
func (c *Client) Busy(ctx context.Context) (LocalBusy, error) {
	var result LocalBusy
	if err := c.getJSON(ctx, "/v1/local/busy", &result); err != nil {
		return LocalBusy{}, err
	}
	if result.Busy != (result.Reason != "") || result.Reason != "" && result.Reason != BusySSHStream && result.Reason != BusyForward && result.Reason != BusyFileTransfer {
		return LocalBusy{}, ErrInvalidResponse
	}
	return result, nil
}

// RecipeEnroll asks the host child to enroll this machine with the recipe session and root's recipe key (paperboatd's
// recipeenv Enroll). The enroll limit bounds it, not the client's short timeout. The answer's unknown fields are ignored.
func (c *Client) RecipeEnroll(ctx context.Context, value RecipeEnrollRequest) (RecipeEnrollResult, error) {
	if !validRecipeEnrollRequest(value) {
		return RecipeEnrollResult{}, ErrInvalidConfig
	}
	body, err := json.Marshal(value)
	if err != nil || len(body) > recipeEnrollMaxBytes {
		return RecipeEnrollResult{}, ErrInvalidConfig
	}
	ctx, cancel := context.WithTimeout(ctx, adminapi.RecipeEnrollLimit+recipeEnrollAnswerSlack)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://paperboat.local/v1/local/recipe/enroll", bytes.NewReader(body))
	if err != nil {
		return RecipeEnrollResult{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	response, err := c.http.Do(request)
	if err != nil {
		return RecipeEnrollResult{}, err
	}
	defer response.Body.Close()
	if response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		return RecipeEnrollResult{}, ErrVersionMismatch
	}
	limited := io.LimitReader(response.Body, maxJSONBytes+1)
	if response.StatusCode != http.StatusOK {
		err := decodeRemoteErrorReader(response.StatusCode, limited)
		var remote *RemoteError
		if errors.As(err, &remote) && remote.Code == RecipeNotKeptCode {
			return RecipeEnrollResult{}, &recipeenv.NotKeptError{Message: remote.Message, Refused: remote.StatusCode == http.StatusConflict}
		}
		return RecipeEnrollResult{}, err
	}
	var result RecipeEnrollResult
	if response.Header.Get("Content-Type") != "application/json" || json.NewDecoder(limited).Decode(&result) != nil || !validRecipeEnrollResult(result) {
		return RecipeEnrollResult{}, ErrInvalidResponse
	}
	return result, nil
}

func (c *Client) PublishTransportObservation(ctx context.Context, observation TransportObservation) error {
	if observation.Validate() != nil {
		return ErrInvalidConfig
	}
	body, err := json.Marshal(observation)
	if err != nil || len(body) > maxJSONBytes {
		return ErrInvalidConfig
	}
	requestCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, "http://paperboat.local/v1/observations/transport", bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		return ErrVersionMismatch
	}
	if response.StatusCode != http.StatusNoContent {
		return decodeRemoteError(response)
	}
	if response.ContentLength > 0 {
		return ErrInvalidResponse
	}
	return nil
}

func decodeRemoteError(response *http.Response) error {
	return decodeRemoteErrorReader(response.StatusCode, io.LimitReader(response.Body, maxJSONBytes+1))
}

// RemoteError preserves the server diagnostic while retaining a stable code.
type RemoteError struct {
	StatusCode int
	Code       string
	Message    string
	RequestID  string
	cause      error
}

func (e *RemoteError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Message == "" || e.Message == e.Code {
		return e.Code
	}
	return e.Code + ": " + e.Message
}

func (e *RemoteError) Unwrap() error { return e.cause }
func (e *RemoteError) DiagnosticStatus() int {
	if e == nil {
		return 0
	}
	return e.StatusCode
}

func decodeRemoteErrorReader(status int, reader io.Reader) error {
	var remote struct {
		Schema    string `json:"schema"`
		Code      string `json:"code"`
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
	}
	if decodeStrictJSON(reader, &remote) != nil || remote.Schema != ProtocolV1 || !safeValue(remote.Code) || !safeText(remote.Message) || !validRequestID(remote.RequestID) {
		return ErrInvalidResponse
	}
	var cause error
	if status == http.StatusForbidden {
		cause = ErrPermission
	}
	if remote.Code == "deadline_exceeded" {
		cause = context.DeadlineExceeded
	}
	if remote.Code == "stale_observation" {
		cause = ErrStaleObservation
	}
	if remote.Code == "observation_limit" {
		cause = ErrObservationLimit
	}
	if remote.Code == "exec_start_uncertain" {
		cause = ErrExecStartUncertain
	}
	return &RemoteError{StatusCode: status, Code: remote.Code, Message: remote.Message, RequestID: remote.RequestID, cause: cause}
}

func decodeStrictJSON(reader io.Reader, target any) error {
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return ErrInvalidResponse
	}
	return nil
}

func (t supportReferenceTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
