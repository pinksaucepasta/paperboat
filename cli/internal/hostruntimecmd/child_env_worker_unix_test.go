//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	runtimeconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/execprocess"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

type childEnvSessions struct{ session.Service }

type childEnvExecutions struct{ execprocess.Service }

// The runtime worker inherits the host child's environment, which is exactly paperboatd's childEnvironment (runHostChild
// adds nothing the worker reads). The worker's production host must build from it alone: the container e2e restarted
// the host child in a loop on ca03d3b1c6 because the worker required PAPERBOAT_MACHINE_ID, then PAPERBOAT_UPDATED_SOCKET,
// which only the removed hostd unit wrote. The machine id is the enrolled identity's, and a registration of another
// machine is still refused; with its own registration the host builds without any error.
func TestWorkerBuildsFromTheChildEnvironment(t *testing.T) {
	// A short root of its own: the worker's state (and any socket below it) stays under the macOS path limit, and
	// nothing of an installed machine is read or removed. HOME is the same directory, as the login user's is.
	root := shorttemp.Dir(t) // symlink-free (macOS /tmp is a link) and short
	t.Setenv(localtestroot.EnvName, root)
	t.Setenv("HOME", root)
	// The control plane registers the machine's endpoint and leaves its approval pending, which the worker starts on.
	control := pendingPeerIdentityServer(t)
	caFile := filepath.Join(root, "control-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: control.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PAPERBOAT_CONTROL_CA_FILE", caFile) // an administrator's CA setting, which childEnvironment passes on
	account := childAccount{Name: "alice", UID: 1000, GID: 1000, Home: root, Shell: "/bin/sh"}
	record := statedir.Install{LoginUser: "alice", ControlURL: control.URL}
	values := map[string]string{}
	for _, entry := range (&unixPlatform{root: true}).childEnvironment(account, record, nil) {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	values[hostruntime.ListenAddressEnv] = freeLoopbackAddress(t) // hostd adds it for the worker
	environ := func(name string) string { return values[name] }
	config, err := runtimeconfig.FromEnv("test", environ)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(config.StateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "inbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The enrolled identity names the machine's own key, so the key store comes first.
	store, err := runtimeidentity.Open(runtimeidentity.Config{StateRoot: config.StateRoot})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	identity, _ := json.Marshal(map[string]any{"version": 1, "helper_id": "hlp_1", "machine_id": "machine_1", "environment_id": "env_1",
		"credential": strings.Repeat("c", 40), "expires_at": time.Now().Add(time.Hour), "key_id": key.ID})
	if err := os.WriteFile(filepath.Join(config.StateRoot, "runtime-identity.json"), identity, 0o600); err != nil {
		t.Fatal(err)
	}
	// No registration yet: the worker got past the machine id and stops at the registration.
	if _, err := hostruntime.NewProductionFeatureHost(context.Background(), "test", environ, childEnvSessions{}, childEnvExecutions{}, nil, 0); !errors.Is(err, hostruntime.ErrProductionInvalid) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("from the child environment: %v, want the missing registration", err)
	}
	if err := store.SaveRegistration(runtimeidentity.Registration{AccountID: "acct_1", ServerURL: record.ControlURL, MachineID: "machine_2", EnvironmentID: "env_1",
		PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()), InboxPath: filepath.Join(root, "inbox"), InstallationGeneration: 1, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := hostruntime.NewProductionFeatureHost(context.Background(), "test", environ, childEnvSessions{}, childEnvExecutions{}, nil, 0); !errors.Is(err, hostruntime.ErrProductionInvalid) || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a registration of another machine: %v, want refused", err)
	}
	if err := store.SaveRegistration(runtimeidentity.Registration{AccountID: "acct_1", ServerURL: record.ControlURL, MachineID: "machine_1", EnvironmentID: "env_1",
		PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()), InboxPath: filepath.Join(root, "inbox"), InstallationGeneration: 1, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// The feature worker reuses the agent token the host child wrote for it.
	if err := os.MkdirAll(filepath.Join(config.StateRoot, "agent"), 0o700); err != nil {
		t.Fatal(err)
	}
	rawToken := make([]byte, 32)
	if _, err := rand.Read(rawToken); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config.StateRoot, "agent", "token"), []byte(base64.RawURLEncoding.EncodeToString(rawToken)), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	host, err := hostruntime.NewProductionFeatureHost(ctx, "test", environ, childEnvSessions{}, childEnvExecutions{}, nil, 0)
	if err != nil {
		t.Fatalf("the worker did not build from the child environment: %v", err)
	}
	if err := host.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

// pendingPeerIdentityServer answers the machine endpoint registration (POST /v1/machine-peer-identity) with the
// submitted certificate for acct_1/machine_1, and its status with a pending approval; every other path is 404.
func pendingPeerIdentityServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Generation  uint64 `json:"generation"`
			Certificate string `json:"certificate"`
		}
		if r.Method != http.MethodPost || r.Header.Get("X-Paperboat-Machine-Proof") == "" || json.NewDecoder(r.Body).Decode(&request) != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/machine-peer-identity":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"account_id": "acct_1", "endpoint_id": "machine_1",
				"role": "machine", "generation": request.Generation, "certificate": request.Certificate}})
		case "/v1/machine-peer-identity/status":
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"state": "pending"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}
