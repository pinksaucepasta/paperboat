package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/shared/jwks"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

type pairingOwners map[string][2]string

func (o pairingOwners) PairingOwner(_ context.Context, token string) (string, string, error) {
	owner, ok := o[token]
	if !ok {
		return "", "", usermachines.ErrEnrollmentTokenInvalid
	}
	return owner[0], owner[1], nil
}

func (o pairingOwners) PairedMachine(_ context.Context, token string) (usermachines.PairedMachine, error) {
	if token != "TOKEN0000000000000000000003" {
		return usermachines.PairedMachine{}, usermachines.ErrEnrollmentTokenInvalid
	}
	return usermachines.PairedMachine{AccountID: "user_1", Email: "owner@example.test", MachineID: "machine_1", MachineAccountID: "user_2"}, nil
}

func pairingOwnerRequest(t *testing.T, signer pairingOwnerSigner, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	owners := pairingOwners{"TOKEN0000000000000000000001": {"user_1", "owner@example.test"}}
	userMachinePairingOwner(owners, signer).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/machines/pairings/owner", strings.NewReader(body)))
	return w
}

func TestPairingOwnerIsSignedForTheTokenHeld(t *testing.T) {
	provider, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := provider.JWKSJSON()
	keys, err := new(jwks.Trust).Apply(raw)
	if err != nil {
		t.Fatal(err)
	}
	w := pairingOwnerRequest(t, provider, `{"token":" TOKEN0000000000000000000001 "}`)
	var response struct {
		Data struct {
			Signed string `json:"signed"`
		} `json:"data"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	parts := strings.Split(response.Data.Signed, ".")
	if len(parts) != 3 {
		t.Fatalf("signed = %q", response.Data.Signed)
	}
	header, _ := base64.RawURLEncoding.DecodeString(parts[0])
	body, _ := base64.RawURLEncoding.DecodeString(parts[1])
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	var h struct{ Alg, Typ, Kid string }
	if json.Unmarshal(header, &h) != nil || h.Alg != "EdDSA" || h.Typ != wire.PairingOwnerType || !ed25519.Verify(keys[h.Kid], []byte(parts[0]+"."+parts[1]), signature) {
		t.Fatalf("header %s does not verify against the JWKS", header)
	}
	var claims wire.PairingOwnerClaims
	if err := json.Unmarshal(body, &claims); err != nil || claims.Check(time.Now()) != nil {
		t.Fatalf("claims %s: %v", body, err)
	}
	sum := sha256.Sum256([]byte("TOKEN0000000000000000000001"))
	if claims.TokenSHA256 != hex.EncodeToString(sum[:]) || claims.AccountID != "user_1" || claims.Email != "owner@example.test" {
		t.Fatalf("claims = %+v", claims)
	}
}

// A used token names its machine and the account that machine is kept under, not only who made the install command.
func TestAUsedPairingTokenNamesItsMachine(t *testing.T) {
	provider, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	w := pairingOwnerRequest(t, provider, `{"token":"TOKEN0000000000000000000003","enrolled":true}`)
	var response struct {
		Data struct{ Signed string } `json:"data"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || strings.Count(response.Data.Signed, ".") != 2 {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	body, _ := base64.RawURLEncoding.DecodeString(strings.Split(response.Data.Signed, ".")[1])
	var claims wire.PairingOwnerClaims
	if err := json.Unmarshal(body, &claims); err != nil || claims.Check(time.Now()) != nil || claims.AccountID != "user_1" || claims.MachineID != "machine_1" || claims.MachineAccountID != "user_2" {
		t.Fatalf("claims %s: %v", body, err)
	}
}

func TestPairingOwnerRefusals(t *testing.T) {
	provider, _ := mint.NewEphemeral(time.Hour)
	for name, test := range map[string]struct {
		signer pairingOwnerSigner
		body   string
		status int
	}{
		"unknown token": {provider, `{"token":"TOKEN0000000000000000000002"}`, http.StatusBadRequest},
		"unused token":  {provider, `{"token":"TOKEN0000000000000000000001","enrolled":true}`, http.StatusBadRequest},
		"empty token":   {provider, `{"token":" "}`, http.StatusBadRequest},
		"long token":    {provider, `{"token":"` + strings.Repeat("A", 129) + `"}`, http.StatusBadRequest},
		"extra field":   {provider, `{"token":"TOKEN0000000000000000000001","account_id":"x"}`, http.StatusBadRequest},
		"no signer":     {(*mint.Provider)(nil), `{"token":"TOKEN0000000000000000000001"}`, http.StatusServiceUnavailable},
	} {
		if w := pairingOwnerRequest(t, test.signer, test.body); w.Code != test.status {
			t.Errorf("%s: status %d, want %d: %s", name, w.Code, test.status, w.Body)
		}
	}
}
