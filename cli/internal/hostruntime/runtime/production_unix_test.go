//go:build darwin || linux

package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	peeridentityenrollment "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/peeridentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/preview"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

type testTokenSource struct{}

type runtimeObservationCarriers struct{}

type peerEnrollmentSequence struct {
	errors []error
	calls  int
}

func (s *peerEnrollmentSequence) Ensure(context.Context) error {
	s.calls++
	if len(s.errors) == 0 {
		return nil
	}
	err := s.errors[0]
	s.errors = s.errors[1:]
	return err
}

func (runtimeObservationCarriers) Hubs() ([]*preview.DataCarrierPreviewHub, <-chan struct{}) {
	return []*preview.DataCarrierPreviewHub{nil}, nil
}

func (testTokenSource) Token(context.Context) (string, error) { return "helper-identity", nil }

type testProofSource struct{ body []byte }

func (p *testProofSource) Proof(_ context.Context, _ string, method, path string, body []byte) ([]byte, error) {
	if method != http.MethodPost || path != "/v1/runtime-observations" {
		return nil, errors.New("wrong proof target")
	}
	p.body = append([]byte(nil), body...)
	return []byte("proof"), nil
}

type managedSSHTestIdentity struct {
	tokens []string
	proofs []managedSSHTestProof
}

type managedSSHTestProof struct {
	operationID string
	method      string
	path        string
	body        []byte
}

func (s *managedSSHTestIdentity) Token(context.Context) (string, error) {
	if len(s.tokens) == 0 {
		return "", errors.New("no managed SSH identity")
	}
	token := s.tokens[0]
	s.tokens = s.tokens[1:]
	return token, nil
}

func (s *managedSSHTestIdentity) Proof(_ context.Context, operationID, method, path string, body []byte) ([]byte, error) {
	s.proofs = append(s.proofs, managedSSHTestProof{operationID: operationID, method: method, path: path, body: append([]byte(nil), body...)})
	return []byte("proof-" + operationID), nil
}

type managedSSHTestClient struct {
	observedIdentity string
	observedProof    []byte
	keysIdentity     string
	keysProof        []byte
}

func (c *managedSSHTestClient) ObserveManagedSSHHostKeys(_ context.Context, machineID, identity, operationID string, generation, observation uint64, keys []string, proof []byte) (clientapi.ManagedSSHHostKeySet, error) {
	wantFingerprint := sha256.Sum256([]byte("host-set-one"))
	wantObserveOperation, _ := managedSSHInitialOperationIDs(runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}, 7, wantFingerprint)
	if machineID != "machine_1" || operationID != wantObserveOperation || generation != 4 || observation != 7 || len(keys) != 1 {
		return clientapi.ManagedSSHHostKeySet{}, errors.New("wrong host-key observation")
	}
	c.observedIdentity, c.observedProof = identity, append([]byte(nil), proof...)
	return clientapi.ManagedSSHHostKeySet{State: "active"}, nil
}

func (c *managedSSHTestClient) ManagedSSHUserCAs(_ context.Context, machineID, identity string, generation uint64, proof []byte) (clientapi.ManagedSSHUserCAs, error) {
	if machineID != "machine_1" || generation != 4 {
		return clientapi.ManagedSSHUserCAs{}, errors.New("wrong authorized-key request")
	}
	c.keysIdentity, c.keysProof = identity, append([]byte(nil), proof...)
	return clientapi.ManagedSSHUserCAs{Signed: "signed-ca-set"}, nil
}

