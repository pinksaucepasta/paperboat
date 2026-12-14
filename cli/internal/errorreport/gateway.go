package errorreport

import (
	"context"
	"errors"
	"os/exec"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// GatewayFailure is a step of the local web gateway, with its own code.
type GatewayFailure struct{ stage, code string }

var (
	GatewayCertificate = GatewayFailure{"gateway_certificate", "gateway_certificate_failed"}
	GatewayHandshake   = GatewayFailure{"gateway_handshake", "gateway_handshake_refused"}
	GatewayRoute       = GatewayFailure{"gateway_route", "gateway_route_skipped"}
	GatewayUpstream    = GatewayFailure{"gateway_upstream", "gateway_upstream_failed"}
	GatewayReset       = GatewayFailure{"gateway_reset", "gateway_connection_reset"}
	GatewayPanic       = GatewayFailure{"gateway_serve", "gateway_handler_panic"}
	GatewayAccept      = GatewayFailure{"gateway_serve", "gateway_accept_failed"}
)

// gatewayInterval is how often one kind (stage and cause) is recorded again: route builds repeat
// every few seconds. The kinds are finite, so the table is too.
const gatewayInterval = 10 * time.Minute

var (
	gatewayMu   sync.Mutex
	gatewaySeen = map[string]Fault{}
	gatewayAt   = map[string]time.Time{}
)

// gatewayCause is a failure that has no error value of its own.
type gatewayCause string

func (c gatewayCause) Error() string           { return string(c) }
func (c gatewayCause) DiagnosticCause() string { return string(c) }
func (c gatewayCause) DiagnosticErrno() int    { return 0 }

// CaptureGateway is the final owner of a gateway failure: err, or a finite cause when there is none. No names,
// addresses or payload are kept. Within the interval a repeat returns the first record, so the support reference
// shown to the user is one that was reported.
func CaptureGateway(ctx context.Context, kind GatewayFailure, cause string, err error) Fault {
	if err == nil {
		err = gatewayCause(cause)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if supportref.FromContext(ctx) == "" {
		ctx = supportref.WithContext(ctx, supportref.New())
	}
	projected := ProjectFault(ctx, "paperboat-daemon", "access", kind.stage, kind.code, err)
	if projected.Outcome == "canceled" {
		return projected
	}
	key := projected.Stage + "/" + projected.Code + "/" + projected.Cause
	gatewayMu.Lock()
	defer gatewayMu.Unlock()
	if at, ok := gatewayAt[key]; ok && time.Since(at) < gatewayInterval {
		return gatewaySeen[key]
	}
	// A locally explained wait (a browser-store write deferred to the next retry) is no failure to report; a
	// certutil the bound killed, joined with it or not, is ours and stays captured.
	var killed *exec.ExitError
	if diagnosticlog.QuietFailure(err) && !errors.As(err, &killed) {
		return projected
	}
	fault := Current().CaptureFailure(ctx, "paperboat-daemon", "access", kind.stage, kind.code, err)
	if fault.SupportReference == "" {
		fault = projected
	}
	gatewayAt[key], gatewaySeen[key] = time.Now(), fault
	return fault
}

// ResetGatewayReports forgets which kinds were recorded, so a test that repeats (-count) starts from the same state.
// Tests only.
func ResetGatewayReports() {
	gatewayMu.Lock()
	defer gatewayMu.Unlock()
	clear(gatewaySeen)
	clear(gatewayAt)
}
