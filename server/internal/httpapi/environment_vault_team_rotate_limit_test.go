package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/environment"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

// A 10,000-member team rotate with every field at its protocol maximum fits the rotate body bound;
// one byte more is refused before it is decoded.
func TestVaultTeamRotateBodyBoundFitsTenThousandMembers(t *testing.T) {
	grant := strings.Repeat("A", (environment.MaximumTeamGrantBytes*8+5)/6)
	id := strings.Repeat("a", 128)
	record := strings.Repeat("B", ((20+1024+64+16)*8+5)/6) // the smallest variable, with 1,024 bytes of claims
	request := environment.VaultTeamRotate{
		OperationID:      strings.Repeat("o", 128),
		RemoveAccountIDs: make([]string, environment.MaximumVaultTeamMembers()),
		GrantEnvelopes:   make([]string, environment.MaximumVaultTeamMembers()),
		ScopeEnvelope:    strings.Repeat("C", (environment.MaximumVaultScopeBytes*8+5)/6),
		VaultEnvelope:    strings.Repeat("D", (environment.MaximumPasswordVaultBytes*8+5)/6),
	}
	for i := range request.GrantEnvelopes {
		request.GrantEnvelopes[i], request.RemoveAccountIDs[i] = grant, id
	}
	request.Records.ExpectedSequence = 1 << 52
	for i := 0; i < vaultprotocol.MaximumScopeRecords; i++ {
		request.Records.Envelopes = append(request.Records.Envelopes, record)
		request.Records.DocumentIDs = append(request.Records.DocumentIDs, "sha256:"+strings.Repeat("0", 64))
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > environment.MaximumVaultTeamRotateBodyBytes(environment.MaximumVaultTeamMembers()) {
		t.Fatalf("maximal request is %d bytes, bound %d", len(body), environment.MaximumVaultTeamRotateBodyBytes(environment.MaximumVaultTeamMembers()))
	}
	decode := func(raw []byte) (bool, int) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/v1/environment/teams/team_a/rotate", bytes.NewReader(raw))
		limitEnvironmentJSON(w, r, int64(environment.MaximumVaultTeamRotateBodyBytes(environment.MaximumVaultTeamMembers())))
		var out environment.VaultTeamRotate
		return decodeStrictJSON(w, r, &out), w.Code
	}
	if ok, code := decode(body); !ok {
		t.Fatalf("maximal 10,000-member rotate refused: %d", code)
	}
	over := append(bytes.TrimSuffix(body, []byte("}")), []byte(strings.Repeat(" ", environment.MaximumVaultTeamRotateBodyBytes(environment.MaximumVaultTeamMembers())-len(body)+1)+"}")...)
	if ok, code := decode(over); ok || code != http.StatusBadRequest {
		t.Fatalf("body over the bound accepted: ok=%v code=%d", ok, code)
	}
}
