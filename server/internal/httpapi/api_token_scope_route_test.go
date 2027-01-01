package httpapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/peeridentity"
)

// A scoped API token reads and changes only what its scope is checked on; a route nobody listed is refused.
func TestScopedTokenRoute(t *testing.T) {
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"GET", "/v1/favorites", false},
		{"GET", "/v1/a-route-added-later", false},
		{"GET", "/v1/machines/m1", true},
		{"GET", "/v1/machines/m1/config-assignment", false},
		{"GET", "/v1/machines/m1/config-assignment/warning", false},
		{"GET", "/v1/machines/m1/config-rule", false},
		{"GET", "/v1/machines/m1/maintenance-approvals", false},
		{"GET", "/v1/machines/m1/private-access-policy", false},
		{"GET", "/v1/machines/m1/discovered", false},
		{"GET", "/v1/machines/m1/update-status", true},
		{"GET", "/v1/e2ee/pending-endpoints", true}, // pb asks with every refresh; the answer is empty
		{"GET", "/v1/machines/running-counts", false},
		{"GET", "/v1/machines/overview", false},
		{"GET", "/v1/machines/update-summary", false},
		{"GET", "/v1/terminal-sessions", true},
		{"GET", "/v1/terminal-sessions/s1/browser-access-policy", false},
		{"GET", "/v1/tunnels", true},
		{"GET", "/v1/tunnels/t1/routes", true},
		{"GET", "/v1/services", true},
		{"GET", "/v1/machine-services", true},
		{"POST", "/v1/apps/a1/file-transfer-descriptor", false}, // a scope cannot name a phone
		{"GET", "/v1/teams/acme/recordings", true},
		{"GET", "/v1/teams", false},
		{"GET", "/v1/teams/acme", false},
		{"GET", "/v1/teams/acme/machines", false},
		{"GET", "/v1/workspaces/acme/policy", false},
		{"GET", "/v1/workspaces/acme/tags", false},
		{"GET", "/v1/workspaces/acme/recipes", false},
		{"GET", "/v1/workspaces/acme/api-tokens", true},
		{"GET", "/v1/activity", false},
		{"GET", "/v1/flows", false},
		{"GET", "/v1/usage", false},
		{"GET", "/v1/domains", false},
		{"GET", "/v1/lazy-policies", false},
		{"GET", "/v1/app-deliveries", false},
		{"GET", "/v1/team-inbox/requests", false},
		{"POST", "/v1/team-inbox/requests", false},
		{"GET", "/v1/team-inbox/send-mode", true}, // pb send; teaminbox checks the machines
		{"POST", "/v1/sends/prepare", true},
		{"POST", "/v1/team-inbox/files", false},
		{"GET", "/v1/auth/cli-client-sessions", false},
		{"GET", "/v1/machines", true},
		{"GET", "/v1/search", false},
		{"HEAD", "/v1/search", false},
		{"POST", "/v1/machines/m1/exec-descriptor", true},
		{"POST", "/v1/native-private-access/grants", true},
		{"PUT", "/v1/native-private-access/grants", false},
		{"POST", "/v1/native-private-access/other", false},
		{"POST", "/v1/machines/m1/file-transfer-descriptor", true},
		{"POST", "/v1/machines/m1/terminal-sessions", true},
		{"POST", "/v1/terminal-sessions/s1/connection-descriptor", true},
		{"POST", "/v1/machines/m1/events/wait", true},
		{"POST", "/v1/peer-network/config", true},
		{"POST", "/v1/machines/m1/ssh-certificate", true},
		{"POST", "/v1/machines/m1/ssh-descriptor", true},
		{"PUT", "/v1/machines/m1/network-latency", true}, // for its own machine only (machineLatencyReport)
		{"PUT", "/v1/machines/m1/tags/network-latency", false},
		{"POST", "/v1/machines/m1/network-latency", false},
		{"PUT", "/v1/ssh/client-keys/abc", false},
		{"POST", "/v1/workspaces/acme/policy/explain", false},
		{"POST", "/v1/auth/api-token-sessions", true},
		{"POST", "/v1/mcp-tool-calls", true}, // pb mcp adds its calls to the person's activity
		{"GET", "/v1/mcp-tool-calls", false},
		{"POST", "/v1/mcp-tool-calls/x", false},
		{"DELETE", "/v1/mcp-clients/x", false},
		{"PUT", "/v1/workspaces/acme/policy", false},
		{"PUT", "/v1/favorites", false},
		{"POST", "/v1/teams/acme/machine-grants", false},
		{"PUT", "/v1/machines/m1/capabilities", false},
		{"DELETE", "/v1/machines/m1", false},
		{"POST", "/v1/machines/m1/terminal-sessions/s1/close", true},
		{"POST", "/v1/terminal-sessions/s1/sharing", false},
		{"PATCH", "/v1/tunnels/t1", false},
		{"POST", "/v1/machines/m1/tunnels", false},
	} {
		if got := scopedTokenRoute(httptest.NewRequest(c.method, c.path, nil)); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.method, c.path, got, c.want)
		}
	}
	// pb login registers the session's own endpoint certificate, always as a fresh enrollment
	// (identitybootstrap.EnrollCLI); the server binds it to this session (peeridentity
	// BootstrapFresh: EndpointID is the session), so it reaches nothing beyond the session.
	r := httptest.NewRequest("POST", "/v1/e2ee/bootstrap", nil)
	r.Header.Set("X-Paperboat-Fresh-Enrollment", "1")
	if !scopedTokenRoute(r) {
		t.Error("a scoped session cannot register its own E2EE certificate, so pb login --api-token fails")
	}
	if scopedTokenRoute(httptest.NewRequest("POST", "/v1/workspaces/acme/api-tokens", nil)) {
		t.Error("a scoped token may create API tokens")
	}
	if !scopedTokenRoute(httptest.NewRequest("DELETE", "/v1/workspaces/acme/api-tokens/apitok_1", nil)) {
		t.Error("a scoped token cannot revoke API tokens")
	}
}

