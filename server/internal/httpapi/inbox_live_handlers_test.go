package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/inboxdispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

type fakeInboxAuthority struct{ err error }

func (f fakeInboxAuthority) CanManageInbox(context.Context, string, string) error { return f.err }

type fakeInboxAPI struct {
	listErr            error
	listing            inboxdispatch.Listing
	listed             []inboxdispatch.Request
	openErr, deleteErr error
	file               inboxdispatch.File
	opened, deleted    []inboxdispatch.Request
	held               []inboxdispatch.Request
	holdErr            error
}

func (f *fakeInboxAPI) Hold(_ context.Context, request inboxdispatch.Request) (int64, error) {
	f.held = append(f.held, request)
	return 42, f.holdErr
}

func (f *fakeInboxAPI) List(_ context.Context, request inboxdispatch.Request) (inboxdispatch.Listing, error) {
	f.listed = append(f.listed, request)
	return f.listing, f.listErr
}

func (f *fakeInboxAPI) Open(_ context.Context, request inboxdispatch.Request) (inboxdispatch.File, error) {
	f.opened = append(f.opened, request)
	return f.file, f.openErr
}

func (f *fakeInboxAPI) Delete(_ context.Context, request inboxdispatch.Request) error {
	f.deleted = append(f.deleted, request)
	return f.deleteErr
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

func TestInboxListIsServedLiveFromTheMachine(t *testing.T) {
	api := &fakeInboxAPI{listing: inboxdispatch.Listing{Total: 1, Items: []inboxdispatch.Item{{ID: validInboxFile, Name: "a.txt", Size: 3}}}}
	recorder := httptest.NewRecorder()
	userMachineInboxList(fakeInboxAuthority{}, api).ServeHTTP(recorder, inboxHTTP(http.MethodGet, "", true, nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"name":"a.txt"`) || !strings.Contains(recorder.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if len(api.listed) != 1 || api.listed[0].ActorID != "user_1" || api.listed[0].MachineID != "machine_1" || api.listed[0].FileID != "" {
		t.Fatalf("request = %+v", api.listed)
	}
	for name, tc := range map[string]struct {
		authority inboxAuthority
		err       error
		signedIn  bool
		status    int
		code      string
	}{
		"offline machine": {fakeInboxAuthority{}, inboxdispatch.ErrMachineOffline, true, http.StatusConflict, "machine_offline"},
		"unreachable":     {fakeInboxAuthority{}, inboxdispatch.ErrMachineUnreachable, true, http.StatusServiceUnavailable, "machine_unreachable"},
		"no route":        {fakeInboxAuthority{}, inboxdispatch.ErrRouteUnavailable, true, http.StatusServiceUnavailable, "machine_unavailable"},
		"stranger":        {fakeInboxAuthority{err: usermachines.ErrNotFound}, nil, true, http.StatusNotFound, "user_machine_not_found"},
		"anonymous":       {fakeInboxAuthority{}, nil, false, http.StatusUnauthorized, "unauthenticated"},
	} {
		api := &fakeInboxAPI{listErr: tc.err}
		recorder := httptest.NewRecorder()
		userMachineInboxList(tc.authority, api).ServeHTTP(recorder, inboxHTTP(http.MethodGet, "", tc.signedIn, nil))
		if recorder.Code != tc.status || !strings.Contains(recorder.Body.String(), `"`+tc.code+`"`) {
			t.Errorf("%s: status=%d body=%s", name, recorder.Code, recorder.Body.String())
		}
		if tc.status == http.StatusNotFound || tc.status == http.StatusUnauthorized {
			if len(api.listed) != 0 {
				t.Errorf("%s: machine reached for a refused request", name)
			}
		}
	}
}

func TestInboxContentStreamsTheFileAsAnAttachment(t *testing.T) {
	api := &fakeInboxAPI{file: inboxdispatch.File{Body: io.NopCloser(strings.NewReader("hello inbox")), Size: 11, Name: "report final.pdf"}}
	recorder := httptest.NewRecorder()
	userMachineInboxContent(fakeInboxAuthority{}, api).ServeHTTP(recorder, inboxHTTP(http.MethodGet, validInboxFile, true, nil))
	if recorder.Code != http.StatusOK || recorder.Body.String() != "hello inbox" || recorder.Header().Get("Content-Length") != "11" ||
		recorder.Header().Get("Content-Disposition") != "attachment; filename*=UTF-8''report%20final.pdf" || recorder.Header().Get("X-Content-Type-Options") != "nosniff" ||
		recorder.Header().Get("Content-Type") != "application/octet-stream" || !strings.Contains(recorder.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("status=%d headers=%v body=%q", recorder.Code, recorder.Header(), recorder.Body.String())
	}
	if len(api.opened) != 1 || api.opened[0].ActorID != "user_1" || api.opened[0].MachineID != "machine_1" || api.opened[0].FileID != validInboxFile || !strings.HasPrefix(api.opened[0].OperationID, "inbox-") {
		t.Fatalf("request = %+v", api.opened)
	}
}

func TestInboxHandlersMapEveryFailureToItsStableCode(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{inboxdispatch.ErrFileNotFound, http.StatusNotFound, "inbox_file_not_found"},
		{inboxdispatch.ErrMachineOffline, http.StatusConflict, "machine_offline"},
		{inboxdispatch.ErrCapabilityDisabled, http.StatusConflict, "inbox_unavailable"},
		{inboxdispatch.ErrMachineOutdated, http.StatusConflict, "machine_update_required"},
		{inboxdispatch.ErrFileTooLarge, http.StatusRequestEntityTooLarge, "file_too_large"},
		{errors.Join(inboxdispatch.ErrMachineUnreachable, errors.New("dial tcp")), http.StatusServiceUnavailable, "machine_unreachable"},
		{inboxdispatch.ErrRouteUnavailable, http.StatusServiceUnavailable, "machine_unavailable"},
		{errors.New("database exploded"), http.StatusInternalServerError, "internal_error"},
	} {
		read := httptest.NewRecorder()
		userMachineInboxContent(fakeInboxAuthority{}, &fakeInboxAPI{openErr: tc.err}).ServeHTTP(read, inboxHTTP(http.MethodGet, validInboxFile, true, nil))
		remove := httptest.NewRecorder()
		userMachineInboxDelete(fakeInboxAuthority{}, &fakeInboxAPI{deleteErr: tc.err}).ServeHTTP(remove, inboxHTTP(http.MethodDelete, validInboxFile, true, map[string]string{"Idempotency-Key": "key_1"}))
		for name, recorder := range map[string]*httptest.ResponseRecorder{"read": read, "delete": remove} {
			if recorder.Code != tc.status || !strings.Contains(recorder.Body.String(), `"`+tc.code+`"`) {
				t.Errorf("%s %v: status=%d body=%s", name, tc.err, recorder.Code, recorder.Body.String())
			}
		}
	}
}

func TestInboxDeleteNeedsAnIdempotencyKeyAndBindsItToTheMachineCall(t *testing.T) {
	api := &fakeInboxAPI{}
	handler := userMachineInboxDelete(fakeInboxAuthority{}, api)
	missing := httptest.NewRecorder()
	handler.ServeHTTP(missing, inboxHTTP(http.MethodDelete, validInboxFile, true, nil))
	if missing.Code != http.StatusBadRequest || len(api.deleted) != 0 {
		t.Fatalf("missing key: %d deleted=%d", missing.Code, len(api.deleted))
	}
	done := httptest.NewRecorder()
	handler.ServeHTTP(done, inboxHTTP(http.MethodDelete, validInboxFile, true, map[string]string{"Idempotency-Key": "delete_key_1"}))
	if done.Code != http.StatusNoContent || len(api.deleted) != 1 || api.deleted[0].IdempotencyKey != "delete_key_1" {
		t.Fatalf("delete: %d %+v", done.Code, api.deleted)
	}
}

func TestInboxHandlersRefuseStrangersMalformedIDsAndAnonymousCallers(t *testing.T) {
	api := &fakeInboxAPI{}
	for name, tc := range map[string]struct {
		authority inboxAuthority
		fileID    string
		signedIn  bool
		status    int
	}{
		"stranger":     {fakeInboxAuthority{err: usermachines.ErrNotFound}, validInboxFile, true, http.StatusNotFound},
		"bad id":       {fakeInboxAuthority{}, "../etc/passwd", true, http.StatusNotFound},
		"upper id":     {fakeInboxAuthority{}, "0123456789ABCDEF", true, http.StatusNotFound},
		"anonymous":    {fakeInboxAuthority{}, validInboxFile, false, http.StatusUnauthorized},
		"authority db": {fakeInboxAuthority{err: errors.New("db down")}, validInboxFile, true, http.StatusInternalServerError},
	} {
		read := httptest.NewRecorder()
		userMachineInboxContent(tc.authority, api).ServeHTTP(read, inboxHTTP(http.MethodGet, tc.fileID, tc.signedIn, nil))
		remove := httptest.NewRecorder()
		userMachineInboxDelete(tc.authority, api).ServeHTTP(remove, inboxHTTP(http.MethodDelete, tc.fileID, tc.signedIn, map[string]string{"Idempotency-Key": "k"}))
		if read.Code != tc.status || remove.Code != tc.status {
			t.Errorf("%s: read=%d delete=%d want %d", name, read.Code, remove.Code, tc.status)
		}
	}
	if len(api.opened)+len(api.deleted) != 0 {
		t.Fatalf("machine reached for a refused request: %d %d", len(api.opened), len(api.deleted))
	}
}

type fakeInboxSender struct {
	fakeInboxAuthority
	prepareErr, recordErr error
	recorded, finished    []string
}

func (f *fakeInboxSender) PrepareInboxAppDelivery(_ context.Context, _, _, _ string) (string, int64, error) {
	return "delivery_1", 2000, f.prepareErr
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
