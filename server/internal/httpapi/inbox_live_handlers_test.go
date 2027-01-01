package httpapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/inboxdispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

type fakeInboxAuthority struct{ err error }

func (f fakeInboxAuthority) CanManageInbox(context.Context, string, string) error { return f.err }

type fakeInboxAPI struct {
	mu      sync.Mutex
	size    int64
	sizeErr error
	sized   []inboxdispatch.Request
	held    []inboxdispatch.Request
	holdErr error
}

func (f *fakeInboxAPI) Hold(_ context.Context, request inboxdispatch.Request) (int64, error) {
	f.held = append(f.held, request)
	return 42, f.holdErr
}

func (f *fakeInboxAPI) Size(_ context.Context, request inboxdispatch.Request) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sized = append(f.sized, request)
	return f.size, f.sizeErr
}

func inboxHTTP(method, fileID string, signedIn bool, headers map[string]string) *http.Request {
	request := httptest.NewRequest(method, "/v1/machines/machine_1/inbox/"+fileID, nil)
	request.SetPathValue("machine_id", "machine_1")
	request.SetPathValue("file_id", fileID)
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	if signedIn {
		request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "user_1"}}))
	}
	return request
}

const validInboxFile = "0123456789abcdef"

func TestInboxHandlersMapEveryFailureToItsStableCode(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{inboxdispatch.ErrFileNotFound, http.StatusNotFound, "inbox_file_not_found"},
		{inboxdispatch.ErrMachineOffline, http.StatusConflict, "machine_offline"},
		{inboxdispatch.ErrCapabilityDisabled, http.StatusConflict, "inbox_unavailable"},
		{inboxdispatch.ErrFileTooLarge, http.StatusRequestEntityTooLarge, "file_too_large"},
		{errors.Join(inboxdispatch.ErrMachineUnreachable, errors.New("dial tcp")), http.StatusServiceUnavailable, "machine_unreachable"},
		{inboxdispatch.ErrRouteUnavailable, http.StatusServiceUnavailable, "machine_unavailable"},
		{errors.New("database exploded"), http.StatusInternalServerError, "internal_error"},
	} {
		recorder := httptest.NewRecorder()
		writeInboxDispatchError(recorder, inboxHTTP(http.MethodPost, validInboxFile, true, nil), tc.err)
		if recorder.Code != tc.status || !strings.Contains(recorder.Body.String(), `"`+tc.code+`"`) {
			t.Errorf("%v: status=%d body=%s", tc.err, recorder.Code, recorder.Body.String())
		}
	}
}

// The server has no way to list, read or delete a machine's Inbox: the console does it on its encrypted channel to the
// machine, the app on its native stream, and a credential for the edge route covers only a file's size and a hold.
func TestServerCannotReadAMachinesInbox(t *testing.T) {
	for _, route := range registeredRoutes(routerSource(t)) {
		switch route {
		case "GET /v1/machines/{machine_id}/inbox", "GET /v1/machines/{machine_id}/inbox/{file_id}/content", "DELETE /v1/machines/{machine_id}/inbox/{file_id}":
			t.Errorf("%s carries Inbox names or bytes through the server", route)
		}
	}
	api := reflect.TypeFor[InboxAPI]()
	for method := range api.Methods() {
		if method.Name != "Size" && method.Name != "Hold" {
			t.Errorf("InboxAPI.%s", method.Name)
		}
	}
}

type fakeInboxSender struct {
	fakeInboxAuthority
	prepareErr, recordErr error
	recorded, finished    []string
}

func (f *fakeInboxSender) PrepareInboxAppDelivery(_ context.Context, _, _, _, again string) (string, int64, error) {
	return cmp.Or(again, "delivery_1"), 2000, f.prepareErr
}

func (f *fakeInboxSender) RecordInboxAppDelivery(_ context.Context, userID, appID, deliveryID string, size int64) error {
	f.recorded = append(f.recorded, fmt.Sprint(userID, " ", appID, " ", deliveryID, " ", size))
	return f.recordErr
}