// The endpoints waiting for approval are other machines and sign-ins of the creator: a scoped token's session is told of none.
func TestScopedTokenHasNoPendingEndpoints(t *testing.T) {
	reader := pendingEndpointReaderFunc(func(context.Context, string, time.Time) ([]peeridentity.EndpointEnrollmentRequest, error) {
		t.Error("the waiting endpoints were read")
		return nil, nil
	})
	ctx := context.WithValue(auth.WithScopedToken(t.Context(), "apitok_1"), authContextKey{}, principal{Client: &auth.ClientPrincipal{}})
	w := httptest.NewRecorder()
	pendingEndpoints(reader, nil)(w, httptest.NewRequestWithContext(ctx, "GET", "/v1/e2ee/pending-endpoints", nil))
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"data":[]}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// A team's token is told only of the waiting endpoints that are machines of the team.
func TestTeamTokenPendingEndpoints(t *testing.T) {
	waiting := pendingEndpointReaderFunc(func(context.Context, string, time.Time) ([]peeridentity.EndpointEnrollmentRequest, error) {
		return []peeridentity.EndpointEnrollmentRequest{{ID: "r1", EndpointID: "mch_team"}, {ID: "r2", EndpointID: "mch_personal"}, {ID: "r3", EndpointID: "mch_signed_in"}}, nil
	})
	for team, want := range map[string]string{"own-team": "mch_team mch_signed_in", "": "mch_team mch_personal mch_signed_in"} {
		client := auth.ClientPrincipal{APITokenID: "apitok_1", APITokenTeamID: team, MachineID: "mch_signed_in"}
		w := httptest.NewRecorder()
		pendingEndpoints(waiting, teamMachinesOnly{})(w, httptest.NewRequestWithContext(clientContext(t.Context(), client), "GET", "/v1/e2ee/pending-endpoints", nil))
		var out struct {
			Data []struct {
				EndpointID string `json:"endpoint_id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, d := range out.Data {
			got = append(got, d.EndpointID)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("token of %q: %v, want %s", team, got, want)
		}
	}
}

type teamMachinesOnly struct{}

func (teamMachinesOnly) CredentialSees(_ context.Context, _, _, id string) (bool, error) {
	return id == "mch_team", nil
}
