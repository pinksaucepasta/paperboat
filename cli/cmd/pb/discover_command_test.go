package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// pb wake takes only the outcome of the wake it asked for, and says it in the console's words.
func TestWaitForWakeSkipsTheEarlierOutcome(t *testing.T) {
	earlier := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	before := api.Service{ID: "svc_1", Name: "nas", MachineID: "m_1", MachineAlias: "homelab", Wake: &wire.WakeState{RequestedAt: earlier, State: wire.WakeNoAnswer}}
	states := []wire.WakeState{{RequestedAt: earlier, State: wire.WakeNoAnswer}, {RequestedAt: earlier.Add(time.Minute), State: wire.WakeWaiting}, {RequestedAt: earlier.Add(time.Minute), State: wire.WakeOn}}
	reads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		now := before
		now.Wake = &states[min(reads, len(states)-1)]
		reads++
		writeAPIData(t, w, map[string]any{"items": []api.Service{now}})
	}))
	defer server.Close()
	client := api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	state, err := waitForWake(context.Background(), client, before, time.Millisecond, time.Minute)
	if err != nil || reads != 3 || wakeOutcome(before, state) != "nas is on." {
		t.Fatalf("state %+v after %d reads: %v", state, reads, err)
	}
	if state, err = waitForWake(context.Background(), client, api.Service{ID: "svc_other", MachineID: "m_1"}, time.Millisecond, 20*time.Millisecond); err != nil || state.State != "" {
		t.Fatalf("no report in time: %+v %v", state, err)
	}
}
