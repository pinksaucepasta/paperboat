package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// covR2ConfigSSHSetup starts a fake control plane serving the managed SSH target for machine_1
// (reconciliation version 7 at serverPort, without the OS user, as for somebody with only machine_manage), a test CLI profile pointing at it, and optionally the
// local machine registration. It returns the recorder, the state root and the config path.
func covR2ConfigSSHSetup(t *testing.T, serverPort uint16, seedRegistration bool) (*covR2ConfigRecorder, string, string) {
	t.Helper()
	root := t.TempDir()
	stateRoot := testRuntimeRoot(t, filepath.Join(root, "state"))
	recorder := &covR2ConfigRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder.addRequest()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/machines/machine_1/ssh-target":
			recorder.addSSHGet(r.URL.Query().Get("machine_generation"))
			writeAPIData(t, w, api.ManagedSSHTarget{
				Type: "machine_target", Version: 1, MachineID: "machine_1", MachineGeneration: 1,
				Port: serverPort, ReconciliationVersion: 7,
			})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/machines/machine_1/ssh-target":
			var body struct {
				MachineGeneration             uint64 `json:"machine_generation"`
				Port                          uint16 `json:"port"`
				ExpectedReconciliationVersion uint64 `json:"expected_reconciliation_version"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			recorder.addPut(covR2ConfigSSHPut{
				Generation: body.MachineGeneration, ExpectedVersion: body.ExpectedReconciliationVersion,
				Port: body.Port, IdempotencyKey: r.Header.Get("Idempotency-Key"),
				Authorization: r.Header.Get("Authorization"),
			})
			writeAPIData(t, w, api.ManagedSSHTarget{
				Type: "machine_target", Version: 1, MachineID: "machine_1", MachineGeneration: 1,
				Port: body.Port, ReconciliationVersion: body.ExpectedReconciliationVersion + 1,
			})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, server.URL)
	if seedRegistration {
		covR2ConfigSeedRegistration(t, stateRoot, server.URL, serverPort)
	}
	return recorder, stateRoot, configPath
}

// `pb config set ssh-target-port` must reconcile the server-side target only when the port actually
// changes, and must save the new port locally even though nothing answers on it yet.
func TestCovR2ConfigSetSSHTargetPortSyncsServerOnlyOnChange(t *testing.T) {
	t.Run("changed port reconciles the server once and saves locally despite no listener", func(t *testing.T) {
		newPort := covR2ConfigFreePort(t)
		recorder, stateRoot, configPath := covR2ConfigSSHSetup(t, 22, true)

		stdout, combined, err := covR2ConfigExecute(t, "--config", configPath, "config", "set", "ssh-target-port", fmt.Sprint(newPort), "--json")
		if err != nil {
			t.Fatalf("set ssh-target-port failed: %v\n%s", err, combined)
		}
		gets, generation := recorder.sshGetSnapshot()
		if gets != 1 || generation != "1" {
			t.Fatalf("server target reads = %d (generation %q), want exactly one at generation 1", gets, generation)
		}
		puts := recorder.putsSnapshot()
		if len(puts) != 1 {
			t.Fatalf("server target updates = %d, want exactly one", len(puts))
		}
		put := puts[0]
		if put.Generation != 1 || put.ExpectedVersion != 7 || put.Port != newPort {
			t.Fatalf("update = generation %d expected_reconciliation_version %d port %d, want 1/7/%d", put.Generation, put.ExpectedVersion, put.Port, newPort)
		}
		if !strings.HasPrefix(put.IdempotencyKey, "operation_") {
			t.Fatalf("update Idempotency-Key = %q, want a generated operation key", put.IdempotencyKey)
		}
		if put.Authorization != "Bearer token" {
			t.Fatalf("update authorization = %q, want the signed-in profile token", put.Authorization)
		}
		if got := covR2ConfigRegistrationPort(t, stateRoot); got != newPort {
			t.Fatalf("local registration SSH port = %d, want %d", got, newPort)
		}
		data := covR2ConfigData(t, stdout)
		if data["key"] != "ssh-target-port" || data["port"] != float64(newPort) || data["updated"] != true {
			t.Fatalf("reported setting = %v, want key ssh-target-port, port %d, updated true", data, newPort)
		}
		// The port was just closed on purpose: nothing answers there, and that must not fail the set.
		if data["port_answering"] != false {
			t.Fatalf("port_answering = %v, want false for a port with no listener", data["port_answering"])
		}
	})

	t.Run("same port skips the server update", func(t *testing.T) {
		port := covR2ConfigFreePort(t)
		recorder, stateRoot, configPath := covR2ConfigSSHSetup(t, port, true)

		_, combined, err := covR2ConfigExecute(t, "--config", configPath, "config", "set", "ssh-target-port", fmt.Sprint(port), "--json")
		if err != nil {
			t.Fatalf("set ssh-target-port failed: %v\n%s", err, combined)
		}
		if gets, _ := recorder.sshGetSnapshot(); gets != 1 {
			t.Fatalf("server target reads = %d, want exactly one", gets)
		}
		if puts := recorder.putsSnapshot(); len(puts) != 0 {
			t.Fatalf("server target updates = %d (%+v), want none when the port is unchanged", len(puts), puts)
		}
		if got := covR2ConfigRegistrationPort(t, stateRoot); got != port {
			t.Fatalf("local registration SSH port = %d, want %d", got, port)
		}
	})

	t.Run("unenrolled machine is refused before any server call", func(t *testing.T) {
		recorder, _, configPath := covR2ConfigSSHSetup(t, 22, false)

		_, combined, err := covR2ConfigExecute(t, "--config", configPath, "config", "set", "ssh-target-port", "2201", "--json")
		if err == nil {
			t.Fatalf("set on a machine with no registration succeeded output:\n%s", combined)
		}
		if !strings.Contains(combined, "could not read this machine's registration") {
			t.Fatalf("refusal = %q, want the unreadable-registration refusal", combined)
		}
		if got := recorder.totalRequests(); got != 0 {
			t.Fatalf("server requests = %d, want none before the registration check passes", got)
		}
	})
}
