package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

func TestDescriptorErrorNamesAMissingEdgeNotAnOfflineMachine(t *testing.T) {
	response := httptest.NewRecorder()
	writePrepareDescriptorError(response, httptest.NewRequest(http.MethodPost, "/v1/send/prepare", nil), usermachines.ErrNoEdgeForAccount)
	var body ErrorResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	const message = "No Paperboat-managed edge serves this account; sends and file transfers need one."
	if response.Code != http.StatusConflict || body.Error.Code != "no_edge_for_account" || body.Error.Message != message {
		t.Fatalf("status=%d error=%+v", response.Code, body.Error)
	}
}

// exec and ssh descriptors share one handler: a machine with no edge for its account says so (409 no_edge_for_account),
// not machine_not_ready.
func TestOperationDescriptorNamesAMissingEdge(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/v1/machines/m1/exec-descriptor", strings.NewReader(`{"source_machine_id":"","operation_id":"operation_1"}`))
	request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "account_1"}, Client: &auth.ClientPrincipal{SessionID: "cli_1"}}))
	response := httptest.NewRecorder()
	userMachineOperationDescriptor(func(context.Context, string, string, string, string, string, bool) (usermachines.ExecDescriptor, error) {
		return usermachines.ExecDescriptor{}, usermachines.ErrNoEdgeForAccount
	}).ServeHTTP(response, request)
	var body ErrorResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusConflict || body.Error.Code != "no_edge_for_account" || body.Error.Message != "No Paperboat-managed edge serves this account; exec and SSH need one." {
		t.Fatalf("status=%d error=%+v", response.Code, body.Error)
	}
}
