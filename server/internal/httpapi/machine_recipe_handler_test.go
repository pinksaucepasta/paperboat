package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/recipes"
)

type machineRecipeStub struct {
	answers map[string]recipes.MachineRecipeAnswer
	errs    map[string]error
	asked   []string
}

func (s *machineRecipeStub) MachineRecipeForMachine(_ context.Context, machineID string) (recipes.MachineRecipeAnswer, error) {
	s.asked = append(s.asked, machineID)
	if err := s.errs[machineID]; err != nil {
		return recipes.MachineRecipeAnswer{}, err
	}
	answer, ok := s.answers[machineID]
	if !ok {
		return recipes.MachineRecipeAnswer{}, recipes.ErrNotRecipeMachine
	}
	return answer, nil
}

const machineRecipeOperation = "op-machine-recipe-1"

// machineRecipeVerifier accepts identity "id:<machine>" with the proof "proof:<machine>" over POST /v1/machine-recipe
// and the exact body, as the real verifier binds the proof to the machine's key and the request.
var machineRecipeVerifier = machineProofVerifierFunc(func(_ context.Context, identity string, proof []byte, method, path string, body []byte) (controlplane.MachineRequestClaims, error) {
	switch identity {
	case "id:removed":
		return controlplane.MachineRequestClaims{}, controlplane.ProofRejection{Reason: "machine_not_active"}
	case "id:removed-helper":
		return controlplane.MachineRequestClaims{}, controlplane.ProofRejection{Reason: "machine_not_active; helper proof_signature_invalid"}
	case "id:helper-removed": // the real fallback shape for paperboatd's helper credential (P8 #7)
		return controlplane.MachineRequestClaims{}, controlplane.ProofRejection{Reason: "control_credential_invalid; helper machine_not_active"}
	case "id:helper-replaced":
		return controlplane.MachineRequestClaims{}, controlplane.ProofRejection{Reason: "control_credential_invalid; helper helper_not_active"}
	case "id:skew":
		return controlplane.MachineRequestClaims{}, controlplane.ErrClockSkew
	}
	machine, ok := strings.CutPrefix(identity, "id:")
	if !ok || string(proof) != "proof:"+machine || method != http.MethodPost || path != "/v1/machine-recipe" || string(body) != "{}" {
		return controlplane.MachineRequestClaims{}, controlplane.ProofRejection{Reason: "proof_signature_invalid"}
	}
	return controlplane.MachineRequestClaims{MachineID: machine, OperationID: machineRecipeOperation}, nil
})

func machineRecipeRequest(machine, body string, mutate func(*http.Request)) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/machine-recipe", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if machine != "" {
		r.Header.Set("X-Paperboat-Machine-Identity", "id:"+machine)
		r.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString([]byte("proof:"+machine)))
		r.Header.Set("Idempotency-Key", machineRecipeOperation)
	}
	if mutate != nil {
		mutate(r)
	}
	return r
}

func machineRecipeErrorCode(t *testing.T, body []byte) string {
	t.Helper()
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("error body %s: %v", body, err)
	}
	return e.Error.Code
}

