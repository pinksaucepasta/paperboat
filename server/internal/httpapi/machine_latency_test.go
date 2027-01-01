package httpapi

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/machinelatency"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

type fakeMachineLookup struct {
	machine usermachines.UserMachine
	err     error
	asked   []string
}

func (f *fakeMachineLookup) Get(_ context.Context, account, machine string) (usermachines.UserMachine, error) {
	f.asked = append(f.asked, account+"/"+machine)
	return f.machine, f.err
}

type fakeLatency struct {
	saved []machinelatency.RelaySample
	err   error
	items []machinelatency.Item
	since time.Time
}

func (f *fakeLatency) SaveRelays(_ context.Context, _, _ string, samples []machinelatency.RelaySample) error {
	f.saved = samples
	return f.err
}

func (f *fakeLatency) RelaysSilentSince(context.Context, string) (time.Time, error) {
	return f.since, nil
}

func (f *fakeLatency) RelaysMissing(context.Context, string) (string, error) {
	return machinelatency.RelaysSignedOut, nil
}

func (f *fakeLatency) List(context.Context, string) ([]machinelatency.Item, error) {
	return f.items, nil
}

func latencyRequest(method, body string) *http.Request {
	request := httptest.NewRequest(method, "/v1/machines/m1/network-latency", strings.NewReader(body))
	request.SetPathValue("machine_id", "m1")
	return request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "account_1"}}))
}

func TestMachineLatencyReportRequiresAManageableMachineAndValidInput(t *testing.T) {
	for _, tc := range []struct {
		name    string
		machine usermachines.UserMachine
		lookup  error
		save    error
		body    string
		status  int
	}{
		{"accepted", usermachines.UserMachine{ID: "m1", CanManage: true}, nil, nil, `{"relays":[{"node_id":"node_a","rtt_ms":12}]}`, http.StatusNoContent},
		{"read-only viewer", usermachines.UserMachine{ID: "m1"}, nil, nil, `{"relays":[{"node_id":"node_a","rtt_ms":12}]}`, http.StatusForbidden},
		{"unknown machine", usermachines.UserMachine{}, usermachines.ErrNotFound, nil, `{"relays":[{"node_id":"node_a","rtt_ms":12}]}`, http.StatusNotFound},
		{"rejected sample", usermachines.UserMachine{ID: "m1", CanManage: true}, nil, machinelatency.ErrInvalid, `{"relays":[{"node_id":"node_a","rtt_ms":99999}]}`, http.StatusBadRequest},
		{"not json", usermachines.UserMachine{ID: "m1", CanManage: true}, nil, nil, `nope`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			machineLatencyReport(&fakeMachineLookup{machine: tc.machine, err: tc.lookup}, &fakeLatency{err: tc.save})(recorder, latencyRequest(http.MethodPut, tc.body))
			if recorder.Code != tc.status {
				t.Fatalf("status=%d body=%s, want %d", recorder.Code, recorder.Body.String(), tc.status)
			}
		})
	}
}

// The daemon of a computer signed in with a scoped API token manages no machine and may see none; it reports for the one
// its session signed in on, and for no other.
func TestScopedTokenReportsLatencyOfItsOwnMachineOnly(t *testing.T) {
	for _, tc := range []struct {
		name, signedInOn string
		lookup           fakeMachineLookup
		status           int
	}{
		{"its own", "m1", fakeMachineLookup{err: usermachines.ErrNotFound}, http.StatusNoContent},
		{"another in its scope", "m2", fakeMachineLookup{machine: usermachines.UserMachine{ID: "m1"}}, http.StatusForbidden},
		{"another outside", "m2", fakeMachineLookup{err: usermachines.ErrNotFound}, http.StatusNotFound},
		{"signed in on none", "", fakeMachineLookup{machine: usermachines.UserMachine{ID: "m1"}}, http.StatusForbidden},
	} {
		request := latencyRequest(http.MethodPut, `{"relays":[{"node_id":"node_a","rtt_ms":12}]}`)
		request = request.WithContext(auth.WithScopedToken(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "account_1"}, Client: &auth.ClientPrincipal{MachineID: tc.signedInOn}}), "apitok_1"))
		recorder, latency := httptest.NewRecorder(), &fakeLatency{}
		machineLatencyReport(&tc.lookup, latency)(recorder, request)
		if recorder.Code != tc.status || (len(latency.saved) == 1) != (tc.status == http.StatusNoContent) {
			t.Errorf("%s: status %d, saved %v, want %d", tc.name, recorder.Code, latency.saved, tc.status)
		}
	}
	// An unscoped session's machine is still checked.
	request := latencyRequest(http.MethodPut, `{"relays":[{"node_id":"node_a","rtt_ms":12}]}`)
	request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "account_1"}, Client: &auth.ClientPrincipal{MachineID: "m1"}}))
	recorder := httptest.NewRecorder()
	machineLatencyReport(&fakeMachineLookup{machine: usermachines.UserMachine{ID: "m1"}}, &fakeLatency{})(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Errorf("an unscoped session without the right: %d", recorder.Code)
	}
}

