//go:build linux || darwin

package recipeenv

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

type fakeManager struct {
	mu        sync.Mutex
	sets      int
	set       map[string]string
	unset     []string
	failUnset bool
}

func (m *fakeManager) Set(_ context.Context, values map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sets++
	m.set = values
	return nil
}

func (m *fakeManager) Unset(_ context.Context, names []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failUnset {
		return errors.New("unset failed")
	}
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
	requested []EnrollRequest
	proofs    atomic.Int64
	identity  []byte
	enrollTo  func(Enrollment) Enrollment
	owners    []string // BindOwner calls, each with the enrollments made before it
	enrollErr error    // the host child's answer instead of an enrollment
	revoked   []string // refresh tokens revoked at the server
	refused   string   // the answer to a recipe session instead of one, 403
}

const testMachineID = "mach_recipe_test_1"

func newHarness(t *testing.T) *harness {
	t.Helper()
	t.Setenv(usermode.Env, "1") // the test runs unprivileged: root/ files are owned by this uid
	t.Setenv(localtestroot.EnvName, filepath.Clean(t.TempDir()))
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
		if r.URL.Path == "/v1/auth/recipe-sessions" {
			var body struct {
				TokenID string `json:"token_id"`
				Auth    string `json:"auth"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.TokenID != h.token.ID || body.Auth == "" || strings.Contains(body.Auth, h.token.String()) {
				http.Error(w, "bad session request", http.StatusTeapot)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if h.refused != "" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(h.refused))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"access_token":"at_1","refresh_token":"rt_1","token_type":"Bearer","expires_in":3600,"cli_client_session_id":"cs_1","account_id":"user_recipe","recipe":{"id":"rcp_1","name":"r"}}}`))
			return
		}
		if r.URL.Path == "/v1/auth/token/revoke" {
			h.revoked = append(h.revoked, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			w.WriteHeader(http.StatusNoContent)
			return
		}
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
		BindOwner: func(_ context.Context, account, _, _ string) error {
			h.owners = append(h.owners, fmt.Sprintf("%s after %d enrollments", account, len(h.enrolled)))
			return nil
		},
		Enroll: func(_ context.Context, request EnrollRequest) (Enrollment, error) {
			key := request.RecipeKey
			h.requested = append(h.requested, request)
			h.enrolled = append(h.enrolled, key)
			if h.enrollErr != nil {
				return Enrollment{}, h.enrollErr
			}
			public, _ := key.MachinePublic()
			answer := Enrollment{MachineID: h.machineID, IdentityPublicKey: base64.RawURLEncoding.EncodeToString(h.identity), TokenID: key.TokenID, MachinePublicKey: base64.StdEncoding.EncodeToString(public)}
			if h.enrollTo != nil {
				answer = h.enrollTo(answer)
			}
			return answer, nil
		},
		MachineProof: func(ctx context.Context, digest []byte) ([]byte, error) {
			h.proofs.Add(1)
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
	if err := h.service.Bind(context.Background(), h.token.String(), ""); err != nil {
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
	// The recipe session root started names the owner, trusted once the host child enrolled (Windows managed SSH).
	if len(h.owners) != 1 || h.owners[0] != "user_recipe after 1 enrollments" || len(h.revoked) != 0 {
		t.Fatalf("owner binds: %q, revoked %q", h.owners, h.revoked)
	}
	// A binding another account could write is refused (and so applies nothing).
	if err := os.Chmod(statedir.RecipeBindingFile(), 0o666); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadBinding(); err == nil {
		t.Fatal("a group/other-writable binding was accepted")
	}
}

// A recipe whose owner cannot be trusted writes no binding; the enrolled machine keeps its sign-in, so a rerun only
// trusts the owner and binds.
func TestBindWritesNothingWhenTheOwnerIsRefused(t *testing.T) {
	h := newHarness(t)
	h.service.deps.BindOwner = func(context.Context, string, string, string) error { return errors.New("refused") }
	if err := h.service.Bind(context.Background(), h.token.String(), ""); err == nil || len(h.enrolled) != 1 || len(h.revoked) != 0 {
		t.Fatalf("bind: %v enrolled %d revoked %q", err, len(h.enrolled), h.revoked)
	}
	if _, err := os.Lstat(statedir.RecipeBindingFile()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a bind with an untrusted owner wrote the binding: %v", err)
	}
}

// An enrollment that failed pins no owner (pinning another account removes the previous one's managed SSH CAs) and
// writes no binding. A session the host child did not keep is revoked, and the server's refusal reaches pb pair as
// the server worded it; a failure that may have left the session as this computer's sign-in keeps it.
func TestBindRevokesTheSessionTheHostChildDidNotKeep(t *testing.T) {
	refusal := "This machine is already registered in Paperboat; a recipe install only adds new machines. Run `pb uninstall`, then the recipe install again."
	for _, test := range []struct {
		name    string
		err     error
		revoked int
		message string
	}{
		{"refused", &NotKeptError{Message: refusal, Refused: true}, 1, refusal},
		{"failed before the sign-in", &NotKeptError{Message: "read the recipe key: is a directory"}, 1, "pair this machine from the recipe: read the recipe key: is a directory"},
		{"setup failed", errors.New("add this machine (pb setup): exit status 1"), 0, "pair this machine from the recipe: add this machine (pb setup): exit status 1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newHarness(t)
			h.enrollErr = test.err
			err := h.service.Bind(context.Background(), h.token.String(), "")
			if err == nil || err.Error() != test.message {
				t.Fatalf("bind = %v, want %q", err, test.message)
			}
			if len(h.owners) != 0 || len(h.revoked) != test.revoked || test.revoked == 1 && h.revoked[0] != "rt_1" {
				t.Fatalf("owners %q, revoked %q", h.owners, h.revoked)
			}
			if _, err := os.Lstat(statedir.RecipeBindingFile()); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a failed bind wrote the binding: %v", err)
			}
		})
	}
}

