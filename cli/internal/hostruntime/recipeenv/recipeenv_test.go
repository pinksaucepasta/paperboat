//go:build linux || darwin

package recipeenv

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

type fakeManager struct {
	mu    sync.Mutex
	sets  int
	set   map[string]string
	unset []string
}

func (m *fakeManager) Set(values map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sets++
	m.set = values
	return nil
}

func (m *fakeManager) Unset(names []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.unset = append(m.unset, names...)
	return nil
}

type harness struct {
	t         *testing.T
	service   *Service
	env       systemenv.Env
	manager   *fakeManager
	token     recipe.Token
	machineID string
	requests  int
	answer    func(w http.ResponseWriter, r *http.Request)
	enrolled  []recipekey.File
	identity  []byte
	enrollTo  func(Enrollment) Enrollment
}

const testMachineID = "mach_recipe_test_1"

func newHarness(t *testing.T) *harness {
	t.Helper()
	t.Setenv(usermode.Env, "1") // the test runs unprivileged: root/ files are owned by this uid
	base := t.TempDir()
	restore := statedir.SetBaseForTest(base, filepath.Join(base, "run"))
	t.Cleanup(restore)
	id, err := recipe.NewID()
	if err != nil {
		t.Fatal(err)
	}
	token, err := recipe.NewToken(id)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, manager: &fakeManager{}, token: token, machineID: testMachineID}
	h.identity = writeIdentity(t, testMachineID)
	root := t.TempDir()
	h.env = systemenv.Env{GOOS: "linux", Root: root, Getenv: func(string) string { return "" }, Exists: func(p string) bool { _, err := os.Stat(p); return err == nil }}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.requests++
		if r.Method != http.MethodPost || r.URL.Path != Path || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "bad request shape", http.StatusTeapot)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != "{}" || r.Header.Get("X-Paperboat-Machine-Identity") == "" || len(r.Header.Get("Idempotency-Key")) < 8 {
			http.Error(w, "bad request", http.StatusTeapot)
			return
		}
		proof, err := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Paperboat-Machine-Proof"))
		var envelope struct {
			Payload string `json:"payload"`
		}
		if err != nil || json.Unmarshal(proof, &envelope) != nil {
			http.Error(w, "bad proof", http.StatusTeapot)
			return
		}
		payload, _ := base64.RawURLEncoding.DecodeString(envelope.Payload)
		var claims struct {
			Method      string `json:"method"`
			Path        string `json:"path"`
			OperationID string `json:"operation_id"`
		}
		if json.Unmarshal(payload, &claims) != nil || claims.Method != http.MethodPost || claims.Path != Path || claims.OperationID != r.Header.Get("Idempotency-Key") {
			http.Error(w, "bad claims", http.StatusTeapot)
			return
		}
		h.answer(w, r)
	}))
	t.Cleanup(server.Close)
	h.service = New(Deps{
		ControlURL: server.URL, Transport: server.Client().Transport,
		Env: &h.env, ManagerFor: func(systemenv.Env) systemenv.Manager { return h.manager },
		Privileged: func() bool { return true },
		Log:        func(string, ...any) {},
		Enroll: func(_ context.Context, _ string, key recipekey.File) (Enrollment, error) {
			h.enrolled = append(h.enrolled, key)
			public, _ := key.MachinePublic()
			answer := Enrollment{MachineID: h.machineID, IdentityPublicKey: base64.RawURLEncoding.EncodeToString(h.identity), TokenID: key.TokenID, MachinePublicKey: base64.StdEncoding.EncodeToString(public)}
			if h.enrollTo != nil {
				answer = h.enrollTo(answer)
			}
			return answer, nil
		},
		MachineProof: func(ctx context.Context, digest []byte) ([]byte, error) {
			return userSideMachineProof(ctx, digest, statedir.RuntimeDir(), time.Now())
		},
	})
	return h
}

func writeIdentity(t *testing.T, machineID string) []byte {
	t.Helper()
	dir := statedir.RuntimeDir()
	store, err := identity.Open(identity.Config{StateRoot: dir})
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := json.Marshal(enrollment.RuntimeIdentity{Version: 1, HelperID: "helper_1", MachineID: machineID, EnvironmentID: "env_1", Credential: strings.Repeat("c", 40), ExpiresAt: time.Now().Add(time.Hour).UTC(), KeyID: store.Current().ID})
	if err := os.WriteFile(filepath.Join(dir, "runtime-identity.json"), doc, 0o600); err != nil {
		t.Fatal(err)
	}
	return store.Current().Public()
}

