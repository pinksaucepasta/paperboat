package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/shared/jwks"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

type userCAService struct {
	managedSSHService
	set managedssh.TrustedUserCASet
}

func (s userCAService) TrustedUserCAs(context.Context, managedssh.UserCAsRequest) (managedssh.TrustedUserCASet, error) {
	return s.set, nil
}

// verifyCASet checks token as a host does: header, signature by kid against the published JWKS, then Check.
func verifyCASet(t *testing.T, token string, keys map[string]ed25519.PublicKey) (wire.CASetClaims, error) {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return wire.CASetClaims{}, errors.New("not a compact JWT")
	}
	header, _ := base64.RawURLEncoding.DecodeString(parts[0])
	body, _ := base64.RawURLEncoding.DecodeString(parts[1])
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	var h struct{ Alg, Typ, Kid string }
	if json.Unmarshal(header, &h) != nil || h.Alg != "EdDSA" || h.Typ != wire.CASetType {
		return wire.CASetClaims{}, errors.New("header " + string(header))
	}
	if key, ok := keys[h.Kid]; !ok || !ed25519.Verify(key, []byte(parts[0]+"."+parts[1]), signature) {
		return wire.CASetClaims{}, errors.New("signature")
	}
	var claims wire.CASetClaims
	if err := json.Unmarshal(body, &claims); err != nil {
		return claims, err
	}
	return claims, claims.Check(time.Now())
}

func userCAsRequest(t *testing.T, signer sshCASetSigner, set managedssh.TrustedUserCASet) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/v1/machines/m1/ssh-user-cas", strings.NewReader(`{}`))
	r.SetPathValue("machine_id", "m1")
	r.Header.Set("X-Paperboat-Machine-Identity", "key")
	r.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString([]byte("proof")))
	w := httptest.NewRecorder()
	identity := machineServiceWrongIdentity{controlplane.MachineRequestClaims{MachineID: "m1", UserID: "u1", InstallationGeneration: 2}}
	managedSSHUserCAs(userCAService{set: set}, identity, signer).ServeHTTP(w, r)
	return w
}

func TestManagedSSHUserCAsReturnsSetSignedByMintKey(t *testing.T) {
	provider, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := provider.JWKSJSON()
	if err != nil {
		t.Fatal(err)
	}
	keys, err := new(jwks.Trust).Apply(raw)
	if err != nil {
		t.Fatal(err)
	}
	caPublic, _, _ := ed25519.GenerateKey(rand.Reader)
	sshPublic, _ := ssh.NewPublicKey(caPublic)
	set := managedssh.TrustedUserCASet{OwnerAccountID: "user_1", Keys: []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublic)))}, Principal: "pb:m1", RevokedKeyIDs: []string{"paperboat:u2:s2:m1"}, Version: 5}
	w := userCAsRequest(t, provider, set)
	var response struct {
		Data wire.UserCAsDocument `json:"data"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	// Only the signed token: no unsigned copy of the set a host could be tempted to read.
	if strings.Contains(w.Body.String(), `"keys"`) || strings.Contains(w.Body.String(), `"revoked_key_ids"`) || strings.Contains(w.Body.String(), `"principal"`) {
		t.Fatalf("unsigned fields served: %s", w.Body)
	}
	claims, err := verifyCASet(t, response.Data.Signed, keys)
	if err != nil || claims.MachineID != "m1" || claims.MachineGeneration != 2 || claims.OwnerAccountID != "user_1" || claims.Version != 5 || claims.Keys[0] != set.Keys[0] || claims.RevokedKeyIDs[0] != set.RevokedKeyIDs[0] || claims.Principal != "pb:m1" {
		t.Fatalf("signed set %+v, %v", claims, err)
	}
	if claims.ExpiresAt-claims.IssuedAt != int64(wire.MaxCASetLifetime/time.Second) {
		t.Fatalf("lifetime %d", claims.ExpiresAt-claims.IssuedAt)
	}
	// Another key (an attacker's own mint) does not verify against the published JWKS.
	other, _ := mint.NewEphemeral(time.Hour)
	forged := userCAsRequest(t, other, set)
	_ = json.Unmarshal(forged.Body.Bytes(), &response)
	if _, err := verifyCASet(t, response.Data.Signed, keys); err == nil {
		t.Fatal("set signed by another key verified")
	}
}

// A set the server cannot name an owner for is never signed: a host pins the owner, so an unowned set would be useless
// at best and unpinnable at worst.
func TestManagedSSHUserCAsRefusesSetWithoutOwner(t *testing.T) {
	provider, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	caPublic, _, _ := ed25519.GenerateKey(rand.Reader)
	sshPublic, _ := ssh.NewPublicKey(caPublic)
	set := managedssh.TrustedUserCASet{Keys: []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublic)))}, Principal: "pb:m1", Version: 1}
	if w := userCAsRequest(t, provider, set); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("set without owner served: %d %s", w.Code, w.Body)
	}
}

func TestManagedSSHUserCAsUnavailableWithoutSigner(t *testing.T) {
	set := managedssh.TrustedUserCASet{Keys: []string{"ssh-ed25519 x"}, Principal: "pb:m1", Version: 1}
	if w := userCAsRequest(t, (*mint.Provider)(nil), set); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unsigned set served: %d %s", w.Code, w.Body)
	}
}
