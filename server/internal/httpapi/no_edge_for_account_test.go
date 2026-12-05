package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

func TestDescriptorErrorNamesAMissingEdgeNotAnOfflineMachine(t *testing.T) {
	response := httptest.NewRecorder()
	writePrepareDescriptorError(response, httptest.NewRequest(http.MethodPost, "/v1/send/prepare", nil), usermachines.ErrNoEdgeForAccount)
	var body ErrorResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	const message = "No Paperboat-managed edge serves this account; terminal file transfers need one."
	if response.Code != http.StatusConflict || body.Error.Code != "no_edge_for_account" || body.Error.Message != message {
		t.Fatalf("status=%d error=%+v", response.Code, body.Error)
	}
}