func (h *harness) bind() Binding {
	h.t.Helper()
	if err := h.service.Bind(context.Background(), h.token.String()); err != nil {
		h.t.Fatal(err)
	}
	binding, ok, err := loadBinding()
	if err != nil || !ok {
		h.t.Fatalf("binding: %v %v", ok, err)
	}
	return binding
}

// recipeAnswer seals values to the token's recipe key as the server would hand them out.
func (h *harness) recipeAnswer(tokenID, machineID string, spec string, values map[string]string) func(http.ResponseWriter, *http.Request) {
	h.t.Helper()
	vaultKey, err := recipe.NewVaultKey()
	if err != nil {
		h.t.Fatal(err)
	}
	envelope, err := recipe.SealValues(vaultKey, "app", 1, values)
	if err != nil {
		h.t.Fatal(err)
	}
	wrapped, err := recipe.WrapToPublic(h.token.PublicKey(), recipe.RecipeVaultInfo("app", h.token.ID), vaultKey)
	if err != nil {
		h.t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"id": "rcp_1", "name": "r", "revision": 1, "recipe": json.RawMessage(spec),
		"vaults":   []map[string]any{{"name": "app", "key_epoch": 1, "revision": 1, "envelope": envelope, "wrapped": wrapped}},
		"token_id": tokenID, "machine_id": machineID,
	})
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}
}

