package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/machinelatency"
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
	items []machinelatency.Item
}

func (f *fakeLatency) List(context.Context, string) ([]machinelatency.Item, error) {
	return f.items, nil
}

func latencyRequest(method, body string) *http.Request {
	request := httptest.NewRequest(method, "/v1/machines/m1/network-latency", strings.NewReader(body))
	request.SetPathValue("machine_id", "m1")
	return request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "account_1"}}))
}

func TestMachineLatencyListChecksTheMachineBeforeListing(t *testing.T) {
	lookup := &fakeMachineLookup{machine: usermachines.UserMachine{ID: "m1"}}
	latency := &fakeLatency{items: []machinelatency.Item{{Region: "india", Name: "India", Role: "edge", RTTMillis: 21}}}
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
