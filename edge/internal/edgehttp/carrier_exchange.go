package edgehttp

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
)

// exchangeOnCarrier sends request as HTTP to host over stream and returns the response, whose body owns stream. The app
// has firstByteWait to start its answer once it has the whole request. cancelLifetime (nil for none) ends lifetime, which
// the stream lives under.
func exchangeOnCarrier(request *http.Request, stream io.ReadWriteCloser, lifetime context.Context, cancelLifetime context.CancelFunc, host string, firstByteWait time.Duration) (*http.Response, error) {
	out := request.Clone(request.Context())
	originalBody := out.Body
	var closeRequestOnce sync.Once
	var closeRequestErr error
	closeRequestBody := func() error {
		closeRequestOnce.Do(func() {
			if originalBody != nil {
				closeRequestErr = originalBody.Close()
			}
		})
		return closeRequestErr
	}
	var upload *requestUploadBody
	if originalBody != nil {
		upload = &requestUploadBody{body: originalBody, closeBody: closeRequestBody}
		out.Body = upload
	}
	stopCancel := context.AfterFunc(lifetime, func() { _ = closeRequestBody(); _ = stream.Close() })
	out.RequestURI = ""
	out.URL.Scheme = ""
	out.URL.Host = ""
	out.Host = host
	headerContext, cancelHeader := context.WithCancel(request.Context())
	headerWait := &responseHeaderWait{timeout: firstByteWait, cancel: cancelHeader}
	if request.Body == nil || request.Body == http.NoBody {
		headerWait.start()
	}
	writeDone := make(chan error, 1)
	go func() {
		writeErr := upload.preserve(out.Write(stream))
		// The origin cannot answer a large upload before it has the whole body,
		// so the response-header budget starts when the request is written.
		headerWait.start()
		if closeErr := closeRequestBody(); closeErr != nil && !expectedPrivateStreamClose(closeErr) {
			writeErr = errors.Join(writeErr, closeErr)
		}
		if writeErr != nil {
			_ = stream.Close()
		}
		writeDone <- writeErr
	}()
	stopHeader := context.AfterFunc(headerContext, func() { _ = stream.Close() })
	responseReader := bufio.NewReader(&boundedLeaseResponseHeaderReader{reader: stream, maximum: dataCarrierLeaseMaxResponseHeader})
	response, err := readFinalHTTPResponse(responseReader, out)
	headerTimedOut := headerWait.finish()
	stopHeader()
	cancelHeader()
	if err != nil {
		stopCancel()
		stopLeaseStreamLifetime(cancelLifetime)
		_ = stream.Close()
		requestCloseErr := closeRequestBody()
		cause := request.Context().Err()
		if headerTimedOut {
			cause = &dataCarrierLeaseResponseHeaderTimeoutError{timeout: firstByteWait}
		}
		return nil, errors.Join(err, cause, <-writeDone, requestCloseErr)
	}
	response.Request = request
	if response.StatusCode == http.StatusSwitchingProtocols {
		// ReverseProxy bridges upgraded connections only when the response body
		// is writable. Keep the buffered reader for bytes arriving with the 101.
		response.Body = &dataCarrierRouteUpgradeBody{reader: responseReader, stream: stream, stopCancel: stopCancel, writeDone: writeDone, closeRequestBody: closeRequestBody, lifetimeCancel: cancelLifetime}
	} else {
		response.Body = &dataCarrierLeaseResponseBody{body: response.Body, stream: stream, stopCancel: stopCancel, writeDone: writeDone, closeRequestBody: closeRequestBody, lifetimeCancel: cancelLifetime}
	}
	return response, nil
}

// replayableRequest reports whether request may be sent again after it reached a carrier that gave no answer, the way
// net/http replays a GET on a broken reused connection.
func replayableRequest(request *http.Request) bool {
	if request == nil || request.Body != nil && request.Body != http.NoBody || isWebSocketUpgrade(request.Header) {
		return false
	}
	switch request.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

// logCarrierRequestFailure names the hop where one request failed: the carrier stream open, or
// forwarding over it, and the carrier's state. Bounded fields only; never headers or bodies.
func logCarrierRequestFailure(request *http.Request, routeID string, server *datacarrier.Server, sent, retry bool, err error) {
	stage := "open"
	if sent {
		stage = "forward"
	}
	cause := err.Error()
	if len(cause) > 200 {
		cause = cause[:200]
	}
	identity := server.Identity()
	slog.Warn("tunnel_carrier_request_failed", "route_id", routeID, "session_id", identity.SessionID,
		"process_generation", identity.ProcessGeneration, "stage", stage, "method", request.Method,
		"carrier_closed", serverDone(server), "carrier_draining", server.DrainingNow(), "retry", retry, "error", cause)
}