func TestManagedSSHAuthorityUsesCurrentCredentialAndExactProofBodies(t *testing.T) {
	identity := &managedSSHTestIdentity{tokens: []string{"machine-credential-1", "machine-credential-2"}}
	client := &managedSSHTestClient{}
	registration := runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}
	fingerprint := sha256.Sum256([]byte("host-set-one"))
	observeOperationID, keyOperationID := managedSSHInitialOperationIDs(registration, 7, fingerprint)
	keys, active, err := reconcileManagedSSHAuthorityWithFingerprint(t.Context(), client, identity, registration, 7, fingerprint, []string{"ssh-ed25519 AAAA host"})
	if err != nil || !active || keys.Signed != "signed-ca-set" {
		t.Fatalf("keys=%#v active=%t err=%v", keys, active, err)
	}
	if client.observedIdentity != "machine-credential-1" || client.keysIdentity != "machine-credential-2" || len(identity.proofs) != 2 {
		t.Fatalf("identities=%q,%q proofs=%d", client.observedIdentity, client.keysIdentity, len(identity.proofs))
	}
	var observed struct {
		ObservationGeneration uint64   `json:"observation_generation"`
		PublicKeys            []string `json:"public_keys"`
	}
	if json.Unmarshal(identity.proofs[0].body, &observed) != nil || observed.ObservationGeneration != 7 || len(observed.PublicKeys) != 1 || identity.proofs[0].method != http.MethodPut || identity.proofs[0].path != "/v1/machines/machine_1/ssh-host-keys" {
		t.Fatalf("observation proof = %#v body=%s", identity.proofs[0], identity.proofs[0].body)
	}
	if string(identity.proofs[1].body) != "{}" || identity.proofs[1].method != http.MethodPost || identity.proofs[1].path != "/v1/machines/machine_1/ssh-user-cas" {
		t.Fatalf("authorized-key proof = %#v", identity.proofs[1])
	}
	if string(client.observedProof) != "proof-"+observeOperationID || string(client.keysProof) != "proof-"+keyOperationID {
		t.Fatalf("proofs=%q,%q", client.observedProof, client.keysProof)
	}
}

func TestManagedSSHInitialOperationIDsBindExactHostKeyFingerprint(t *testing.T) {
	registration := runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}
	first := sha256.Sum256([]byte("host-set-one"))
	second := sha256.Sum256([]byte("host-set-two"))
	observeFirst, keysFirst := managedSSHInitialOperationIDs(registration, 7, first)
	observeReplay, keysReplay := managedSSHInitialOperationIDs(registration, 7, first)
	observeSecond, keysSecond := managedSSHInitialOperationIDs(registration, 7, second)
	observeLater, keysLater := managedSSHInitialOperationIDs(registration, 8, first)
	if observeFirst != observeReplay || keysFirst != keysReplay {
		t.Fatalf("same fingerprint did not produce stable operation IDs: %q/%q vs %q/%q", observeFirst, keysFirst, observeReplay, keysReplay)
	}
	if observeFirst == observeSecond || keysFirst == keysSecond {
		t.Fatalf("different fingerprints reused operation IDs: %q/%q vs %q/%q", observeFirst, keysFirst, observeSecond, keysSecond)
	}
	if observeFirst == observeLater || keysFirst == keysLater {
		t.Fatalf("different observation generations reused operation IDs: %q/%q vs %q/%q", observeFirst, keysFirst, observeLater, keysLater)
	}
	registration.InstallationGeneration++
	observeReplacement, keysReplacement := managedSSHInitialOperationIDs(registration, 7, first)
	if observeReplacement == observeFirst || keysReplacement == keysFirst {
		t.Fatal("replacement installation reused prior observation identity")
	}
	if len(observeFirst) > 128 || len(keysFirst) > 128 {
		t.Fatalf("operation IDs exceed machine-proof bound: %d/%d", len(observeFirst), len(keysFirst))
	}
}

type rotatingManagedSSHClient struct {
	mu            sync.Mutex
	keys          [][]string
	calls         int
	hostStates    []string
	observeErrors []error
	hostCalls     int
	// observed holds the keys of each observation generation: like the server, the same generation with
	// other keys is a conflict.
	observed  map[uint64]string
	conflicts int
}

func (c *rotatingManagedSSHClient) ObserveManagedSSHHostKeys(_ context.Context, _, _, _ string, _, observation uint64, keys []string, _ []byte) (clientapi.ManagedSSHHostKeySet, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	index := c.hostCalls
	c.hostCalls++
	if c.observed == nil {
		c.observed = map[uint64]string{}
	}
	joined := strings.Join(keys, "\n")
	if previous, ok := c.observed[observation]; ok && previous != joined {
		c.conflicts++
		return clientapi.ManagedSSHHostKeySet{}, &clientapi.APIError{Status: http.StatusConflict, Code: "conflict"}
	}
	c.observed[observation] = joined
	if index < len(c.observeErrors) && c.observeErrors[index] != nil {
		return clientapi.ManagedSSHHostKeySet{}, c.observeErrors[index]
	}
	state := "active"
	if len(c.hostStates) > 0 {
		if index >= len(c.hostStates) {
			index = len(c.hostStates) - 1
		}
		state = c.hostStates[index]
	}
	return clientapi.ManagedSSHHostKeySet{State: state}, nil
}

func managedSSHRuntimeTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	return home
}

func (c *rotatingManagedSSHClient) ManagedSSHUserCAs(context.Context, string, string, uint64, []byte) (clientapi.ManagedSSHUserCAs, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	index := c.calls
	if index >= len(c.keys) {
		index = len(c.keys) - 1
	}
	c.calls++
	if len(c.keys[index]) == 0 {
		// A signed set always trusts a CA; a server answer without one is refused like any invalid set.
		return clientapi.ManagedSSHUserCAs{Signed: "no-trusted-ca"}, nil
	}
	return clientapi.ManagedSSHUserCAs{Signed: signTestCASet(c.keys[index], nil, uint64(index+1))}, nil
}

type refreshingManagedSSHIdentity struct {
	mu         sync.Mutex
	operations []string
}

func (s *refreshingManagedSSHIdentity) Token(context.Context) (string, error) {
	return "machine-credential", nil
}
func (s *refreshingManagedSSHIdentity) Proof(_ context.Context, operationID, _, _ string, _ []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.operations = append(s.operations, operationID)
	return []byte("proof-" + operationID), nil
}

func TestManagedSSHKeyReconcilerConvergesAddAndRevocation(t *testing.T) {
	key := managedSSHTestPublicKey(t)
	home := managedSSHRuntimeTestHome(t)
	client := &rotatingManagedSSHClient{keys: [][]string{{key}, nil}}
	identity := &refreshingManagedSSHIdentity{}
	service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: client, identity: identity, registration: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}, workerGeneration: 9, publicKeys: []string{"ssh-ed25519 AAAA host"}, home: home, ownerUID: uint32(os.Getuid()), interval: 10 * time.Millisecond, timeout: time.Second}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	path := filepath.Join(home, ".ssh", "authorized_keys")
	added, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(added, []byte(key)) {
		t.Fatalf("initial authorized_keys=%q error=%v", added, err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		updated, readErr := os.ReadFile(path)
		if readErr == nil && !bytes.Contains(updated, []byte(key)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("managed key was not revoked: %q error=%v", updated, readErr)
		}
		time.Sleep(5 * time.Millisecond)
	}
	identity.mu.Lock()
	operations := append([]string(nil), identity.operations...)
	identity.mu.Unlock()
	if len(operations) < 4 || operations[0] == operations[2] || !strings.Contains(operations[0], "-machine_1-4-9-refresh-") {
		t.Fatalf("proof operations=%v", operations)
	}
}

