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

// gatewayReferenceWindow is how long one kind (stage, code, cause) shows the same support reference. The local
// recorder (diagnostics repeatWindow) and the flood guard drop repeats of a kind, so a repeat's own new reference
// would be on a page but in no record; the first one was recorded, so the repeats show it. The kinds are finite, so
// the table is too. Sending is not limited here: every call goes through CaptureFailure.
const gatewayReferenceWindow = 10 * time.Minute

type gatewayReference struct {
	reference string
	at        time.Time
}

var (
	gatewayMu         sync.Mutex
	gatewayReferences = map[string]gatewayReference{}
)

// gatewayCause is a failure that has no error value of its own.
type gatewayCause string

func (c gatewayCause) Error() string           { return string(c) }
func (c gatewayCause) DiagnosticCause() string { return string(c) }
func (c gatewayCause) DiagnosticErrno() int    { return 0 }

// CaptureGateway is the final owner of a gateway failure: err, or a finite cause when there is none. No names,
// addresses or payload are kept. Every call records its own support reference locally (the bundle `pb bugreport`
// uploads is found by it) or the first one of its kind within gatewayReferenceWindow; the shared flood guard in
// CaptureFailure decides how many become events.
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
	if seen, ok := gatewayReferences[key]; ok && time.Since(seen.at) < gatewayReferenceWindow {
		ctx = supportref.WithContext(ctx, seen.reference)
		projected.SupportReference = seen.reference
	} else {
		gatewayReferences[key] = gatewayReference{projected.SupportReference, time.Now()}
	}
	gatewayMu.Unlock()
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
	return fault
}
