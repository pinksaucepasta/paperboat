package httpapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	sharedtunnel "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// A team's machine creates a tunnel for its team, or for the person whose request it carries the control plane's credential of;
// never for the account that added it. A personal machine is its owner's either way.
func TestATunnelOfATeamsMachineIsMadeByTheMachineOrThePersonWhoAsked(t *testing.T) {
	signer, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	const issuer = "https://api.example.test"
	const fields = `"name":"demo","access_mode":"private","origin":{"scheme":"http","address":"127.0.0.1:3000"}}`
	var document tunnelCreateDocument
	if err := json.Unmarshal([]byte("{"+fields), &document); err != nil {
		t.Fatal(err)
	}
	passed, err := document.passedOn()
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(passed)
	now := time.Now().UTC()
	credential := func(signer *mint.Provider, change func(*mint.CredentialInput)) string {
		t.Helper()
		input := mint.CredentialInput{Issuer: issuer, Audience: "paperboat-machine", Subject: "usr_member", JTI: "token_10000000-0000-4000-8000-000000000001", IssuedAt: now, ExpiresAt: now.Add(time.Minute),
			CredentialClass: "tunnel_create", Scopes: []string{"tunnel:create"}, EnvironmentID: "env_1", AccountID: "usr_member", UserID: "usr_member", ActorID: "usr_member", MachineID: "machine_1",
			OperationID: "operation_10000000-0000-4000-8000-000000000002", IdempotencyKey: "op_create_1", RequestHash: hex.EncodeToString(digest[:]), RequestID: "req_1", CorrelationID: "corr_1"}
		change(&input)
		token, err := signer.SignCredential(input)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	unchanged := func(*mint.CredentialInput) {}
	for name, tc := range map[string]struct {
		team, asked, workspace string
		status                 int
		maker                  string
	}{
		"the machine itself":                 {team: "team-one", status: http.StatusAccepted, maker: "machine_1"},
		"a person who asked it":              {team: "team-one", asked: credential(signer, unchanged), status: http.StatusAccepted, maker: "usr_member"},
		"a personal machine":                 {status: http.StatusAccepted, maker: "usr_enroller"},
		"a personal machine that was asked":  {asked: credential(signer, unchanged), status: http.StatusAccepted, maker: "usr_enroller"},
		"the machine, in its team":           {team: "team-one", workspace: "team-one", status: http.StatusAccepted, maker: "machine_1"},
		"a team's machine in Personal":       {team: "team-one", workspace: "personal", status: http.StatusForbidden},
		"a team's machine in another team":   {team: "team-one", workspace: "team-two", status: http.StatusForbidden},
		"asked on another machine":           {team: "team-one", asked: credential(signer, func(c *mint.CredentialInput) { c.MachineID = "machine_2" }), status: http.StatusUnauthorized},
		"asked for another request":          {team: "team-one", asked: credential(signer, func(c *mint.CredentialInput) { c.IdempotencyKey = "op_create_2" }), status: http.StatusUnauthorized},
		"asked for another tunnel":           {team: "team-one", asked: credential(signer, func(c *mint.CredentialInput) { c.RequestHash = strings.Repeat("a", 64) }), status: http.StatusUnauthorized},
		"a credential of somebody else's":    {team: "team-one", asked: credential(stranger, unchanged), status: http.StatusUnauthorized},
		"no credential at all in the header": {team: "team-one", asked: "usr_member", status: http.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			service := &tunnelAPIStub{createResult: tunnelMutationResult("running", "connecting")}
			verifier := &tunnelIdentityVerifier{claims: controlplane.MachineRequestClaims{UserID: "usr_enroller", OwnerTeamID: tc.team, MachineID: "machine_1", InstallationGeneration: 3, OperationID: "op_create_1"}}
			selected := ""
			if tc.workspace != "" {
				selected = `"workspace":"` + tc.workspace + `",`
			}
			request := tunnelMachineHandlerRequest(http.MethodPost, "/v1/tunnels", []byte("{"+selected+fields))
			request.Header.Set("Idempotency-Key", "op_create_1")
			request.Header.Set("Authorization", "Bearer signed-machine-identity")
			request.Header.Set("X-Paperboat-Machine-Identity", "signed-machine-identity")
			request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString([]byte("signed-proof")))
			if tc.asked != "" {
				request.Header.Set(sharedtunnel.AskedByHeader, tc.asked)
			}
			response := httptest.NewRecorder()
			askedByPerson(signer, issuer, tunnelCreate(service, verifier, nil)).ServeHTTP(response, request)
			actor := service.createReq.Actor
			if response.Code != tc.status || actor.ActorID != tc.maker {
				t.Fatalf("status=%d, made by %q, want %d by %q: %s", response.Code, actor.ActorID, tc.status, tc.maker, response.Body)
			}
			if tc.maker != "" && (actor.AccountID != "usr_enroller" || actor.HostTeamID != tc.team || service.createWorkspace.TeamID != tc.team) {
				t.Errorf("actor=%+v in workspace %+v", actor, service.createWorkspace)
			}
		})
	}
}
