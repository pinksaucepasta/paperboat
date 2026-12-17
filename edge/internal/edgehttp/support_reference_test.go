package edgehttp

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
)

// wrappingWriter is another middleware's writer between the telemetry
// handler and the error page.
type wrappingWriter struct{ http.ResponseWriter }

func (w wrappingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// One visitor request has one reference: the stream open sent to the device,
// the error page the visitor sees and the edge's log line all carry it.
func TestVisitorRequestHasOneSupportReference(t *testing.T) {
	var logged bytes.Buffer
	defer edgetelemetry.CaptureLog(&logged)()
	producer, err := NewRequestTelemetry(RequestTelemetryConfig{})
	if err != nil {
		t.Fatal(err)
	}
	var sent string
	handler := producer.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		open := connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: "acct_1", TunnelID: "tunnel_1", ConnectorID: "connector_1", SessionID: "session_1", ProcessGeneration: 1, Generation: 1, RouteID: "route_1", RequestID: requestIDFor(r), Kind: "http", SupportReference: requestSupportReference(r)}
		if err := open.Validate(); err != nil {
			t.Errorf("stream open invalid: %v", err)
		}
		sent = open.SupportReference
		writeErrorPage(wrappingWriter{w}, http.StatusBadGateway, "")
	}))
	request := httptest.NewRequest(http.MethodGet, "https://app.example/", nil)
	// A visitor cannot choose the reference.
	request.Header.Set(supportref.Header, "support_0a1b2c3d-4e5f-4a7b-8c9d-0e1f2a3b4c5d")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if !supportref.Valid(sent) || sent == request.Header.Get(supportref.Header) {
		t.Fatalf("stream reference = %q", sent)
	}
	if got := recorder.Header().Get(referenceHeader); got != sent {
		t.Fatalf("page reference %q, stream reference %q", got, sent)
	}
	if !strings.Contains(recorder.Body.String(), sent) {
		t.Fatal("page does not show the reference")
	}
	if !strings.Contains(logged.String(), "edge_http_5xx") || !strings.Contains(logged.String(), sent) {
		t.Fatalf("edge log = %q, want %s", logged.String(), sent)
	}
}

// A control call made while serving a request is sent the request's reference (ControlTrace reads the reporter's
// key), so the page the visitor sees and the control failure report are the same reference.
func TestRequestReferenceReachesControlCalls(t *testing.T) {
	producer, err := NewRequestTelemetry(RequestTelemetryConfig{})
	if err != nil {
		t.Fatal(err)
	}
	var control string
	handler := producer.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		control = reporting.SupportReference(r.Context())
		writeErrorPage(w, http.StatusBadGateway, "")
	}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "https://app.example/", nil))
	page := recorder.Header().Get(referenceHeader)
	if !supportref.Valid(page) || control != page {
		t.Fatalf("page reference %q, control call reference %q", page, control)
	}
}

// Error pages outside the request handler still mint their own reference.
func TestErrorPageWithoutRequestReferenceMintsOne(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeErrorPage(recorder, http.StatusBadGateway, "")
	if !supportref.Valid(recorder.Header().Get(referenceHeader)) {
		t.Fatalf("reference = %q", recorder.Header().Get(referenceHeader))
	}
}

// The page names the node that made it, so an alert can tell it from the node whose address the client dialed (a
// visitor is forwarded to the node holding the name).
func TestErrorPageNamesTheNodeThatAnsweredIt(t *testing.T) {
	producer, err := NewRequestTelemetry(RequestTelemetryConfig{Info: RequestInfo{IDs: sharedtelemetry.SafeIDs{EdgeNodeID: "india-mumbai-1"}}})
	if err != nil {
		t.Fatal(err)
	}
	handler := producer.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeErrorPage(w, http.StatusNotFound, "")
	}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "https://app.example/", nil))
	if got := recorder.Header().Get(edgeNodeHeader); got != "india-mumbai-1" {
		t.Fatalf("%s = %q", edgeNodeHeader, got)
	}
}
