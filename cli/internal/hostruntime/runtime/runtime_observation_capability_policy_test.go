//go:build darwin || linux || windows

package runtime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// The server's answer carries the on/off set of the machine's home policy; one answer applies it (no acknowledgement
// round trip), and an answer without it is refused before the readiness receipt.
func TestRuntimeObservationAppliesPolicyCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		ok           bool
		requests     int32
	}{
		// Managed SSH turning on changes what the observation reports (ssh_host): it is sent again at once.
		{"applied", `{"data":{"machine_capabilities":{"schema":"paperboat.machine-capabilities/v1","desired":{"managed_ssh":true,"exec":true}}}}`, true, 2},
		{"missing", `{"data":{}}`, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(tc.answer))
			}))
			defer backend.Close()
			controller := newMachineCapabilityController(nil)
			sender := &runtimeObservationSender{endpoint: backend.URL + "/v1/runtime-observations", tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_capabilities", nil }, environmentID: "environment_fixture", machineID: "machine_fixture", reporterVersion: "test", workerGeneration: 1, client: backend.Client(), receiptPath: filepath.Join(t.TempDir(), "runtime", "server-heartbeat.json"), capabilitiesController: controller}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			err := sender.Send(ctx)
			_, receiptErr := os.Stat(sender.receiptPath)
			if calls.Load() != tc.requests {
				t.Fatalf("requests=%d, want %d", calls.Load(), tc.requests)
			}
			if tc.ok != (err == nil && receiptErr == nil) {
				t.Fatalf("send=%v receipt=%v", err, receiptErr)
			}
			if tc.ok && (!controller.Enabled("ssh.v1") || !controller.Enabled("exec.v1") || controller.Enabled("terminal.v1")) {
				t.Fatal("the answer's policy was not applied")
			}
		})
	}
}
