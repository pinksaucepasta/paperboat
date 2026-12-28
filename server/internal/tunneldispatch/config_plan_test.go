package tunneldispatch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/shared/configsync"
)

// The machine is asked on its own path with its own credential class, and its plan or refusal comes back.
func TestPlanConfigSyncAsksTheMachine(t *testing.T) {
	document := configsync.PlanRequest{MachineName: "laptop", RepositoryID: "cfgrepo_1", Mode: configsync.ModePullOnly}
	for name, tc := range map[string]struct {
		status  int
		body    string
		refused string
		failed  bool
	}{
		"plan":            {status: 200, body: `{"plan":{"revision":"r1","mode":"pull_only","automatic_updates":true,"path_rules":[]}}`},
		"refusal":         {status: 422, body: `{"error":{"status":409,"code":"config_sync_refused","message":"Fix the file."}}`, refused: "config_sync_refused"},
		"no plan":         {status: 200, body: `{}`, failed: true},
		"without support": {status: 404, body: `404 page not found`, failed: true},
	} {
		dispatcher := dispatcherTo(t, func(w http.ResponseWriter, r *http.Request, signer *mint.Provider) {
			claims, err := signer.VerifyCredential(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), testIssuer, "config_plan", time.Now().UTC())
			var got configsync.PlanRequest
			if err != nil || r.URL.Path != "/v1/config-plans" || claims.UserID != "user_1" || claims.MachineID != "machine_1" || json.NewDecoder(r.Body).Decode(&got) != nil || got != document {
				t.Errorf("%s: %s claims=%+v document=%+v err=%v", name, r.URL.Path, claims, got, err)
			}
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		})
		plan, err := dispatcher.PlanConfigSync(t.Context(), Request{ActorID: "user_1", MachineID: "machine_1", RequestID: "request_1", CorrelationID: "correlation_1"}, document)
		var refusal *Refusal
		switch {
		case tc.refused != "":
			if !errors.As(err, &refusal) || refusal.Code != tc.refused {
				t.Errorf("%s: %v", name, err)
			}
		case tc.failed:
			if !errors.Is(err, ErrMachineUnreachable) {
				t.Errorf("%s: %v", name, err)
			}
		case err != nil || plan.Revision != "r1" || plan.Mode != configsync.ModePullOnly || !plan.AutomaticUpdates:
			t.Errorf("%s: %+v %v", name, plan, err)
		}
	}
}

func TestPlanConfigSyncAsksNoMachineOffline(t *testing.T) {
	dispatcher := dispatcherTo(t, func(http.ResponseWriter, *http.Request, *mint.Provider) { t.Error("a machine was asked") })
	dispatcher.resolve = func(context.Context, Request, call) (route, error) { return route{}, ErrMachineOffline }
	if _, err := dispatcher.PlanConfigSync(t.Context(), Request{ActorID: "user_1", MachineID: "machine_1"}, configsync.PlanRequest{}); !errors.Is(err, ErrMachineOffline) {
		t.Fatal(err)
	}
}
