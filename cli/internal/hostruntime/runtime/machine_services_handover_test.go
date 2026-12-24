//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
)

// An update replaces the worker while private connections run: the next worker continues the announcement their grants
// are bound to, and the retiring one neither withdraws its ports nor refuses a grant of its successor.
func TestPrivateGrantsOutliveTheWorkerThatAnnouncedThem(t *testing.T) {
	status := http.StatusOK
	var announced api.MachineServicesSnapshot
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/runtime-machine-services/authorize" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"expires_at": time.Now().Add(time.Minute)}})
			return
		}
		var body struct {
			MachineServices api.MachineServicesSnapshot `json:"machine_services"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		announced = body.MachineServices
		_, _ = w.Write([]byte(`{"data":{"machine_services_policy":{"generation":4,"automatic_discovery_enabled":true}}}`))
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), machineServicesHandoverFile)
	worker := func(boot string, takeover bool) *runtimeObservationSender {
		s := &runtimeObservationSender{endpoint: server.URL + "/v1/runtime-observations", machineID: "machine_a", environmentID: "env_a", installationGeneration: 7, osBootID: "os_a", lazyBootID: boot, lazyStartedAt: time.Now().UTC(),
			tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_a", nil }, client: server.Client(),
			machineServicesDiscover: func(context.Context) ([]machineservices.Service, error) {
				return []machineservices.Service{{Port: 3000, Loopback: "127.0.0.1"}}, nil
			}}
		s.takeOverMachineServices(path, takeover)
		return s
	}
	send := func(s *runtimeObservationSender) {
		t.Helper()
		if err := s.Send(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	old := worker("process_old", false)
	send(old) // the answer carries the port policy
	send(old)
	before := announced
	if before.BootID != "process_old" || len(before.Services) != 1 {
		t.Fatalf("announced %+v", before)
	}
	if info, err := os.Stat(path); err != nil || goruntime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("handover file: %v %v", info, err)
	}
	grant := nativeprivate.Binding{Schema: nativeprivate.SchemaV1, ResourceKind: "machine_service", ResourceID: "machine_a", OwnerEndpointID: "machine_a", RouteID: "tcp:3000", ResourceGeneration: 1, RouteGeneration: 1, TargetGeneration: 1, Protocol: "tcp", TargetScheme: "tcp", TargetAddress: "127.0.0.1:3000", ExpiresAt: time.Now().Add(time.Minute), InstallationGeneration: 7, BootID: before.BootID, PolicyGeneration: 2, AnnouncementGeneration: int64(before.Generation), UserID: "user_a", CLIClientSessionID: "cli_a", AccessSessionID: "access_a"}

	next := worker("process_next", true)
	send(next)
	if !reflect.DeepEqual(announced, before) {
		t.Fatalf("the next worker announced %+v after %+v", announced, before)
	}
	if err := next.validateMachineService(t.Context(), grant); err != nil {
		t.Fatalf("the next worker refused a grant of the last one: %v", err)
	}

	status = http.StatusConflict // the next worker announced first
	if err := old.Send(t.Context()); err == nil {
		t.Fatal("a refused observation succeeded")
	}
	old.machineServicesObservation(t.Context())
	if err := old.validateMachineService(t.Context(), grant); err != nil {
		t.Fatalf("a refused stale announcement withdrew the port of an open connection: %v", err)
	}
	(&runtimeObservationService{sender: old}).Retire()
	grant.AnnouncementGeneration += 5
	if err := old.validateMachineService(t.Context(), grant); err != nil {
		t.Fatalf("the retiring worker refused a grant of its successor: %v", err)
	}

	status = http.StatusOK
	fresh := worker("process_fresh", false)
	send(fresh)
	if announced.BootID != "process_fresh" {
		t.Fatalf("a start that took nothing over continued %s", announced.BootID)
	}
	send(worker("process_after", true))
	if announced.BootID != "process_fresh" {
		t.Fatalf("a takeover announced %s", announced.BootID)
	}
	rebooted := worker("process_rebooted", false)
	rebooted.osBootID = "os_b"
	rebooted.takeOverMachineServices(path, true)
	if got := rebooted.machineServicesBootID(); got != "process_rebooted" {
		t.Fatalf("a rebooted machine continued %s", got)
	}
}