func TestManagedSSHKeyReconcilerActivatesPromotedHostWithoutRestart(t *testing.T) {
	key := managedSSHTestPublicKey(t)
	home := managedSSHRuntimeTestHome(t)
	client := &rotatingManagedSSHClient{hostStates: []string{"pending", "active"}, keys: [][]string{{key}}}
	identity := &refreshingManagedSSHIdentity{}
	service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: client, identity: identity, registration: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}, workerGeneration: 10, publicKeys: []string{"ssh-ed25519 AAAA host"}, home: home, ownerUID: uint32(os.Getuid()), interval: 10 * time.Millisecond, timeout: time.Second}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	// C066 (A): while the new host-key set is pending, the client keys stay, so pb ssh works right after
	// trust-host; the host is not ready until the set is promoted.
	path := filepath.Join(home, ".ssh", "authorized_keys")
	initial, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(initial, []byte(key)) {
		t.Fatalf("pending authorized_keys=%q error=%v", initial, err)
	}
	deadline := time.Now().Add(time.Second)
	for !service.ready.Load() {
		if time.Now().After(deadline) {
			t.Fatal("promoted host did not become ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if updated, readErr := os.ReadFile(path); readErr != nil || !bytes.Contains(updated, []byte(key)) {
		t.Fatalf("promoted host lost the managed key: %q error=%v", updated, readErr)
	}
}

// C066 (A), hard condition: a client key the server revokes while a host-key set is pending leaves at once;
// the pending set never keeps a key the server no longer lists.
func TestPendingHostKeySetStillAppliesClientKeyRevocation(t *testing.T) {
	kept, revoked := managedSSHTestPublicKey(t), managedSSHTestPublicKey(t)
	home := managedSSHRuntimeTestHome(t)
	client := &rotatingManagedSSHClient{hostStates: []string{"pending"}, keys: [][]string{{kept, revoked}, {kept}}}
	service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: client, identity: &refreshingManagedSSHIdentity{}, registration: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}, workerGeneration: 11, publicKeys: []string{"ssh-ed25519 AAAA host"}, home: home, ownerUID: uint32(os.Getuid()), interval: 10 * time.Millisecond, timeout: time.Second}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	path := filepath.Join(home, ".ssh", "authorized_keys")
	if initial, err := os.ReadFile(path); err != nil || !bytes.Contains(initial, []byte(revoked)) {
		t.Fatalf("pending set dropped the current client keys: %q error=%v", initial, err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		updated, err := os.ReadFile(path)
		if err == nil && !bytes.Contains(updated, []byte(revoked)) && bytes.Contains(updated, []byte(kept)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a key revoked during the pending set stayed: %q error=%v", updated, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if service.ready.Load() {
		t.Fatal("a host with a pending host-key set reported ready")
	}
}

// A refresh the authority answers with an error that is not "unavailable" removes the managed keys.
func TestManagedSSHKeyReconcilerFailsClosedWhenAuthorityRefreshFails(t *testing.T) {
	key := managedSSHTestPublicKey(t)
	home := managedSSHRuntimeTestHome(t)
	client := &rotatingManagedSSHClient{keys: [][]string{{key}}, observeErrors: []error{nil, errors.New("authority unavailable")}}
	service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: client, identity: &refreshingManagedSSHIdentity{}, registration: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}, workerGeneration: 11, publicKeys: []string{"ssh-ed25519 AAAA host"}, home: home, ownerUID: uint32(os.Getuid()), interval: 10 * time.Millisecond, timeout: time.Second}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	path := filepath.Join(home, ".ssh", "authorized_keys")
	deadline := time.Now().Add(15 * time.Second) // the 10 ms reconcile loop is slow under -race on a busy machine
	for {
		updated, readErr := os.ReadFile(path)
		if readErr == nil && !bytes.Contains(updated, []byte(key)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("managed key survived failed authority refresh: %q error=%v", updated, readErr)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// F5-08: while Paperboat is unreachable (503, timeouts), the last verified managed keys stay in place.
func TestManagedSSHKeyReconcilerKeepsKeysWhileAuthorityIsUnreachable(t *testing.T) {
	key := managedSSHTestPublicKey(t)
	home := managedSSHRuntimeTestHome(t)
	unavailable := &clientapi.APIError{Status: http.StatusServiceUnavailable}
	client := &rotatingManagedSSHClient{keys: [][]string{{key}}, observeErrors: []error{nil, unavailable, unavailable, unavailable}}
	service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: client, identity: &refreshingManagedSSHIdentity{}, registration: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}, workerGeneration: 11, publicKeys: []string{"ssh-ed25519 AAAA host"}, home: home, ownerUID: uint32(os.Getuid()), interval: 10 * time.Millisecond, timeout: time.Second}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	deadline := time.Now().Add(15 * time.Second)
	for {
		client.mu.Lock()
		failed := client.hostCalls > 3
		client.mu.Unlock()
		if failed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("reconciler did not retry the unreachable authority")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if kept, err := os.ReadFile(filepath.Join(home, ".ssh", "authorized_keys")); err != nil || !bytes.Contains(kept, []byte(key)) {
		t.Fatalf("managed key removed while Paperboat was unreachable: %q error=%v", kept, err)
	}
}

func TestManagedSSHKeyReconcilerReportsTypedInitialAuthorityFailure(t *testing.T) {
	service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: &rotatingManagedSSHClient{observeErrors: []error{errors.New("authority unavailable")}}, identity: &refreshingManagedSSHIdentity{}, registration: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}, workerGeneration: 13, publicKeys: []string{"ssh-ed25519 AAAA host"}, home: t.TempDir(), ownerUID: uint32(os.Getuid()), interval: time.Hour, timeout: time.Second}
	if err := service.Start(t.Context()); !errors.Is(err, ErrManagedSSHUnavailable) {
		t.Fatalf("Start error=%v, want managed SSH unavailable", err)
	}
}

