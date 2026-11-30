package tunnelcert

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
)

type pendingFailureStore struct{ DistributionActionStore }

func (pendingFailureStore) Pending(context.Context, string, string, string, int, time.Time) ([]DistributionAction, error) {
	return nil, errors.New("store unavailable")
}

// Every distribution refusal and failure names itself for the end line and the 5xx report, while edges keep reading the
// one body code.
func TestDistributionErrorsCarryACode(t *testing.T) {
	hub, err := NewDistributionHub(DistributionHubConfig{Store: pendingFailureStore{NewMemoryDistributionActionStore()}, Keys: testSecretSource{value: bytes.Repeat([]byte{7}, 32)}, KeyReference: "distribution-test", NodeCredentials: testNodeBearers{edge01Bearer: "edge_01"},
		Credential: []byte("distribution-credential-012345678901234567890123456789"),
		Identity: DistributionNodeIdentityResolverFunc(func(context.Context, *http.Request) (DistributionNodeIdentity, error) {
			return DistributionNodeIdentity{NodeID: "edge_01", ProcessEpoch: "epoch_0001"}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	const pull = `{"edge_node_id":"edge_01","edge_process_epoch":"epoch_0001","limit":1}`
	var unconfigured *DistributionHub
	for _, test := range []struct {
		name, path, bearer, body string
		handler                  http.Handler
		status                   int
		code                     string
	}{
		{"no credential", CertificateDistributionPullPath, "", pull, hub.Handler(), http.StatusUnauthorized, "certificate_distribution_unauthorized"},
		{"bad body", CertificateDistributionPullPath, edge01Bearer, `{`, hub.Handler(), http.StatusBadRequest, "certificate_distribution_invalid_request"},
		{"store down", CertificateDistributionPullPath, edge01Bearer, pull, hub.Handler(), http.StatusServiceUnavailable, "certificate_distribution_store_failed"},
		{"no hub", CertificateDistributionPullPath, edge01Bearer, pull, unconfigured.Handler(), http.StatusServiceUnavailable, "certificate_distribution_unconfigured"},
		{"switched off", CertificateDistributionAckPath, edge01Bearer, `{}`, DisabledDistributionHandler(), http.StatusServiceUnavailable, "certificate_distribution_disabled"},
	} {
		marks := &httpaccess.Marks{}
		request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body))
		request = request.WithContext(httpaccess.WithMarks(request.Context(), marks))
		request.Header.Set("Content-Type", "application/json")
		if test.bearer != "" {
			request.Header.Set("Authorization", "Bearer "+test.bearer)
		}
		response := httptest.NewRecorder()
		test.handler.ServeHTTP(response, request)
		if response.Code != test.status || marks.Code() != test.code {
			t.Errorf("%s: status %d code %q, want %d %q", test.name, response.Code, marks.Code(), test.status, test.code)
		}
		if test.name != "no hub" && !strings.Contains(response.Body.String(), `"code":"certificate_distribution_unavailable"`) {
			t.Errorf("%s: wire body changed: %s", test.name, response.Body.String())
		}
		if got, want := marks.Reported(), test.name == "switched off"; got != want {
			t.Errorf("%s: reported = %v, want %v", test.name, got, want)
		}
	}
}

// A 5xx code the report schema does not know would be stored as internal_error.
func TestDistributionServerErrorCodesSurviveTheReport(t *testing.T) {
	for _, code := range []string{"authorization_failed", "store_failed", "open_failed", "encode_failed", "too_large", "issuance_unconfigured", "issuance_failed", "unconfigured"} {
		code = "certificate_distribution_" + code
		fault := supportreport.ProjectFaultWithStack(context.Background(), "paperboat-server", "http_edge", "http_handler", code, errors.New("failure"), nil)
		if fault.Code != code {
			t.Errorf("report code = %q, want %q", fault.Code, code)
		}
	}
}
