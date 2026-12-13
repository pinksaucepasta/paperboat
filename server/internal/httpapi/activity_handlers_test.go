package httpapi

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/activity"
)

// Report §4 T4: writeActivityResult's joined-error mapping had no test. An ErrInvalid joined with anything
// (a wrapped validation cause) is still the client's 400, never a 500; any other failure stays a 500.
func TestWriteActivityResultMapsInvalidTo400AndOtherErrorsTo500(t *testing.T) {
	for _, testCase := range []struct {
		name string
		err  error
		want int
	}{
		{"joined invalid", errors.Join(activity.ErrInvalid, errors.New("bad cursor")), http.StatusBadRequest},
		{"plain invalid", activity.ErrInvalid, http.StatusBadRequest},
		{"unexpected", errors.New("database unavailable"), http.StatusInternalServerError},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/v1/activity", nil)
			okCalled := false
			writeActivityResult(recorder, request, testCase.err, func() { okCalled = true })
			if okCalled {
				t.Fatal("ok handler ran on an error result")
			}
			if recorder.Code != testCase.want {
				t.Fatalf("status = %d, want %d (body %q)", recorder.Code, testCase.want, recorder.Body.String())
			}
		})
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/v1/activity", nil)
	okCalled := false
	writeActivityResult(recorder, request, nil, func() { okCalled = true })
	if !okCalled {
		t.Fatal("nil error did not run the ok handler")
	}
}