// F5-08: a stop (restart, update) keeps the last verified keys; only turning managed SSH off removes them.
func TestManagedSSHKeyReconcilerKeepsManagedKeysOnShutdown(t *testing.T) {
	key := managedSSHTestPublicKey(t)
	home := managedSSHRuntimeTestHome(t)
	service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: &rotatingManagedSSHClient{keys: [][]string{{key}}}, identity: &refreshingManagedSSHIdentity{}, registration: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}, workerGeneration: 12, publicKeys: []string{"ssh-ed25519 AAAA host"}, home: home, ownerUID: uint32(os.Getuid()), interval: time.Hour, timeout: time.Second}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".ssh", "authorized_keys")
	if installed, err := os.ReadFile(path); err != nil || !bytes.Contains(installed, []byte(key)) {
		t.Fatalf("initial authorized_keys=%q error=%v", installed, err)
	}
	if err := service.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	kept, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(kept, []byte(key)) {
		t.Fatalf("managed key removed by shutdown: %q error=%v", kept, err)
	}
}

func TestRuntimeObservationUsesRenewableIdentityAndExactBodyProof(t *testing.T) {
	var gotAuth, gotProof string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := new(bytes.Buffer)
		_, _ = body.ReadFrom(r.Body)
		gotAuth, gotProof = r.Header.Get("Authorization"), r.Header.Get("X-Paperboat-Machine-Proof")
		if r.URL.Path != "/v1/runtime-observations" || !strings.Contains(body.String(), `"environment_id":"prj_1"`) {
			t.Errorf("request path/body = %s %s", r.URL.Path, body.String())
		}
		if strings.Contains(body.String(), `"environment":`) || strings.Contains(body.String(), `"environment_injection"`) {
			t.Errorf("unattached secure ENV provider advertised capability or observation")
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	proofs := &testProofSource{}
	sender := &runtimeObservationSender{endpoint: server.URL + "/v1/runtime-observations", tokens: testTokenSource{}, proofs: proofs, operationID: func() (string, error) { return "op-1", nil }, environmentID: "prj_1", machineID: "mach_1", reporterVersion: "test", client: server.Client(), workerGeneration: 1, osBootID: "boot-1", serviceScope: "system", carriers: runtimeObservationCarriers{}}
	if err := sender.Send(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer helper-identity" || gotProof != base64.RawURLEncoding.EncodeToString([]byte("proof")) {
		t.Fatalf("headers auth=%q proof=%q", gotAuth, gotProof)
	}
	if len(proofs.body) == 0 || !bytes.Contains(proofs.body, []byte(`"resource_id":"mach_1"`)) {
		t.Fatalf("proof body=%s", proofs.body)
	}
}

func TestEnvironmentInjectionRequiresEnrollment(t *testing.T) {
	registration := runtimeidentity.Registration{MachineID: "mach_1", InstallationGeneration: 1}
	if !environmentInjectionEligible(registration) {
		t.Fatal("machine host runtime did not enable ENV local key custody")
	}
	registration.InstallationGeneration = 0
	if environmentInjectionEligible(registration) {
		t.Fatal("unenrolled machine enabled ENV custody")
	}
}

func TestProductionHelperRequiresHTTPSControl(t *testing.T) {
	base := map[string]string{"PAPERBOAT_RUNTIME_STATE_ROOT": filepath.Join(t.TempDir(), "state")}
	base["PAPERBOAT_WORKSPACE_ROOT"] = t.TempDir()
	base["PAPERBOAT_CONTROL_URL"] = "http://control.example.test"
	base["PAPERBOAT_MACHINE_ID"] = "um_1"
	if _, err := NewProductionHost(context.Background(), "test", func(name string) string { return base[name] }); !errors.Is(err, ErrProductionInvalid) {
		t.Fatalf("machine control error=%v", err)
	}
}

func TestValidatedMachineShellRequiresExecutableAbsoluteFile(t *testing.T) {
	shell := filepath.Join(t.TempDir(), "shell")
	if err := os.WriteFile(shell, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := validatedMachineShell(shell); err != nil || got != shell {
		t.Fatalf("shell=%q err=%v", got, err)
	}
	for _, invalid := range []string{"relative", filepath.Join(t.TempDir(), "missing")} {
		if _, err := validatedMachineShell(invalid); !errors.Is(err, ErrProductionInvalid) {
			t.Fatalf("invalid shell %q err=%v", invalid, err)
		}
	}
	wantDefault, err := filepath.EvalSymlinks("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := validatedMachineShell(""); err != nil || got != wantDefault {
		t.Fatalf("fallback shell=%q err=%v", got, err)
	}
}

func TestValidateMachineWorkspaceRejectsNonCanonicalAndSymlinkRoots(t *testing.T) {
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateMachineWorkspace(root); err != nil {
		t.Fatal(err)
	}
	if err := validateMachineWorkspace(root + string(os.PathSeparator) + "."); !errors.Is(err, ErrProductionInvalid) {
		t.Fatalf("non-canonical error=%v", err)
	}
	link := filepath.Join(t.TempDir(), "workspace")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if err := validateMachineWorkspace(link); !errors.Is(err, ErrProductionInvalid) {
		t.Fatalf("symlink error=%v", err)
	}
	if err := validateMachineWorkspace("relative"); !errors.Is(err, ErrProductionInvalid) {
		t.Fatalf("relative error=%v", err)
	}
}

func TestWaitForPeerEnrollmentRetriesPendingUntilApproved(t *testing.T) {
	enrollment := &peerEnrollmentSequence{errors: []error{
		&peeridentityenrollment.PendingError{RequestID: "per_01", SafetyCode: "abcde-f0123"},
		peeridentityenrollment.ErrPending,
		nil,
	}}
	if err := waitForPeerEnrollment(context.Background(), enrollment, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if enrollment.calls != 3 {
		t.Fatalf("calls=%d", enrollment.calls)
	}
}

func TestWaitForPeerEnrollmentStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	enrollment := &peerEnrollmentSequence{errors: []error{peeridentityenrollment.ErrPending}}
	if err := waitForPeerEnrollment(ctx, enrollment, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	if enrollment.calls != 1 {
		t.Fatalf("calls=%d", enrollment.calls)
	}
}

func TestPeerEnrollmentRuntimeServicePersistsApprovalAfterStartup(t *testing.T) {
	enrollment := &peerEnrollmentSequence{errors: []error{
		peeridentityenrollment.ErrPending,
		nil,
	}}
	service := newPeerEnrollmentRuntimeService(enrollment, time.Millisecond)
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-service.done:
	case <-time.After(time.Second):
		t.Fatal("peer enrollment runtime service did not observe approval")
	}
	if enrollment.calls != 2 {
		t.Fatalf("calls=%d", enrollment.calls)
	}
	if err := service.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Cloned host keys (another machine already uses them) keep the runtime up, ask the control plane
// rarely instead of every interval (first retry after 30 s), and report the typed reason.
func TestManagedSSHKeyReconcilerBacksOffWhenHostKeysAreAnotherMachines(t *testing.T) {
	inUse := &clientapi.APIError{Status: http.StatusConflict, Code: "ssh_host_key_in_use"}
	client := &rotatingManagedSSHClient{observeErrors: []error{inUse, inUse, inUse, inUse}}
	service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: client, identity: &refreshingManagedSSHIdentity{}, registration: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}, workerGeneration: 14, publicKeys: []string{"ssh-ed25519 AAAA host"}, home: managedSSHRuntimeTestHome(t), ownerUID: uint32(os.Getuid()), interval: 10 * time.Millisecond, timeout: time.Second}
	if err := service.Start(t.Context()); err != nil {
		t.Fatalf("cloned host keys stopped the runtime: %v", err)
	}
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	time.Sleep(150 * time.Millisecond)
	client.mu.Lock()
	calls := client.hostCalls
	client.mu.Unlock()
	if calls != 1 {
		t.Fatalf("host keys observed %d times in 150 ms; the refusal must back off", calls)
	}
	if got := service.CapabilityHealth(); got.Reason != "ssh_host_key_in_use" || got.RetryAfterMs != uint64(managedSSHHostKeyInUseFirstRetry/time.Millisecond) {
		t.Fatalf("health = %#v", got)
	}
}

// Green's hostd unit set PAPERBOAT_RUNTIME_SERVICE_SCOPE=system; paperboatd's children have no such variable, so every
// machine reported scope "unknown". The worker knows its service from usermode itself.
func TestWorkerServiceScopeFollowsUserMode(t *testing.T) {
	t.Setenv(usermode.Env, "")
	if got := workerServiceScope(); got != "system" {
		t.Fatalf("machine service scope=%q, want system", got)
	}
	t.Setenv(usermode.Env, "1")
	want := "user"
	if os.Geteuid() == 0 {
		want = "system" // root never runs in user mode (usermode.Enabled)
	}
	if got := workerServiceScope(); got != want {
		t.Fatalf("user-mode scope=%q, want %s", got, want)
	}
}
