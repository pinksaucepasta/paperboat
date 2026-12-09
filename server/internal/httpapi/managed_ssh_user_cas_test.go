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

type jwksKeys map[string]ed25519.PublicKey

func (k jwksKeys) Lookup(_ context.Context, id string) (ed25519.PublicKey, bool, error) {
	key, ok := k[id]
	return key, ok, nil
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
	keys, err := jwks.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	caPublic, _, _ := ed25519.GenerateKey(rand.Reader)
	sshPublic, _ := ssh.NewPublicKey(caPublic)
	set := managedssh.TrustedUserCASet{Keys: []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublic)))}, Principal: "pb:m1", RevokedKeyIDs: []string{"paperboat:u2:s2:m1"}, Version: 5}
	w := userCAsRequest(t, provider, set)
	var response struct {
		Data wire.UserCAsDocument `json:"data"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	opts := wire.VerifyOptions{MachineID: "m1", MachineGeneration: 2, MinVersion: 5, Now: time.Now()}
	claims, err := wire.Verify(context.Background(), response.Data.Signed, jwksKeys(keys), opts)
	if err != nil || claims.Version != 5 || claims.Keys[0] != set.Keys[0] || claims.RevokedKeyIDs[0] != set.RevokedKeyIDs[0] || claims.Principal != "pb:m1" {
		t.Fatalf("signed set %+v, %v", claims, err)
	}
	if claims.ExpiresAt-claims.IssuedAt != int64(wire.MaxCASetLifetime/time.Second) {
		t.Fatalf("lifetime %d", claims.ExpiresAt-claims.IssuedAt)
	}
	opts.MinVersion = 6
	if _, err := wire.Verify(context.Background(), response.Data.Signed, jwksKeys(keys), opts); !errors.Is(err, wire.ErrStale) {
		t.Fatalf("replay below the applied version: %v", err)
	}
	// Another server key (an attacker's own mint) is refused by the published JWKS.
	other, _ := mint.NewEphemeral(time.Hour)
	forged := userCAsRequest(t, other, set)
	_ = json.Unmarshal(forged.Body.Bytes(), &response)
	opts.MinVersion = 5
	if _, err := wire.Verify(context.Background(), response.Data.Signed, jwksKeys(keys), opts); !errors.Is(err, wire.ErrBadSignature) {
		t.Fatalf("set signed by another key: %v", err)
	}
}

func TestManagedSSHUserCAsUnavailableWithoutSigner(t *testing.T) {
	set := managedssh.TrustedUserCASet{Keys: []string{"ssh-ed25519 x"}, Principal: "pb:m1", Version: 1}
	if w := userCAsRequest(t, (*mint.Provider)(nil), set); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unsigned set served: %d %s", w.Code, w.Body)
	}
}
