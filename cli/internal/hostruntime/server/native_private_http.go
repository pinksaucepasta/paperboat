package server

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync/atomic"

	"github.com/pinksaucepasta/paperboat/shared/admission"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"

	"net/url"

	"github.com/pinksaucepasta/paperboat/cli/internal/inspector"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/quic-go/quic-go/http3"
)

// ServeNativePrivateHTTP3 hands one authenticated preview-class native
// session exclusively to HTTP/3 and forwards exactly one CONNECT request.
// Retrying or replaying an HTTP request is intentionally left to the caller.
func ServeNativePrivateHTTP3(ctx context.Context, session *native.Session, authorize func(context.Context, streamauth.Header) (string, error), current NativePrivateTCPCurrent, dial NativePrivateTCPDial, captureStore *inspector.Store) error {
	if dial == nil {
		return ErrNativePrivateBinding
	}
	return ServeNativePrivateHTTP3WithBindingDial(ctx, session, authorize, current, func(ctx context.Context, binding nativeprivate.Binding) (net.Conn, error) {
		return dial(ctx, "tcp", binding.TargetAddress)
	}, captureStore)
}

// ServeNativePrivateHTTP3WithBindingDial keeps the canonical authorized binding
// intact when its origin is owned by a different local runtime process.
func ServeNativePrivateHTTP3WithBindingDial(ctx context.Context, session *native.Session, authorize func(context.Context, streamauth.Header) (string, error), current NativePrivateTCPCurrent, dial func(context.Context, nativeprivate.Binding) (net.Conn, error), captureStore *inspector.Store) error {

	if ctx == nil || session == nil || authorize == nil || current == nil || dial == nil {
		return ErrNativePrivateBinding
	}
	connection, err := session.HTTP3Connection()
	if err != nil {
		return classifyNativePrivateFailure("stream_open", "native_private_failed", err)
	}
	server := &http3.Server{Handler: nativePrivateHTTP3Handler(session, authorize, current, dial, captureStore)}
	err = server.ServeQUICConn(connection)
	if expectedNativePrivateTermination(err) {
		return nil
	}
	return classifyNativePrivateFailure("lifecycle", "native_private_failed", err)
}

// nativePrivateHTTP3Session is what the CONNECT handler uses of its native session.
type nativePrivateHTTP3Session interface {
	AuthorizeHTTP3(context.Context, streamauth.Header, func(context.Context, streamauth.Header) (string, error)) error
	MeterIncoming(net.Conn, streamauth.Header, string, bool) net.Conn
	Deny(streamauth.Header, string)
}

