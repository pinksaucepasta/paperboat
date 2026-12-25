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
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol/vaultprotocoltest"
)

// A 10,000-member team rotate with every field at its protocol maximum fits the rotate body bound;
// one byte more is refused before it is decoded.
func TestVaultTeamRotateBodyBoundFitsTenThousandMembers(t *testing.T) {
	body, err := json.Marshal(vaultprotocoltest.LargestTeamRotate(environment.MaximumVaultTeamMembers()))
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > vaultprotocol.TeamRotateBytes(environment.MaximumVaultTeamMembers()) {
		t.Fatalf("maximal request is %d bytes, bound %d", len(body), vaultprotocol.TeamRotateBytes(environment.MaximumVaultTeamMembers()))
	}
	decode := func(raw []byte) (bool, int) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/v1/environment/teams/team_a/rotate", bytes.NewReader(raw))
		limitEnvironmentJSON(w, r, int64(vaultprotocol.TeamRotateBytes(environment.MaximumVaultTeamMembers())))
		var out environment.VaultTeamRotate
		return decodeStrictJSON(w, r, &out), w.Code
	}
	if ok, code := decode(body); !ok {
		t.Fatalf("maximal 10,000-member rotate refused: %d", code)
	}
	over := append(bytes.TrimSuffix(body, []byte("}")), []byte(strings.Repeat(" ", vaultprotocol.TeamRotateBytes(environment.MaximumVaultTeamMembers())-len(body)+1)+"}")...)
	if ok, code := decode(over); ok || code != http.StatusBadRequest {
		t.Fatalf("body over the bound accepted: ok=%v code=%d", ok, code)
	}
}