func TestMachineLatencyListChecksTheMachineBeforeListing(t *testing.T) {
	lookup := &fakeMachineLookup{machine: usermachines.UserMachine{ID: "m1"}}
	latency := &fakeLatency{items: []machinelatency.Item{{Region: "india", Name: "India", Role: "edge", RTTMillis: new(21)}}}
	recorder := httptest.NewRecorder()
	machineLatencyList(lookup, latency)(recorder, latencyRequest(http.MethodGet, ""))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"region":"india","name":"India","role":"edge","rtt_ms":21`) || strings.Contains(recorder.Body.String(), "node_id") || len(lookup.asked) != 1 || lookup.asked[0] != "account_1/m1" {
		t.Fatalf("status=%d body=%s asked=%v", recorder.Code, recorder.Body.String(), lookup.asked)
	}
	recorder = httptest.NewRecorder()
	machineLatencyList(&fakeMachineLookup{err: usermachines.ErrNotFound}, latency)(recorder, latencyRequest(http.MethodGet, ""))
	if recorder.Code != http.StatusNotFound || strings.Contains(recorder.Body.String(), "India") {
		t.Fatalf("an invisible machine leaked latency: %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestMachineLatencyListSaysSinceWhenNoRelayAnswers(t *testing.T) {
	recorder := httptest.NewRecorder()
	latency := &fakeLatency{items: []machinelatency.Item{}, since: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)}
	machineLatencyList(&fakeMachineLookup{machine: usermachines.UserMachine{ID: "m1"}}, latency)(recorder, latencyRequest(http.MethodGet, ""))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"relays_silent_since":"2030-01-02T03:04:05Z"`) {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestMachineLatencyListSaysWhyThereAreNoRelayTimes(t *testing.T) {
	why := `"relays_missing":"signed_out"`
	for _, tc := range []struct {
		role string
		want bool
	}{{"edge", true}, {"relay", false}} {
		recorder := httptest.NewRecorder()
		latency := &fakeLatency{items: []machinelatency.Item{{Region: "india", Role: tc.role, RTTMillis: new(21)}}}
		machineLatencyList(&fakeMachineLookup{machine: usermachines.UserMachine{ID: "m1"}}, latency)(recorder, latencyRequest(http.MethodGet, ""))
		if strings.Contains(recorder.Body.String(), why) != tc.want {
			t.Fatalf("with only a time of role %s: %s", tc.role, recorder.Body.String())
		}
	}
}

// A machine with no person signed in reports for itself, and only for itself, whatever its body names.
func TestRuntimeRelayLatencyIsTheProvenMachinesOwn(t *testing.T) {
	latency := &fakeLatency{}
	handler := runtimeRelayLatency(&fakeMachineVerifier{machine: "m1"}, latency, ratelimit.New(60, 60, 10))
	send := func(token, body string) int {
		r := httptest.NewRequest(http.MethodPost, "/v1/runtime-relay-latency", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString([]byte("proof")))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	if code := send("other", `{"relays":[]}`); code != http.StatusUnauthorized || latency.saved != nil {
		t.Fatalf("unproven report: %d %v", code, latency.saved)
	}
	if code := send("machine-token", `{"relays":[{"node_id":"a","rtt_ms":12}]}`); code != http.StatusNoContent || len(latency.saved) != 1 {
		t.Fatalf("proven report: %d %v", code, latency.saved)
	}
	if code := send("machine-token", `{"relays":[]}`+strings.Repeat(" ", maxRelayLatencyBody)); code != http.StatusUnauthorized {
		t.Fatalf("oversized report: %d", code)
	}
}
