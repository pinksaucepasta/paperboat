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

type covR2ApiRecordedRegisterRequest struct {
	mu     sync.Mutex
	method string
	path   string
	auth   string
	idem   string
	body   string
}

func TestCovR2ApiRegisterManagedSSHTargetSendsPUTWithIdempotencyKey(t *testing.T) {
	want := ManagedSSHTarget{Type: "machine_target", Version: 1, MachineID: "machine_1", MachineGeneration: 4, OSUser: "deploy", Port: 2222, ReconciliationVersion: 3}
	var recorded covR2ApiRecordedRegisterRequest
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
	target, err := client.RegisterManagedSSHTarget(ctx, "machine_1", 4, "deploy", 2222, "cov-r2-api-op-1")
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
	if recorded.auth != "Bearer token" || recorded.idem != "cov-r2-api-op-1" {
		t.Fatalf("auth=%q idempotency-key=%q", recorded.auth, recorded.idem)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(recorded.body), &body); err != nil {
		t.Fatalf("body %q: %v", recorded.body, err)
	}
	if len(body) != 3 || body["machine_generation"] != float64(4) || body["os_user"] != "deploy" || body["port"] != float64(2222) {
		t.Fatalf("body=%q", recorded.body)
	}
}

func TestCovR2ApiRegisterManagedSSHTargetRejectsInvalidArgsWithoutHTTP(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeData(w, http.StatusOK, ManagedSSHTarget{Type: "machine_target", Version: 1, MachineID: "machine_1", MachineGeneration: 4, OSUser: "deploy", Port: 2222, ReconciliationVersion: 3})
	}))
	defer server.Close()
	client := New(server.URL, config.Credential{AccessToken: "token"}, server.Client())

	cases := []struct {
		name    string
		machine string
		gen     uint64
		user    string
		port    uint16
		op      string
	}{
		{name: "empty machine", machine: "", gen: 4, user: "deploy", port: 2222, op: "cov-r2-api-op-1"},
		{name: "blank machine", machine: "  ", gen: 4, user: "deploy", port: 2222, op: "cov-r2-api-op-1"},
		{name: "zero generation", machine: "machine_1", gen: 0, user: "deploy", port: 2222, op: "cov-r2-api-op-1"},
		{name: "empty user", machine: "machine_1", gen: 4, user: "", port: 2222, op: "cov-r2-api-op-1"},
		{name: "blank user", machine: "machine_1", gen: 4, user: "  ", port: 2222, op: "cov-r2-api-op-1"},
		{name: "zero port", machine: "machine_1", gen: 4, user: "deploy", port: 0, op: "cov-r2-api-op-1"},
		{name: "empty operation", machine: "machine_1", gen: 4, user: "deploy", port: 2222, op: ""},
		{name: "blank operation", machine: "machine_1", gen: 4, user: "deploy", port: 2222, op: "  "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			target, err := client.RegisterManagedSSHTarget(ctx, tc.machine, tc.gen, tc.user, tc.port, tc.op)
			if err == nil || err.Error() != "valid managed SSH target registration is required" {
				t.Fatalf("err=%v, want the invalid-registration refusal", err)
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

func TestCovR2ApiRegisterManagedSSHTargetRejectsMismatchedResponse(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ManagedSSHTarget)
	}{
		{name: "port", mutate: func(m *ManagedSSHTarget) { m.Port = 9999 }},
		{name: "user", mutate: func(m *ManagedSSHTarget) { m.OSUser = "other" }},
		{name: "reconciliation version zero", mutate: func(m *ManagedSSHTarget) { m.ReconciliationVersion = 0 }},
		{name: "machine", mutate: func(m *ManagedSSHTarget) { m.MachineID = "machine_other" }},
		{name: "generation", mutate: func(m *ManagedSSHTarget) { m.MachineGeneration = 5 }},
		{name: "type", mutate: func(m *ManagedSSHTarget) { m.Type = "other_target" }},
		{name: "version", mutate: func(m *ManagedSSHTarget) { m.Version = 2 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			answer := ManagedSSHTarget{Type: "machine_target", Version: 1, MachineID: "machine_1", MachineGeneration: 4, OSUser: "deploy", Port: 2222, ReconciliationVersion: 3}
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
			target, err := client.RegisterManagedSSHTarget(ctx, "machine_1", 4, "deploy", 2222, "cov-r2-api-op-1")
			if err == nil || err.Error() != "paperboat-server returned an invalid managed SSH target" {
				t.Fatalf("err=%v, want the invalid-target refusal", err)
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
