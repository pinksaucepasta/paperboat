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
	status, refusal := http.StatusOK, ""
	accepted := `{"data":{"machine_services_policy":{"generation":4,"automatic_discovery_enabled":true}}}`
	var announced api.MachineServicesSnapshot
	var requests int
	var during func()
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
		requests++
		if during != nil {
			during()
		}
		if status != http.StatusOK && (body.MachineServices.BootID != "" || refusal != "machine_services_conflict") {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"code":"` + refusal + `"}}`))
			return
		}
		if body.MachineServices.BootID != "" {
			announced = body.MachineServices
		}
		_, _ = w.Write([]byte(accepted))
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
	if announced.Generation <= before.Generation+100 {
		t.Fatalf("generation %d after %d: the old worker, still announcing, can overtake it", announced.Generation, before.Generation)
	}
	continued := announced
	continued.Generation = before.Generation
	if !reflect.DeepEqual(continued, before) {
		t.Fatalf("the next worker announced %+v after %+v", announced, before)
	}
	if err := next.validateMachineService(t.Context(), grant); err != nil {
		t.Fatalf("the next worker refused a grant of the last one: %v", err)
	}

	successor := announced.Generation
	refused := func() uint64 {
		t.Helper()
		if err := old.Send(t.Context()); err == nil {
			t.Fatal("a refused observation succeeded")
		}
		return old.machineServicesObservation(t.Context()).Generation
	}
	status, refusal = http.StatusConflict, "machine_services_conflict" // the next worker announced first
	if generation := refused(); generation >= successor {
		t.Fatalf("the replaced worker announces generation %d over its successor's %d", generation, successor)
	}
	send(old) // still reports that the machine is there, without the ports
	if err := old.validateMachineService(t.Context(), grant); err != nil {
		t.Fatalf("a refused stale announcement withdrew the port of an open connection: %v", err)
	}
	old.machineServicesConflictAt = time.Now().Add(-machineServicesSuccessorWait) // and no takeover came of it
	if generation := refused(); generation <= successor {
		t.Fatalf("a worker whose successor failed stays refused at generation %d below %d", generation, successor)
	}

	service := &runtimeObservationService{sender: old, interval: time.Hour, timeout: 10 * time.Second}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	service.Retire(t.Context())
	sent := requests
	if err := service.Shutdown(t.Context()); err != nil || requests != sent {
		t.Fatalf("a retired worker reported again: %d requests, %v", requests-sent, err)
	}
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
	// Kept is what the server took, not what the worker counted up meanwhile; nothing once it refused the ports.
	during = func() {
		fresh.machineServicesMu.Lock()
		fresh.machineServicesGeneration += 7
		fresh.machineServicesMu.Unlock()
	}
	send(fresh)
	during = nil
	if kept, err := readMachineServicesHandover(path); err != nil || kept.Generation != announced.Generation {
		t.Fatalf("kept generation %d (%v), the server took %d", kept.Generation, err, announced.Generation)
	}

	rebooted := worker("process_rebooted", false)
	rebooted.osBootID = "os_b"
	rebooted.takeOverMachineServices(path, true)
	if got := rebooted.machineServicesBootID(); got != "process_rebooted" {
		t.Fatalf("a rebooted machine continued %s", got)
	}

	send(fresh)
	stranger := worker("process_failed", true)
	stranger.osBootID = "os_b"
	stranger.takeOverMachineServices(path, true)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a takeover that read nothing deleted the running worker's announcement: %v", err)
	}
	accepted = `{"data":{"auxiliary_rejections":[{"observation":"machine_services","code":"machine_service_limit_reached"}]}}`
	send(fresh)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a refused announcement is kept for the next worker: %v", err)
	}

	accepted = `{"data":{"machine_services_policy":{"generation":4,"automatic_discovery_enabled":true}}}`
	send(fresh)
	send(fresh)
	grant.BootID, grant.AnnouncementGeneration = announced.BootID, int64(announced.Generation)
	if err := fresh.validateMachineService(t.Context(), grant); err != nil {
		t.Fatal(err)
	}
	status, refusal = http.StatusConflict, "lazy_access_conflict"
	if err := fresh.Send(t.Context()); err == nil {
		t.Fatal("a refused observation succeeded")
	}
	fresh.machineServicesObservation(t.Context())
	if err := fresh.validateMachineService(t.Context(), grant); err == nil {
		t.Fatal("another refusal than the stale announcement kept the ports open")
	}
}