func TestMachineRecipeAnswersOnlyTheProvingMachine(t *testing.T) {
	stub := &machineRecipeStub{
		answers: map[string]recipes.MachineRecipeAnswer{
			"m1": {MachineRecipe: recipes.MachineRecipe{ID: "r1", Name: "ci", Revision: 3, Vaults: []recipes.MachineVault{{Name: "prod", KeyEpoch: 2, Revision: 7, Envelope: []byte("env"), Wrapped: []byte("wrap")}}, MachineKey: []byte("sealed")}, TokenID: "tok1", MachineID: "m1"},
			"m2": {MachineRecipe: recipes.MachineRecipe{ID: "r2", Name: "web", Revision: 1, Vaults: []recipes.MachineVault{}}, TokenID: "tok2", MachineID: "m2"},
		},
		errs: map[string]error{"m4": recipes.ErrRevoked, "m5": errors.New("database down")},
	}
	handler := machineRecipe(stub, machineRecipeVerifier)
	serve := func(r *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	w := serve(machineRecipeRequest("m1", "{}", nil))
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("own recipe: %d %q %s", w.Code, w.Header().Get("Cache-Control"), w.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["id"] != "r1" || got["name"] != "ci" || got["revision"] != float64(3) || got["token_id"] != "tok1" || got["machine_id"] != "m1" ||
		got["machine_key"] != base64.StdEncoding.EncodeToString([]byte("sealed")) {
		t.Fatalf("answer %s", w.Body)
	}
	vaults, _ := got["vaults"].([]any)
	if len(vaults) != 1 {
		t.Fatalf("vaults %s", w.Body)
	}
	vault, _ := vaults[0].(map[string]any)
	if vault["name"] != "prod" || vault["key_epoch"] != float64(2) || vault["revision"] != float64(7) || vault["envelope"] == nil || vault["wrapped"] == nil {
		t.Fatalf("vault %s", w.Body)
	}
	// Another machine's proof gets that machine's recipe, never m1's: the machine comes from the proof only.
	w = serve(machineRecipeRequest("m2", "{}", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"token_id":"tok2"`) || strings.Contains(w.Body.String(), "tok1") || strings.Contains(w.Body.String(), "machine_key") {
		t.Fatalf("other machine: %d %s", w.Code, w.Body)
	}
	if len(stub.asked) != 2 || stub.asked[0] != "m1" || stub.asked[1] != "m2" {
		t.Fatalf("asked %v", stub.asked)
	}
	// A body field is ignored (receivers ignore unknown fields): the machine still comes from the proof only.
	if w = serve(machineRecipeRequest("m1", `{"machine_id":"m2"}`, nil)); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"token_id":"tok1"`) || strings.Contains(w.Body.String(), "tok2") {
		t.Fatalf("body with a field: %d %s", w.Code, w.Body)
	}

	for _, tc := range []struct {
		name   string
		r      *http.Request
		status int
		code   string
	}{
		{"no proof", machineRecipeRequest("", "{}", nil), http.StatusUnauthorized, "machine_identity_required"},
		{"bearer or recipe session only", machineRecipeRequest("", "{}", func(r *http.Request) { r.Header.Set("Authorization", "Bearer pbs_recipe_session") }), http.StatusUnauthorized, "machine_identity_required"},
		{"no operation", machineRecipeRequest("m1", "{}", func(r *http.Request) { r.Header.Del("Idempotency-Key") }), http.StatusUnauthorized, "machine_identity_required"},
		{"two proofs", machineRecipeRequest("m1", "{}", func(r *http.Request) { r.Header.Add("X-Paperboat-Machine-Proof", "eA") }), http.StatusUnauthorized, "machine_identity_required"},
		{"proof not base64url", machineRecipeRequest("m1", "{}", func(r *http.Request) { r.Header.Set("X-Paperboat-Machine-Proof", "!!") }), http.StatusUnauthorized, "machine_identity_invalid"},
		{"m1's identity with m2's proof", machineRecipeRequest("m1", "{}", func(r *http.Request) {
			r.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString([]byte("proof:m2")))
		}), http.StatusUnauthorized, "machine_identity_invalid"},
		{"operation mismatch", machineRecipeRequest("m1", "{}", func(r *http.Request) { r.Header.Set("Idempotency-Key", "op-other-12345") }), http.StatusForbidden, "machine_recipe_forbidden"},
		{"removed machine", machineRecipeRequest("removed", "{}", nil), http.StatusUnauthorized, "machine_not_active"},
		{"removed machine, helper fallback refused too", machineRecipeRequest("removed-helper", "{}", nil), http.StatusUnauthorized, "machine_not_active"},
		{"removed machine, helper credential", machineRecipeRequest("helper-removed", "{}", nil), http.StatusUnauthorized, "machine_not_active"},
		{"live machine, helper replaced", machineRecipeRequest("helper-replaced", "{}", nil), http.StatusUnauthorized, "machine_identity_invalid"},
		{"clock skew", machineRecipeRequest("skew", "{}", nil), http.StatusBadRequest, "clock_skew"},
		{"not a recipe machine", machineRecipeRequest("m3", "{}", nil), http.StatusNotFound, "not_recipe_machine"},
		{"revoked recipe", machineRecipeRequest("m4", "{}", nil), http.StatusNotFound, "recipe_revoked"},
		{"store failure", machineRecipeRequest("m5", "{}", nil), http.StatusInternalServerError, "internal_error"},
		{"two bodies", machineRecipeRequest("m1", `{}{}`, nil), http.StatusBadRequest, "invalid_request"},
		{"empty body", machineRecipeRequest("m1", ``, nil), http.StatusBadRequest, "invalid_request"},
		{"body over 256 KiB", machineRecipeRequest("m1", `{"x":"`+strings.Repeat("a", 256<<10)+`"}`, nil), http.StatusBadRequest, "invalid_request"},
		{"not JSON", machineRecipeRequest("m1", "{}", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }), http.StatusUnsupportedMediaType, "invalid_content_type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(stub.asked)
			w := serve(tc.r)
			if w.Code != tc.status || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status %d (want %d), cache %q: %s", w.Code, tc.status, w.Header().Get("Cache-Control"), w.Body)
			}
			if code := machineRecipeErrorCode(t, w.Body.Bytes()); code != tc.code {
				t.Fatalf("code %q, want %q: %s", code, tc.code, w.Body)
			}
			reached := len(stub.asked) > before
			if reached != (tc.status == http.StatusNotFound || tc.status == http.StatusInternalServerError) {
				t.Fatalf("recipe store reached=%t for %s", reached, tc.name)
			}
		})
	}
}

// A recipe session is a bearer session: the allowlist that limits it never lists this machine-identity route,
// and the route reads no bearer credential, so a recipe session without the machine's proof gets 401 above.
func TestRecipeSessionAllowlistDoesNotNameMachineRecipe(t *testing.T) {
	if recipeRoute(httptest.NewRequest(http.MethodPost, "/v1/machine-recipe", nil), "m1") {
		t.Fatal("recipe session allowlist names POST /v1/machine-recipe")
	}
}