func (f *fakeInboxSender) FinishAppDelivery(_ context.Context, userID, appID, deliveryID string) error {
	f.finished = append(f.finished, fmt.Sprint(userID, " ", appID, " ", deliveryID))
	return nil
}

func TestInboxSendToAppRecordsOnlyWhatTheMachineHolds(t *testing.T) {
	for name, tc := range map[string]struct {
		sender  fakeInboxSender
		holdErr error
		body    string
		status  int
		code    string
		held    int
		records int
	}{
		"sent":             {body: `{"app_id":"app_1"}`, status: http.StatusOK, code: "delivery_1", held: 1, records: 1},
		"copying":          {holdErr: inboxdispatch.ErrCopying, body: `{"app_id":"app_1"}`, status: http.StatusOK, code: "copying", held: 1},
		"asked again":      {body: `{"app_id":"app_1","delivery_id":"delivery_1"}`, status: http.StatusOK, code: "delivery_1", held: 1, records: 1},
		"stranger":         {sender: fakeInboxSender{fakeInboxAuthority: fakeInboxAuthority{err: usermachines.ErrNotFound}}, body: `{"app_id":"app_1"}`, status: http.StatusNotFound, code: "user_machine_not_found"},
		"another's app":    {sender: fakeInboxSender{prepareErr: usermachines.ErrNotFound}, body: `{"app_id":"app_2"}`, status: http.StatusNotFound, code: "not_found"},
		"machine full":     {holdErr: inboxdispatch.ErrNoRoom, body: `{"app_id":"app_1"}`, status: http.StatusConflict, code: "machine_storage_full", held: 1},
		"file too large":   {holdErr: inboxdispatch.ErrFileTooLarge, body: `{"app_id":"app_1"}`, status: http.StatusRequestEntityTooLarge, code: "file_too_large", held: 1},
		"file gone":        {holdErr: inboxdispatch.ErrFileNotFound, body: `{"app_id":"app_1"}`, status: http.StatusNotFound, code: "inbox_file_not_found", held: 1},
		"too many waiting": {sender: fakeInboxSender{prepareErr: usermachines.ErrAppDeliveryLimit}, body: `{"app_id":"app_1"}`, status: http.StatusTooManyRequests, code: "app_delivery_limit"},
		"not recorded":     {sender: fakeInboxSender{recordErr: errors.New("db down")}, body: `{"app_id":"app_1"}`, status: http.StatusServiceUnavailable, code: "file_transfer_unavailable", held: 1, records: 1},
	} {
		api := &fakeInboxAPI{holdErr: tc.holdErr}
		request := inboxHTTP(http.MethodPost, validInboxFile, true, nil)
		request.Body = httpBody(tc.body)
		recorder := httptest.NewRecorder()
		inboxSendToApp(&tc.sender, api).ServeHTTP(recorder, request)
		if recorder.Code != tc.status || !strings.Contains(recorder.Body.String(), `"`+tc.code+`"`) || len(api.held) != tc.held || len(tc.sender.recorded) != tc.records {
			t.Errorf("%s: status=%d body=%s held=%+v recorded=%v", name, recorder.Code, recorder.Body, api.held, tc.sender.recorded)
		}
		if tc.held == 1 && (api.held[0].AppID != "app_1" || api.held[0].DeliveryID != "delivery_1" || api.held[0].MaxBytes != 2000 || api.held[0].FileID != validInboxFile) {
			t.Errorf("%s: hold request %+v", name, api.held[0])
		}
		if tc.records == 1 && tc.sender.recorded[0] != "user_1 app_1 delivery_1 42" {
			t.Errorf("%s: recorded %v", name, tc.sender.recorded)
		}
		// A send that failed after its delivery was taken gives it back; one refused earlier, or sent, does not.
		if failed := tc.held == 1 && tc.status != http.StatusOK; failed != (len(tc.sender.finished) == 1) || failed && tc.sender.finished[0] != "user_1 app_1 delivery_1" {
			t.Errorf("%s: given back %v", name, tc.sender.finished)
		}
	}
}