// nativePrivateHTTP3Handler serves the one CONNECT request of a private HTTP/3 association; every access refusal is
// one flow-log denial (AuthorizeHTTP3 records its own).
func nativePrivateHTTP3Handler(session nativePrivateHTTP3Session, authorize func(context.Context, streamauth.Header) (string, error), current NativePrivateTCPCurrent, dial func(context.Context, nativeprivate.Binding) (net.Conn, error), captureStore *inspector.Store) http.Handler {
	var handled atomic.Bool
	return httpaccess.Wrap(httpaccess.Options{Server: "native_private_h3", FailuresOnly: true}, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if !handled.CompareAndSwap(false, true) || request.Method != http.MethodConnect || request.Proto != nativeprivate.HTTP3ConnectProtocol || request.Host != "private-http.paperboat" || request.URL.Path != "/" {
			session.Deny(streamauth.Header{Consumer: "private_http"}, native.DenyHeaderInvalid)
			http.Error(writer, "invalid private HTTP request", http.StatusBadRequest)
			return
		}
		encoded, decodeErr := base64url.Decode(request.Header.Get("X-Paperboat-Native-Authorization"))
		header, parseErr := streamauth.Parse(encoded, serverclock.Now().UTC())
		var accessSessionID string
		meterAuthorize := func(ctx context.Context, header streamauth.Header) (string, error) {
			var err error
			accessSessionID, err = authorize(ctx, header)
			return accessSessionID, err
		}
		if decodeErr != nil || parseErr != nil || header.Consumer != "private_http" {
			reason := native.DenyHeaderInvalid
			if decodeErr == nil && errors.Is(parseErr, streamauth.ErrExpired) {
				reason = native.DenyDeadlinePassed
			}
			session.Deny(streamauth.Header{Consumer: "private_http", Target: header.Target}, reason)
			http.Error(writer, "private HTTP access denied", http.StatusForbidden)
			return
		}
		if authorizeErr := session.AuthorizeHTTP3(request.Context(), header, meterAuthorize); authorizeErr != nil {
			if expectedNativePrivateAuthorizationRejection(authorizeErr) {
				http.Error(writer, "private HTTP access denied", http.StatusForbidden)
				return
			}
			reportNativePrivateFailure(request.Context(), "peer_authority", "peer_authority_failed", authorizeErr, true)
			http.Error(writer, "private HTTP authority unavailable", http.StatusServiceUnavailable)
			return
		}
		binding, bindingErr := nativeprivate.Decode([]byte(header.Target), serverclock.Now().UTC())
		if bindingErr != nil || binding.Protocol != "http" {
			reason := native.DenyHeaderInvalid
			if errors.Is(bindingErr, nativeprivate.ErrExpired) {
				reason = native.DenyDeadlinePassed
			}
			session.Deny(header, reason)
			recordNativeAdmissionFailure("private_binding", cmp.Or(bindingErr, nativeprivate.ErrInvalid))
			http.Error(writer, "private HTTP access denied", http.StatusForbidden)
			return
		}
		streamCtx, endStream := context.WithCancel(request.Context())
		defer endStream() // ends current's authority watch with this stream
		validUntil, revoked, currentErr := current(streamCtx, binding)
		if currentErr != nil {
			if expectedNativePrivateTermination(currentErr) {
				http.Error(writer, "private HTTP access denied", http.StatusForbidden)
				return
			}
			if expectedNativePrivateBindingFailure(currentErr) {
				session.Deny(header, native.DenyScope)
				http.Error(writer, "private HTTP access denied", http.StatusForbidden)
				return
			}
			session.Deny(header, native.DenyUnavailable)
			reportNativePrivateFailure(request.Context(), "peer_authority", "peer_authority_failed", currentErr, true)
			http.Error(writer, "private HTTP authority unavailable", http.StatusServiceUnavailable)
			return
		}
		if !validUntil.After(serverclock.Now().UTC()) {
			session.Deny(header, native.DenyDeadlinePassed)
			recordNativeAdmissionFailure("private_access", errNativePrivateAccessExpired)
			http.Error(writer, "private HTTP access denied", http.StatusForbidden)
			return
		}
		if binding.ExpiresAt.Before(validUntil) {
			validUntil = binding.ExpiresAt
		}
		// CONNECT preserves origin-owned application TLS. Observe only the
		// authenticated connection binding; never retain ciphertext or pretend
		// that an encrypted stream is a replayable HTTP request.
		if captureStore != nil {
			resourceID := binding.RouteID
			if binding.ResourceKind == "preview" {
				resourceID = binding.ResourceID
			}
			if pending, err := captureStore.TryBegin(resourceID); err == nil {
				defer func() {
					_, _ = captureStore.Finish(pending, inspector.CompletedCapture{
						Method: http.MethodConnect, RawURL: (&url.URL{Scheme: binding.TargetScheme, Host: binding.TargetAddress}).String(),
						ResourceGeneration: binding.ResourceGeneration, RouteGeneration: binding.RouteGeneration, TargetGeneration: binding.TargetGeneration,
						RequestUnsupported: true, ResponseUnsupported: true, ErrorCode: "opaque_native_connection",
					})
				}()
			}
		}
		origin, dialErr := dial(request.Context(), binding)
		if dialErr != nil {
			reportNativePrivateFailure(request.Context(), "target_connect", "native_private_failed", dialErr, false)
			http.Error(writer, "private HTTP origin unavailable", http.StatusBadGateway)
			return
		}
		lease, err := admission.Admit(request.Context(), validUntil, revoked)
		if err != nil {
			_ = origin.Close()
			http.Error(writer, "private HTTP access denied", http.StatusForbidden)
			return
		}
		defer lease.Close()
		// Metered over the lease, so a revocation mid-CONNECT ends the flow revoked (closed before the lease).
		origin = session.MeterIncoming(revocableConn{Conn: origin, revoked: func() bool { return errors.Is(lease.Check(), admission.ErrRevoked) }}, header, accessSessionID, true)
		defer origin.Close()
		stopOrigin := lease.Bind(origin)
		defer stopOrigin()
		stopBody := lease.Bind(request.Body)
		defer stopBody()
		writer.WriteHeader(http.StatusOK)
		if flusher, ok := writer.(http.Flusher); ok {
			flusher.Flush()
		}
		type result struct {
			direction string
			err       error
		}
		done := make(chan result, 2)
		go func() {
			defer safego.Report()
			_, copyErr := io.Copy(origin, request.Body)
			if closer, ok := origin.(interface{ CloseWrite() error }); ok {
				copyErr = errors.Join(copyErr, closer.CloseWrite())
			}
			done <- result{direction: "request_to_origin", err: copyErr}
		}()
		go func() {
			defer safego.Report()
			_, copyErr := io.Copy(flushingNativePrivateWriter{writer}, origin)
			done <- result{direction: "origin_to_response", err: copyErr}
		}()
		var copyErr error
		for range 2 {
			result := <-done
			copyErr = errors.Join(copyErr, result.err)
			if result.direction == "origin_to_response" || result.err != nil && !expectedNativePrivateTermination(result.err) {
				_ = request.Body.Close()
				_ = origin.Close()
			}
		}
		if copyErr != nil {
			reportNativePrivateFailure(request.Context(), "delivery", "native_private_failed", copyErr, true)
		}
	}))
}

type flushingNativePrivateWriter struct{ http.ResponseWriter }

func (w flushingNativePrivateWriter) Write(value []byte) (int, error) {
	written, err := w.ResponseWriter.Write(value)
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
	return written, err
}
