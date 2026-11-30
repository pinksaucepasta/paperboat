package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeOfflineRuntimeRepository struct {
	fakeRuntimeObservationRepository
	offline [][2]string
}

func (f *fakeOfflineRuntimeRepository) MarkRuntimeOffline(_ context.Context, environmentID, machineID string) error {
	f.offline = append(f.offline, [2]string{environmentID, machineID})
	return nil
}

func postGoodbye(t *testing.T, repository runtimeObservationRepository, identity *fakeRuntimeIdentity, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/v1/runtime-observations", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer machine-token")
	addRuntimeProof(request)
	recorder := httptest.NewRecorder()
	runtimeObservation(repository, identity, 10).ServeHTTP(recorder, request)
	return recorder
}

// `pb service stop`: the signed goodbye marks the machine offline at once instead of after OfflineAfter (90 s).
func TestRuntimeOfflineGoodbyeMarksTheMachineOfflineNow(t *testing.T) {
	repository := &fakeOfflineRuntimeRepository{}
	now := time.Now().UTC().Format(time.RFC3339)
	recorder := postGoodbye(t, repository, &fakeRuntimeIdentity{}, `{"environment_id":"prj_test","resource_id":"machine_test","sampled_at":"`+now+`","offline":true}`)
	if recorder.Code != http.StatusAccepted || len(repository.offline) != 1 || repository.offline[0] != [2]string{"prj_test", "machine_test"} || repository.recorded != nil {
		t.Fatalf("status=%d offline=%v recorded=%v body=%s", recorder.Code, repository.offline, repository.recorded, recorder.Body.String())
	}
}

func TestRuntimeOfflineGoodbyeRefusedUnsignedStaleOrMixed(t *testing.T) {
	now := time.Now().UTC()
	for name, test := range map[string]struct {
		body     string
		identity *fakeRuntimeIdentity
	}{
		"stale (replayed)": {`{"environment_id":"prj_test","resource_id":"machine_test","sampled_at":"` + now.Add(-2*time.Minute).Format(time.RFC3339) + `","offline":true}`, &fakeRuntimeIdentity{}},
		"mixed":            {`{"environment_id":"prj_test","resource_id":"machine_test","sampled_at":"` + now.Format(time.RFC3339) + `","offline":true,"update":{}}`, &fakeRuntimeIdentity{}},
		"bad signature":    {`{"environment_id":"prj_test","resource_id":"machine_test","sampled_at":"` + now.Format(time.RFC3339) + `","offline":true}`, &fakeRuntimeIdentity{err: context.Canceled}},
	} {
		repository := &fakeOfflineRuntimeRepository{}
		if recorder := postGoodbye(t, repository, test.identity, test.body); recorder.Code < 400 || len(repository.offline) != 0 {
			t.Fatalf("%s: status=%d offline=%v", name, recorder.Code, repository.offline)
		}
	}
}