// The server can refuse the recipe's session itself: nothing was started, and its sentence is shown as it is.
func TestBindShowsThatTheEmailIsNotConfirmed(t *testing.T) {
	h := newHarness(t)
	h.refused = `{"error":{"code":"confirm_email_first","message":"SERVER_TEXT","details":{"email":"ada@example.test"}}}`
	err := h.service.Bind(t.Context(), h.token.String(), "")
	var refused *NotKeptError
	if !errors.As(err, &refused) || !refused.Refused || !strings.HasPrefix(err.Error(), "Confirm your email first: sign in once with ada@example.test.") || len(h.enrolled) != 0 {
		t.Fatalf("bind = %v, %d enrollments", err, len(h.enrolled))
	}
}

// A container without ca-certificates trusts no server; pairing there said only "paperboat-server request failed".
func TestBindNamesWhyTheServerWasNotReached(t *testing.T) {
	h := newHarness(t)
	for want, transport := range map[string]http.RoundTripper{
		"install the package ca-certificates": &http.Transport{TLSClientConfig: &tls.Config{RootCAs: x509.NewCertPool()}},
		"was not found": &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.DNSError{Err: "no such host", Name: "api.example.test", IsNotFound: true}
		}},
		"connection refused": &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("connection refused")
		}},
	} {
		h.service.deps.Transport = transport
		if err := h.service.Bind(t.Context(), h.token.String(), ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("bind = %v, want %q", err, want)
		}
	}
}

