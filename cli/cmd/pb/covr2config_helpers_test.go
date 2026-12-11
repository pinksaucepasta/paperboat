package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
)

// covR2ConfigRecorder is the mutex-guarded record of calls a fake API server (its own goroutines)
// and a substituted local seam (the command goroutine) made during one test.
type covR2ConfigRecorder struct {
	mu                    sync.Mutex
	calls                 []string
	requests              int
	sshGets               int
	sshGetGeneration      string
	puts                  []covR2ConfigSSHPut
	deleteExpectedVersion string
	forceRequests         []api.ConfigForceRequest
}

type covR2ConfigSSHPut struct {
	Generation      uint64
	ExpectedVersion uint64
	Port            uint16
	IdempotencyKey  string
	Authorization   string
}

func (r *covR2ConfigRecorder) addRequest() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests++
}

func (r *covR2ConfigRecorder) totalRequests() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests
}

func (r *covR2ConfigRecorder) addCall(call string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *covR2ConfigRecorder) callsSnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func (r *covR2ConfigRecorder) addSSHGet(generation string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sshGets++
	r.sshGetGeneration = generation
}

func (r *covR2ConfigRecorder) sshGetSnapshot() (int, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sshGets, r.sshGetGeneration
}

func (r *covR2ConfigRecorder) addPut(put covR2ConfigSSHPut) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.puts = append(r.puts, put)
}

func (r *covR2ConfigRecorder) putsSnapshot() []covR2ConfigSSHPut {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]covR2ConfigSSHPut(nil), r.puts...)
}

func (r *covR2ConfigRecorder) setDeleteExpectedVersion(version string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deleteExpectedVersion = version
}

func (r *covR2ConfigRecorder) deleteExpectedVersionSnapshot() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deleteExpectedVersion
}

func (r *covR2ConfigRecorder) addForce(request api.ConfigForceRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forceRequests = append(r.forceRequests, request)
}

func (r *covR2ConfigRecorder) forceSnapshot() []api.ConfigForceRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]api.ConfigForceRequest(nil), r.forceRequests...)
}

// covR2ConfigExecute runs the command like a user would and returns stdout plus the combined
// stdout+stderr text (where a failure envelope or message may land). It goes through run, not
// root.Execute: the root command silences errors, and run is what renders a refusal (a --json
// error envelope on stdout, `pb: ...` on stderr otherwise) and turns it into an exit code.
func covR2ConfigExecute(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	var err error
	if code := run(context.Background(), args, &stdout, &stderr); code != 0 {
		err = fmt.Errorf("pb exited %d", code)
	}
	return stdout.String(), stdout.String() + stderr.String(), err
}

// covR2ConfigData decodes a successful command's JSON object: the data object of a
// {ok:true,data:{...}} envelope (writeCLIJSON commands), or the whole flat {"version":"1",...}
// object the older config commands print directly.
func covR2ConfigData(t *testing.T, stdout string) map[string]any {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal([]byte(stdout), &raw); err != nil {
		t.Fatalf("stdout is not a JSON object: %v\n%s", err, stdout)
	}
	ok, hasOK := raw["ok"].(bool)
	if hasOK {
		if !ok {
			t.Fatalf("command did not report success: %s", stdout)
		}
		if data, isObject := raw["data"].(map[string]any); isObject {
			return data
		}
		t.Fatalf("success envelope carries no data object: %s", stdout)
	}
	return raw
}

func covR2ConfigFreePort(t *testing.T) uint16 {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func covR2ConfigSeedRegistration(t *testing.T, stateRoot, serverURL string, sshPort uint16) {
	t.Helper()
	store, err := identity.Open(identity.Config{StateRoot: stateRoot})
	if err != nil {
		t.Fatal(err)
	}
	registration := identity.Registration{
		ServerURL: serverURL, MachineID: "machine_1", EnvironmentID: "machine_1",
		PublicKeyID: store.Current().ID, PublicIdentityKey: "key",
		InboxPath:              filepath.Join(stateRoot, "inbox"),
		InstallationGeneration: 1,
		SSHUser:                "pb",
		SSHPort:                sshPort,
		UpdatedAt:              time.Now().UTC(),
	}
	if err := store.SaveRegistration(registration); err != nil {
		t.Fatal(err)
	}
}

func covR2ConfigRegistrationPort(t *testing.T, stateRoot string) uint16 {
	t.Helper()
	store, err := identity.Open(identity.Config{StateRoot: stateRoot})
	if err != nil {
		t.Fatal(err)
	}
	registration, err := store.Registration()
	if err != nil {
		t.Fatal(err)
	}
	return registration.SSHPort
}
