package edgehttp

import (
	"context"
	"net/http"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// One visitor request has one support reference: the edge mints it when the
// request arrives, shows it on any error page it answers, logs it, and sends
// it to the device in the stream open so the device's lines carry it too. It
// is diagnostic only and never takes part in authorization; it is minted
// here, never read from the visitor's request.

// edgeNodeHeader names the node that answered. A visitor connection can be forwarded to the node holding the name, so
// the address a client dialed (and the probe's per-address label) may not be the node whose page it got; the probe
// (tools/probe/probe_http.py) records this next to the address.
const edgeNodeHeader = "X-Paperboat-Edge-Node"

// supportReferenceWriter is implemented by the request-telemetry writer.
type supportReferenceWriter interface {
	paperboatSupportReference() string
}

// withRequestSupportReference returns ctx carrying a fresh reference, keeping
// one already set by an outer edge handler. The reporter reads its own key, so
// the reference is set there too: a control call made for this request sends
// it to the server (ControlTrace), and the page, the control failure's report
// and the server's stored one are the same reference.
func withRequestSupportReference(ctx context.Context) (context.Context, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	ref := supportref.FromContext(ctx)
	if ref == "" {
		ref = newReference()
		ctx = supportref.WithContext(ctx, ref)
	}
	return reporting.WithSupportReference(ctx, ref), ref
}

// requestSupportReference is the request's reference, or "" when the request
// did not pass through the edge's request handler.
func requestSupportReference(request *http.Request) string {
	if request == nil {
		return ""
	}
	return supportref.FromContext(request.Context())
}

// writerHost is the address the visitor asked for, or "" when the response writer does not know it.
func writerHost(w http.ResponseWriter) string {
	for depth := 0; w != nil && depth < 16; depth++ {
		switch carrier := w.(type) {
		case *requestResponseWriter:
			return carrier.host
		case namedNotFound:
			return carrier.host
		}
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return ""
		}
		w = unwrapper.Unwrap()
	}
	return ""
}

// writerSupportReference finds the request's reference through the response
// writer chain (net/http's Unwrap convention), bounded against cycles.
func writerSupportReference(w http.ResponseWriter) string {
	for depth := 0; w != nil && depth < 16; depth++ {
		if carrier, ok := w.(supportReferenceWriter); ok {
			if ref := carrier.paperboatSupportReference(); supportref.Valid(ref) {
				return ref
			}
			return ""
		}
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return ""
		}
		w = unwrapper.Unwrap()
	}
	return ""
}