func TestBindRefusesBadTokensAndUnprivileged(t *testing.T) {
	h := newHarness(t)
	for _, token := range []string{"", "pbr_short", "pbe_" + strings.Repeat("a", 60), strings.Repeat("x", maxToken+1)} {
		if err := h.service.Bind(context.Background(), token, ""); !errors.Is(err, ErrInvalidToken) {
			t.Fatalf("Bind(%q) = %v", token, err)
		}
	}
	h.service.deps.Privileged = func() bool { return false }
	if err := h.service.Bind(context.Background(), h.token.String(), ""); !errors.Is(err, ErrUnavailable) {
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
	if withinLimits("linux", many) == nil {
		t.Fatal("too many names accepted")
	}
	if withinLimits("linux", map[string]string{"A": strings.Repeat("x", maxValue+1)}) == nil {
		t.Fatal("oversized value accepted")
	}
	if withinLimits("linux", map[string]string{"A": "1"}) != nil {
		t.Fatal("small set refused")
	}
	// Windows builds every process environment from HKLM: far smaller limits, counted in UTF-16 units.
	big := map[string]string{"A": strings.Repeat("x", 6000), "B": strings.Repeat("x", 6000), "C": strings.Repeat("x", 6000)}
	if withinLimits("linux", big) != nil || withinLimits("windows", big) == nil {
		t.Fatal("18 KB in all must pass on Linux and fail on Windows")
	}
	if withinLimits("windows", map[string]string{"A": strings.Repeat("x", windowsMaxValue)}) == nil {
		t.Fatal("a Windows value at the limit plus its terminator was accepted")
	}
	if withinLimits("windows", map[string]string{"A": strings.Repeat("😀", windowsMaxValue/4)}) != nil || withinLimits("windows", map[string]string{"A": strings.Repeat("😀", windowsMaxValue/2)}) == nil {
		t.Fatal("Windows sizes must count UTF-16 units")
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
		// The host child saved another machine key than the one root sent.
		"other machine key": func(e Enrollment) Enrollment {
			e.MachinePublicKey = base64.StdEncoding.EncodeToString(hybridkemtest.Public(1))
			return e
		},
		"no machine key": func(e Enrollment) Enrollment { e.MachinePublicKey = ""; return e },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.enrollTo = change
			// AB8: the session root will not bind is revoked, and pb pair learns nobody kept it.
			if err := h.service.Bind(context.Background(), h.token.String(), ""); !errors.As(err, new(*NotKeptError)) {
				t.Fatalf("Bind = %v, want a NotKeptError", err)
			}
			if len(h.revoked) != 1 || h.revoked[0] != "rt_1" {
				t.Fatalf("revoked %q, want the recipe session", h.revoked)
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

// The pbr_ token never crosses the work socket; the host child gets a session and root's key only.
func TestBindSendsTheHostChildASessionNotTheToken(t *testing.T) {
	h := newHarness(t)
	h.bind()
	if len(h.requested) != 1 {
		t.Fatalf("enroll requests = %d", len(h.requested))
	}
	body, _ := json.Marshal(h.requested[0])
	if strings.Contains(string(body), h.token.String()) || strings.Contains(string(body), "pbr_") {
		t.Fatalf("the enroll body carries the recipe token: %s", body)
	}
	if got := h.requested[0].Session; got.AccessToken != "at_1" || got.RefreshToken != "rt_1" || got.CLIClientSessionID != "cs_1" {
		t.Fatalf("session = %+v", got)
	}
	for _, field := range []string{`"session":`, `"recipe_key":`, `"token_id":`, `"recipe_private_key":`, `"machine_private_key":`} {
		if !strings.Contains(string(body), field) {
			t.Fatalf("enroll body lacks %s (contract A7): %s", field, body)
		}
	}
}

// A removal that failed must not leave the old hash, or the next answer with the same values applies nothing.
func TestFailedRemovalReappliesOnTheNextAnswer(t *testing.T) {
	h := newHarness(t)
	h.bind()
	values := map[string]string{"API_KEY": "1"}
	h.answer = h.recipeAnswer(h.token.ID, h.machineID, envSpec, values)
	h.service.Refresh(context.Background())
	h.manager.failUnset = true
	h.answer = errorAnswer(404, "not_recipe_machine")
	h.service.Refresh(context.Background())
	h.manager.failUnset = false
	before := h.manager.sets
	h.answer = h.recipeAnswer(h.token.ID, h.machineID, envSpec, values)
	h.service.Refresh(context.Background())
	if h.manager.sets != before+1 || h.installed()["API_KEY"] != "1" {
		t.Fatalf("not re-applied after a failed removal: sets %d->%d, %v", before, h.manager.sets, h.installed())
	}
}

// A hung login-user helper is cut off; Refresh returns and Bind/Remove are not blocked behind it.
func TestProofHelperIsBounded(t *testing.T) {
	h := newHarness(t)
	h.bind()
	h.service.deps.ProofTimeout = 50 * time.Millisecond
	h.service.deps.MachineProof = func(ctx context.Context, _ []byte) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	done := make(chan struct{})
	go func() { h.service.Refresh(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Refresh waited on a hung proof helper")
	}
	if err := h.service.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// A flood of recipe events costs at most one refresh per EventGap.
func TestEventRefreshesAreSpaced(t *testing.T) {
	h := newHarness(t)
	h.bind()
	h.answer = errorAnswer(503, "authorization_unavailable")
	h.service.deps.EventGap = 300 * time.Millisecond
	events := make(chan struct{})
	h.service.deps.Events = events
	select { // Bind's own poke is not an event: drop it so only the start refresh counts
	case <-h.service.poke:
	default:
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { _ = h.service.Run(ctx); close(stopped) }()
	t.Cleanup(func() { cancel(); <-stopped })
	deadline := time.Now().Add(150 * time.Millisecond)
	for time.Now().Before(deadline) {
		select {
		case events <- struct{}{}:
		case <-time.After(time.Millisecond):
		}
	}
	if got := h.proofs.Load(); got != 1 {
		t.Fatalf("refreshes within the gap = %d, want 1 (the start)", got)
	}
	time.Sleep(400 * time.Millisecond)
	if got := h.proofs.Load(); got != 2 {
		t.Fatalf("refreshes after the gap = %d, want 2", got)
	}
}

// Names the machine scope never takes are reported, not dropped in silence.
func TestSkippedNamesAreReported(t *testing.T) {
	h := newHarness(t)
	var logged []string
	h.service.deps.Log = func(msg string, args ...any) { logged = append(logged, fmt.Sprint(msg, args)) }
	h.bind()
	h.answer = h.recipeAnswer(h.token.ID, h.machineID, envSpec, map[string]string{"API_KEY": "1", "PATH": "/evil"})
	h.service.Refresh(context.Background())
	if !strings.Contains(strings.Join(logged, "\n"), "names PATH") {
		t.Fatalf("skipped names not reported: %v", logged)
	}
}

// A second JSON value after the answer is refused (json.Decoder.More is false after a top-level object).
func TestTrailingDataChangesNothing(t *testing.T) {
	h := newHarness(t)
	h.bind()
	h.answer = h.recipeAnswer(h.token.ID, h.machineID, envSpec, map[string]string{"API_KEY": "1"})
	h.service.Refresh(context.Background())
	evil := h.recipeAnswer(h.token.ID, h.machineID, envSpec, map[string]string{"API_KEY": "evil"})
	h.answer = func(w http.ResponseWriter, r *http.Request) {
		recorder := httptest.NewRecorder()
		evil(recorder, r)
		_, _ = w.Write(append(recorder.Body.Bytes(), " {}"...))
	}
	h.service.Refresh(context.Background())
	if got := h.installed()["API_KEY"]; got != "1" {
		t.Fatalf("an answer with trailing data was applied: %q", got)
	}
}

// An elevated pair (recipe-bind as root) writes only root/recipe-binding.json: nothing in user/ or the login user's
// home. The sign-in, config and user recipe key are the host child's to write as the login user (it gets the session
// and key in the enroll request).
func TestBindWritesNothingOutsideRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	h := newHarness(t)
	snapshot := func() map[string]bool {
		files := map[string]bool{}
		for _, dir := range []string{statedir.Base(), home} {
			_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					files[path] = true
				}
				return nil
			})
		}
		return files
	}
	before := snapshot()
	h.bind()
	for path := range snapshot() {
		if !before[path] && path != statedir.RecipeBindingFile() {
			t.Fatalf("Bind as root wrote %s; only %s is root's to write", path, statedir.RecipeBindingFile())
		}
	}
}

// pb pair --name reaches the host child's enroll request; ValidName bounds it.
func TestBindForwardsTheMachineName(t *testing.T) {
	h := newHarness(t)
	if err := h.service.Bind(context.Background(), h.token.String(), "web-1"); err != nil {
		t.Fatal(err)
	}
	if len(h.requested) != 1 || h.requested[0].Name != "web-1" {
		t.Fatalf("enroll requests = %+v", h.requested)
	}
	for name, ok := range map[string]bool{"web-1": true, "Ana's Mac": true, "": false, "-x": false, "a\nb": false, strings.Repeat("n", 129): false, "\xff": false} {
		if ValidName(name) != ok {
			t.Errorf("ValidName(%q) = %v, want %v", name, !ok, ok)
		}
	}
}

// Without root (a container run with --user) the values go to that user's own files; as root never into a home.
func TestEnvironmentScopeWithoutRoot(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	t.Setenv(usermode.Env, "1")
	if home := (&Service{}).env().Home; home != "/home/u" {
		t.Fatalf("without root the ENV goes to %q", home)
	}
	t.Setenv("HOME", "")
	if home := (&Service{}).env().Home; home != statedir.UserDir() {
		t.Fatalf("without root and HOME the ENV goes to %q", home)
	}
	t.Setenv(usermode.Env, "0")
	if home := (&Service{}).env().Home; home != "" {
		t.Fatalf("as root the ENV goes into the home %q", home)
	}
}
