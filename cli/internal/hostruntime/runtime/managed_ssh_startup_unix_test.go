//go:build darwin || linux

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents/eventstest"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// F5-08: the last verified key stays through an outage at start and across a stop; recovery refreshes it.
func TestManagedSSHKeepsLastKeysDuringHTTPOutageAndRecovers(t *testing.T) {
	key := managedSSHTestPublicKey(t)
	home := managedSSHRuntimeTestHome(t)
	if _, err := reconcilePlatformAuthorizedKeys(home, uint32(os.Getuid()), &managedSSHCASet{CASetClaims: testCASetClaims([]string{key}, nil, 1)}); err != nil {
		t.Fatal(err)
	}
	var available atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Paperboat-Machine-Identity") == "" || r.Header.Get("X-Paperboat-Machine-Proof") == "" {
			w.WriteHeader(401)
			return
		}
		if !available.Load() {
			w.WriteHeader(501)
			return
		}
		var value any
		switch r.URL.Path {
		case "/v1/machines/machine_1/ssh-host-keys":
			if r.Method != http.MethodPut {
				w.WriteHeader(405)
				return
			}
			value = clientapi.ManagedSSHHostKeySet{Type: "host_key_set", Version: 1, SetID: "keyset_01234567-89ab-4cde-8fab-0123456789ab", MachineID: "machine_1", MachineGeneration: 4, ObservationGeneration: 9, Keys: []string{key}, State: "active", ReconciliationVersion: 1}
		case "/v1/machines/machine_1/ssh-user-cas":
			if r.Method != http.MethodPost {
				w.WriteHeader(405)
				return
			}
			value = clientapi.ManagedSSHUserCAs{Signed: signTestCASet([]string{key}, nil, 1)}
		default:
			w.WriteHeader(404)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": value})
	}))
	defer server.Close()
	service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: clientapi.New(server.URL, clientconfig.Credential{}, server.Client()), identity: &refreshingManagedSSHIdentity{}, registration: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}, workerGeneration: 9, publicKeys: []string{key}, home: home, ownerUID: uint32(os.Getuid()), interval: 10 * time.Millisecond, timeout: time.Second}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer service.Shutdown(context.Background())
	path := filepath.Join(home, ".ssh", "authorized_keys")
	assertKey := func(want bool) {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(key)) != want {
			t.Fatalf("managed key presence != %t", want)
		}
	}
	assertKey(true)
	available.Store(true)
	deadline := time.Now().Add(time.Second)
	for {
		raw, _ := os.ReadFile(path)
		if bytes.Contains(raw, []byte(key)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("authority recovery did not restore managed key")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := service.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertKey(true)
}

func TestManagedSSHInitialAuthorityPolicyAndLocalFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		retry bool
	}{
		{"unavailable", &clientapi.APIError{Status: 503}, true}, {"rate_limit", &clientapi.APIError{Status: 429}, true}, {"revoked", &clientapi.APIError{Status: 403}, false}, {"expired", clientapi.ErrUnauthenticated, false}, {"conflict", &clientapi.APIError{Status: 409}, false}, {"bad_response", errors.New("invalid response"), false}, {"cancelled", context.Canceled, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := managedSSHRuntimeTestHome(t)
			key := managedSSHTestPublicKey(t)
			if _, err := reconcilePlatformAuthorizedKeys(home, uint32(os.Getuid()), &managedSSHCASet{CASetClaims: testCASetClaims([]string{key}, nil, 1)}); err != nil {
				t.Fatal(err)
			}
			service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: &rotatingManagedSSHClient{observeErrors: []error{tc.err}, keys: [][]string{{key}}}, identity: &refreshingManagedSSHIdentity{}, registration: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}, workerGeneration: 9, publicKeys: []string{key}, home: home, ownerUID: uint32(os.Getuid()), interval: time.Hour, timeout: time.Second}
			err := service.Start(t.Context())
			defer service.Shutdown(context.Background())
			if (err == nil) != tc.retry {
				t.Fatalf("startup error=%v retry=%t", err, tc.retry)
			}
			raw, readErr := os.ReadFile(filepath.Join(home, ".ssh", "authorized_keys"))
			if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
				t.Fatal(readErr)
			}
			// F5-08: an unreachable authority keeps the last verified key; a rejection removes it.
			if kept := bytes.Contains(raw, []byte(key)); kept != tc.retry {
				t.Fatalf("key kept=%t after %s, want %t", kept, tc.name, tc.retry)
			}
		})
	}
	for _, authorityErr := range []error{&clientapi.APIError{Status: 403}, nil} {
		home := managedSSHRuntimeTestHome(t)
		if err := os.Symlink(t.TempDir(), filepath.Join(home, ".ssh")); err != nil {
			t.Fatal(err)
		}
		client := &rotatingManagedSSHClient{observeErrors: []error{authorityErr}, keys: [][]string{{managedSSHTestPublicKey(t)}}}
		service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: client, identity: &refreshingManagedSSHIdentity{}, registration: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}, workerGeneration: 9, publicKeys: []string{"ssh-ed25519 AAAA host"}, home: home, ownerUID: uint32(os.Getuid()), interval: time.Hour, timeout: time.Second}
		if err := service.Start(t.Context()); !errors.Is(err, ErrManagedSSHUnavailable) {
			t.Fatalf("unsafe local key path did not fail startup: %v", err)
		}
		if service.cancel != nil {
			t.Fatal("local write/cleanup failure started retry loop")
		}
	}
}

// With change delivery healthy, a machine whose first publish failed asked again only at the 5 min fallback, and nobody
// could pb ssh to it until then.
func TestManagedSSHRetriesItsFirstPublishAtOnce(t *testing.T) {
	_, subscriptions, _ := eventstest.Start(t, time.Hour, machineevents.TopicMachineAccess)
	for deadline := time.Now().Add(5 * time.Second); !subscriptions[0].Healthy(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("machine access subscription did not become healthy")
		}
	}
	key := managedSSHTestPublicKey(t)
	unavailable := &clientapi.APIError{Status: 503}
	client := &rotatingManagedSSHClient{observeErrors: []error{unavailable, unavailable}, keys: [][]string{{key}}}
	service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: client, identity: &refreshingManagedSSHIdentity{}, registration: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}, workerGeneration: 9, publicKeys: []string{key}, home: managedSSHRuntimeTestHome(t), ownerUID: uint32(os.Getuid()), interval: time.Hour, timeout: time.Second, events: subscriptions[0]}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer service.Shutdown(context.Background())
	for deadline := time.Now().Add(10 * time.Second); !service.ready.Load(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the first publish was not retried")
		}
	}
}
