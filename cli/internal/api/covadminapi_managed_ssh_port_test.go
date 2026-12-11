package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

func TestCovAdminAPIUpdateManagedSSHTargetPortSendsPUTWithIdempotencyKey(t *testing.T) {
	want := ManagedSSHTarget{Type: "machine_target", Version: 1, MachineID: "machine_1", MachineGeneration: 4, OSUser: "deploy", Port: 2222, ReconciliationVersion: 8}
	var recorded struct {
		mu     sync.Mutex
		method string
		path   string
		auth   string
		idem   string
		body   string
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		recorded.mu.Lock()
		recorded.method, recorded.path = r.Method, r.URL.Path
		recorded.auth = r.Header.Get("Authorization")
		recorded.idem = r.Header.Get("Idempotency-Key")
		recorded.body = string(body)
		recorded.mu.Unlock()
		writeData(w, http.StatusOK, want)
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	target, err := client.UpdateManagedSSHTargetPort(ctx, "machine_1", 4, 7, 2222, "cov-op-1")
	if err != nil {
		t.Fatal(err)
	}
	if target != want {
		t.Fatalf("target=%+v, want %+v", target, want)
	}
	recorded.mu.Lock()
	defer recorded.mu.Unlock()
	if recorded.method != http.MethodPut || recorded.path != "/v1/machines/machine_1/ssh-target" {
		t.Fatalf("request=%s %s, want PUT /v1/machines/machine_1/ssh-target", recorded.method, recorded.path)
	}
	if recorded.auth != "Bearer token" || recorded.idem != "cov-op-1" {
		t.Fatalf("auth=%q idempotency-key=%q", recorded.auth, recorded.idem)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(recorded.body), &body); err != nil {
		t.Fatalf("body %q: %v", recorded.body, err)
	}
	if len(body) != 3 || body["machine_generation"] != float64(4) || body["port"] != float64(2222) || body["expected_reconciliation_version"] != float64(7) {
		t.Fatalf("body=%q", recorded.body)
	}
}

func TestCovAdminAPIUpdateManagedSSHTargetPortRejectsInvalidArgsWithoutHTTP(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeData(w, http.StatusOK, ManagedSSHTarget{Type: "machine_target", Version: 1, MachineID: "machine_1", MachineGeneration: 4, Port: 2222, ReconciliationVersion: 8})
	}))
	defer server.Close()
	client := New(server.URL, config.Credential{AccessToken: "token"}, server.Client())

	cases := []struct {
		name     string
		machine  string
		gen      uint64
		expected uint64
		port     uint16
		op       string
	}{
		{name: "empty machine", machine: "", gen: 4, expected: 7, port: 2222, op: "cov-op-1"},
		{name: "blank machine", machine: "  ", gen: 4, expected: 7, port: 2222, op: "cov-op-1"},
		{name: "zero generation", machine: "machine_1", gen: 0, expected: 7, port: 2222, op: "cov-op-1"},
		{name: "zero expected version", machine: "machine_1", gen: 4, expected: 0, port: 2222, op: "cov-op-1"},
		{name: "zero port", machine: "machine_1", gen: 4, expected: 7, port: 0, op: "cov-op-1"},
		{name: "empty operation", machine: "machine_1", gen: 4, expected: 7, port: 2222, op: ""},
		{name: "blank operation", machine: "machine_1", gen: 4, expected: 7, port: 2222, op: "  "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			target, err := client.UpdateManagedSSHTargetPort(ctx, tc.machine, tc.gen, tc.expected, tc.port, tc.op)
			if err == nil || err.Error() != "valid managed SSH target update is required" {
				t.Fatalf("err=%v, want the invalid-update refusal", err)
			}
			if target != (ManagedSSHTarget{}) {
				t.Fatalf("target=%+v, want the zero target", target)
			}
		})
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("invalid args reached the server %d times, want 0", got)
	}
}

func TestCovAdminAPIUpdateManagedSSHTargetPortRejectsMismatchedResponse(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ManagedSSHTarget)
	}{
		{name: "port", mutate: func(m *ManagedSSHTarget) { m.Port = 9999 }},
		{name: "reconciliation version not advanced", mutate: func(m *ManagedSSHTarget) { m.ReconciliationVersion = 7 }},
		{name: "reconciliation version skipped", mutate: func(m *ManagedSSHTarget) { m.ReconciliationVersion = 9 }},
		{name: "machine", mutate: func(m *ManagedSSHTarget) { m.MachineID = "machine_other" }},
		{name: "generation", mutate: func(m *ManagedSSHTarget) { m.MachineGeneration = 5 }},
		{name: "type", mutate: func(m *ManagedSSHTarget) { m.Type = "other_target" }},
		{name: "version", mutate: func(m *ManagedSSHTarget) { m.Version = 2 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			answer := ManagedSSHTarget{Type: "machine_target", Version: 1, MachineID: "machine_1", MachineGeneration: 4, OSUser: "deploy", Port: 2222, ReconciliationVersion: 8}
			tc.mutate(&answer)
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				writeData(w, http.StatusOK, answer)
			}))
			defer server.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			client := New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
			target, err := client.UpdateManagedSSHTargetPort(ctx, "machine_1", 4, 7, 2222, "cov-op-1")
			if err == nil || err.Error() != "paperboat-server returned an invalid managed SSH target update" {
				t.Fatalf("err=%v, want the invalid-update refusal", err)
			}
			if target != (ManagedSSHTarget{}) {
				t.Fatalf("target=%+v, want the zero target", target)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("server calls=%d, want 1 (the refusal must follow the reply, not precede it)", got)
			}
		})
	}
}
