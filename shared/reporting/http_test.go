package reporting

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
)

// A 5xx is reported exactly once: by the code that met the failure when it reports, else by the wrapper.
func TestWrapperReportsOnlyWhatNothingElseReported(t *testing.T) {
	var faults []Fault
	reporter := &Reporter{component: "paperboat-edge", localFault: func(fault Fault) { faults = append(faults, fault) }}
	for _, handlerReports := range []bool{true, false} {
		faults = nil
		handler := httpaccess.Wrap(httpaccess.Options{Server: "test", Report: reporter.HTTPFailure}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if handlerReports {
				reporter.ObserveFailure(r.Context(), "control_request", httpaccess.Failure{})
			}
			w.WriteHeader(http.StatusBadGateway)
		}))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		if len(faults) != 1 {
			t.Fatalf("handler reports=%v: %d faults", handlerReports, len(faults))
		}
		if fault := faults[0]; !handlerReports && (fault.Stage != "http_request" || fault.Code != "http_server_error" || fault.HTTPStatus != http.StatusBadGateway || fault.Name != "edge_http_request_failed" || !validReference(fault.SupportReference)) {
			t.Fatalf("fault %+v", fault)
		}
	}
}
