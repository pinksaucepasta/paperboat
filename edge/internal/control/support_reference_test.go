package control

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// A control call made for a request sends that request's reference, and the failure is reported under the
// reference the server answered with: its stored one, which is the sent one unless it minted another.
func TestControlFailureIsReportedUnderTheReferenceTheServerAnsweredWith(t *testing.T) {
	sent, minted := supportref.New(), supportref.New()
	for name, answer := range map[string]string{"server adopts the sent reference": sent, "server mints its own": minted} {
		t.Run(name, func(t *testing.T) {
			var received string
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received = r.Header.Get(supportref.Header)
				w.Header().Set(supportref.Header, answer)
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer server.Close()
			reporter, _, err := reporting.NewRecordingReporter("paperboat-edge", nil)
			if err != nil {
				t.Fatal(err)
			}
			var reported string
			client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Credential: testControlCredential, Timeout: time.Minute, Client: server.Client(), ControlTrace: reporter.ControlTrace,
				ControlFailure: func(_ context.Context, _, reference string, _ error) { reported = reference }})
			if err != nil {
				t.Fatal(err)
			}
			ctx := reporting.WithSupportReference(context.Background(), sent)
			_, err = client.Heartbeat(ctx, NodeObservation{NodeID: "edge"})
			var failure *RequestFailure
			if !errors.As(err, &failure) {
				t.Fatalf("heartbeat error = %v, want a RequestFailure", err)
			}
			if received != sent {
				t.Fatalf("server received %q, want the request's %q", received, sent)
			}
			if failure.SupportReference != answer || reported != answer {
				t.Fatalf("failure carries %q, reported under %q, want the server's %q", failure.SupportReference, reported, answer)
			}
		})
	}
}