func errorAnswer(status int, code string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"code":"` + code + `","message":"x"}}`))
	}
}

func (h *harness) installed() map[string]string {
	record, err := h.env.ReadRecord()
	if err != nil {
		return nil
	}
	return record.Values
}

const envSpec = `{"env":{"vault":"app"}}`

func TestBindWritesRootOnlyBindingAndEnrolls(t *testing.T) {
	h := newHarness(t)
	binding := h.bind()
	info, err := os.Lstat(statedir.RecipeBindingFile())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("binding mode %v %v", info.Mode(), err)
	}
	if binding.TokenID != h.token.ID || string(binding.PrivateKey) != string(h.token.PrivateKey()) || len(binding.Machine) != 32 {
		t.Fatalf("binding = %+v", binding)
	}
	if len(h.enrolled) != 1 || string(h.enrolled[0].Machine) != string(binding.Machine) {
		t.Fatalf("the host child must enroll with the bound machine key: %+v", h.enrolled)
	}
	if binding.MachineID != testMachineID || string(binding.IdentityPublicKey) != string(h.identity) {
		t.Fatalf("binding machine = %q key %x", binding.MachineID, binding.IdentityPublicKey)
	}
	// A binding another account could write is refused (and so applies nothing).
	if err := os.Chmod(statedir.RecipeBindingFile(), 0o666); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadBinding(); err == nil {
		t.Fatal("a group/other-writable binding was accepted")
	}
}

func TestBindRefusesBadTokensAndUnprivileged(t *testing.T) {
	h := newHarness(t)
	for _, token := range []string{"", "pbr_short", "pbe_" + strings.Repeat("a", 60), strings.Repeat("x", maxToken+1)} {
		if err := h.service.Bind(context.Background(), token); !errors.Is(err, ErrInvalidToken) {
			t.Fatalf("Bind(%q) = %v", token, err)
		}
	}
	h.service.deps.Privileged = func() bool { return false }
	if err := h.service.Bind(context.Background(), h.token.String()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unprivileged Bind = %v", err)
	}
	if err := h.service.Remove(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unprivileged Remove = %v", err)
	}
	if _, err := os.Lstat(statedir.RecipeBindingFile()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused bind wrote the binding: %v", err)
	}
}

func TestApplyMatchingAnswerAndSkipUnchanged(t *testing.T) {
	h := newHarness(t)
	h.bind()
	h.answer = h.recipeAnswer(h.token.ID, h.machineID, envSpec, map[string]string{"API_KEY": "s3cret%h", "PATH": "/evil"})
	h.service.Refresh(context.Background())
	if got := h.installed(); got["API_KEY"] != "s3cret%h" || got["PATH"] != "" || len(got) != 1 {
		t.Fatalf("installed = %v", got)
	}
	applied, ok, err := loadApplied()
	if err != nil || !ok || applied.TokenID != h.token.ID || applied.MachineID != h.machineID || strings.Join(applied.Names, ",") != "API_KEY" {
		t.Fatalf("applied = %+v %v %v", applied, ok, err)
	}
	if h.manager.sets != 1 {
		t.Fatalf("manager sets = %d", h.manager.sets)
	}
	h.service.Refresh(context.Background())
	if h.manager.sets != 1 || h.requests != 2 {
		t.Fatalf("unchanged values re-applied: sets %d requests %d", h.manager.sets, h.requests)
	}
}

func TestTokenOrMachineMismatchAppliesNothing(t *testing.T) {
	for name, ids := range map[string][2]string{
		"other token":   {"zzzzzzzzzz", testMachineID},
		"other machine": {"", "mach_someone_else"},
		"empty machine": {"", " "},
		"no machine":    {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.bind()
			tokenID := ids[0]
			if tokenID == "" {
				tokenID = h.token.ID
			}
			h.answer = h.recipeAnswer(tokenID, ids[1], envSpec, map[string]string{"API_KEY": "1"})
			h.service.Refresh(context.Background())
			if got := h.installed(); got != nil || h.manager.sets != 0 {
				t.Fatalf("applied on a mismatch: %v (sets %d)", got, h.manager.sets)
			}
			if _, ok, _ := loadApplied(); ok {
				t.Fatal("applied record written on a mismatch")
			}
		})
	}
}

func TestFinalAnswersRemoveExactlyWhatWasApplied(t *testing.T) {
	for _, final := range []struct {
		status int
		code   string
	}{{404, "recipe_revoked"}, {404, "not_recipe_machine"}, {401, "machine_not_active"}} {
		t.Run(final.code, func(t *testing.T) {
			h := newHarness(t)
			h.bind()
			h.answer = h.recipeAnswer(h.token.ID, h.machineID, envSpec, map[string]string{"API_KEY": "1", "DB_URL": "x"})
			h.service.Refresh(context.Background())
			if len(h.installed()) != 2 {
				t.Fatalf("not installed: %v", h.installed())
			}
			h.answer = errorAnswer(final.status, final.code)
			h.service.Refresh(context.Background())
			if got := h.installed(); got != nil {
				t.Fatalf("still installed after %s: %v", final.code, got)
			}
			if left := h.env.Leftovers(); len(left) != 0 {
				t.Fatalf("leftovers: %v", left)
			}
			if strings.Join(h.manager.unset, ",") != "API_KEY,DB_URL" {
				t.Fatalf("unset = %v", h.manager.unset)
			}
			if _, ok, _ := loadApplied(); ok {
				t.Fatal("applied record kept")
			}
		})
	}
}

func TestFailuresChangeNothing(t *testing.T) {
	h := newHarness(t)
	h.bind()
	h.answer = h.recipeAnswer(h.token.ID, h.machineID, envSpec, map[string]string{"API_KEY": "1"})
	h.service.Refresh(context.Background())
	other, _ := recipe.NewToken("aaaaaaaaaa")
	for name, answer := range map[string]func(http.ResponseWriter, *http.Request){
		"503":            errorAnswer(503, "authorization_unavailable"),
		"404 other code": errorAnswer(404, "not_found"),
		"401 other code": errorAnswer(401, "machine_identity_invalid"),
		"garbage":        func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{not json")) },
		// A wrap sealed to another recipe key that names our token id: it does not open, nothing changes.
		"undecryptable": func() func(http.ResponseWriter, *http.Request) {
			saved := h.token
			h.token = other
			defer func() { h.token = saved }()
			return h.recipeAnswer(saved.ID, h.machineID, envSpec, map[string]string{"API_KEY": "evil"})
		}(),
	} {
		h.answer = answer
		h.service.Refresh(context.Background())
		if got := h.installed(); got["API_KEY"] != "1" || len(h.manager.unset) != 0 {
			t.Fatalf("%s changed the ENV: %v unset %v", name, got, h.manager.unset)
		}
	}
	// A proof signed by a key other than the bound identity's is never sent: nothing changes.
	binding, _, _ := loadBinding()
	otherKey, _, _ := ed25519.GenerateKey(nil)
	binding.IdentityPublicKey = otherKey
	if err := saveBinding(binding); err != nil {
		t.Fatal(err)
	}
	before := h.requests
	h.answer = errorAnswer(404, "recipe_revoked")
	h.service.Refresh(context.Background())
	if h.requests != before || h.installed()["API_KEY"] != "1" {
		t.Fatalf("a proof of another identity was used: requests %d->%d, %v", before, h.requests, h.installed())
	}
}

func TestFinalAnswerWithoutAppliedRecordTouchesNothing(t *testing.T) {
	h := newHarness(t)
	h.bind()
	// Someone else's machine-wide record (not applied by paperboatd): a revoked answer leaves it alone.
	if _, err := h.env.Install(map[string]string{"OTHER": "1"}, nil); err != nil {
		t.Fatal(err)
	}
	h.answer = errorAnswer(404, "recipe_revoked")
	h.service.Refresh(context.Background())
	if h.installed()["OTHER"] != "1" || len(h.manager.unset) != 0 {
		t.Fatalf("removed what paperboatd did not apply: %v %v", h.installed(), h.manager.unset)
	}
}

func TestDeclinedRecipeAndRemove(t *testing.T) {
	h := newHarness(t)
	h.bind()
	h.answer = h.recipeAnswer(h.token.ID, h.machineID, envSpec, map[string]string{"API_KEY": "1"})
	h.service.Refresh(context.Background())
	h.answer = h.recipeAnswer(h.token.ID, h.machineID, `{"env":{"vault":"app","shell":false}}`, map[string]string{"API_KEY": "1"})
	h.service.Refresh(context.Background())
	if got := h.installed(); len(got) != 0 {
		t.Fatalf("declined recipe kept values: %v", got)
	}
	if applied, ok, _ := loadApplied(); !ok || !applied.Declined {
		t.Fatalf("applied = %+v", applied)
	}
	if err := h.service.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{statedir.RecipeBindingFile(), statedir.SystemEnvAppliedFile(), h.env.RecordPath()} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s left after Remove: %v", path, err)
		}
	}
}

func TestNoBindingRemovesAppliedAndFetchesNothing(t *testing.T) {
	h := newHarness(t)
	h.bind()
	h.answer = h.recipeAnswer(h.token.ID, h.machineID, envSpec, map[string]string{"API_KEY": "1"})
	h.service.Refresh(context.Background())
	if err := os.Remove(statedir.RecipeBindingFile()); err != nil {
		t.Fatal(err)
	}
	before := h.requests
	h.service.Refresh(context.Background())
	if h.requests != before || h.installed() != nil {
		t.Fatalf("no binding: requests %d->%d installed %v", before, h.requests, h.installed())
	}
}

func TestLimits(t *testing.T) {
	many := map[string]string{}
	for i := 0; i <= maxNames; i++ {
		many[fmt.Sprintf("N%d", i)] = "v"
	}
	if withinLimits(many) == nil {
		t.Fatal("too many names accepted")
	}
	if withinLimits(map[string]string{"A": strings.Repeat("x", maxValue+1)}) == nil {
		t.Fatal("oversized value accepted")
	}
	if withinLimits(map[string]string{"A": "1"}) != nil {
		t.Fatal("small set refused")
	}
}

func TestRunWithoutRootDoesNothing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := Run(ctx, Deps{Privileged: func() bool { return false }}); err != nil {
		t.Fatal(err)
	}
	if active.Load() != nil {
		t.Fatal("an unprivileged Run registered itself for Bind")
	}
}

func TestBindWritesNothingWhenEnrollmentDisagrees(t *testing.T) {
	for name, change := range map[string]func(Enrollment) Enrollment{
		"other token":  func(e Enrollment) Enrollment { e.TokenID = "zzzzzzzzzz"; return e },
		"no machine":   func(e Enrollment) Enrollment { e.MachineID = ""; return e },
		"bad identity": func(e Enrollment) Enrollment { e.IdentityPublicKey = "short"; return e },
		// L9 D2: the host child saved another machine key than the one root sent.
		"other machine key": func(e Enrollment) Enrollment {
			e.MachinePublicKey = base64.StdEncoding.EncodeToString(make([]byte, 32))
			return e
		},
		"no machine key": func(e Enrollment) Enrollment { e.MachinePublicKey = ""; return e },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.enrollTo = change
			if err := h.service.Bind(context.Background(), h.token.String()); err == nil {
				t.Fatal("Bind accepted a disagreeing enrollment")
			}
			if _, err := os.Lstat(statedir.RecipeBindingFile()); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("binding written: %v", err)
			}
		})
	}
}

// The login-user helper signs only the machine-recipe request with its fixed body.
func TestUserSideMachineProofSignsOnlyTheRecipeRequest(t *testing.T) {
	newHarness(t)
	for _, request := range []proofRequest{
		{OperationID: "op_12345678", Method: http.MethodPost, Path: "/v1/machines/setup", BodySHA256: bodyHash(requestBody)},
		{OperationID: "op_12345678", Method: http.MethodPost, Path: Path, BodySHA256: bodyHash([]byte(`{"x":1}`))},
		{OperationID: "op_12345678", Method: http.MethodGet, Path: Path, BodySHA256: bodyHash(requestBody)},
		{OperationID: "short", Method: http.MethodPost, Path: Path, BodySHA256: bodyHash(requestBody)},
	} {
		digest, _ := json.Marshal(request)
		if _, err := userSideMachineProof(context.Background(), digest, statedir.RuntimeDir(), time.Now()); err == nil {
			t.Fatalf("signed %+v", request)
		}
	}
	digest, _ := json.Marshal(proofRequest{OperationID: "op_12345678", Method: http.MethodPost, Path: Path, BodySHA256: bodyHash(requestBody)})
	if _, err := userSideMachineProof(context.Background(), digest, statedir.RuntimeDir(), time.Now()); err != nil {
		t.Fatal(err)
	}
}
