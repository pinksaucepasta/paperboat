package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	sharedtunnel "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

func errorCode(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var envelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("body %q: %v", response.Body.String(), err)
	}
	return envelope.Error.Code
}

// "End only its lease" says whether a tunnel is permanent, so it says it to nobody but the machine that proved itself:
// an unproven one gets the same 401 whether the tunnel is temporary, permanent or not there.
func TestEndLeaseAnswersNothingBeforeTheMachineProvesItself(t *testing.T) {
	remove := func(temporary bool, operation string) *httptest.ResponseRecorder {
		verifier := &tunnelIdentityVerifier{method: http.MethodDelete, path: "/v1/tunnels/tun_1", claims: controlplane.MachineRequestClaims{
			UserID: "acct_1", MachineID: "machine_1", InstallationGeneration: 3, OperationID: operation,
		}}
		request := tunnelMachineHandlerRequest(http.MethodDelete, "/v1/tunnels/tun_1", nil)
		request.SetPathValue("tunnel_id", "tun_1")
		request.Header.Set("If-Match", tunnelapi.ETag("tunnel", "tun_1", 1))
		request.Header.Set("Idempotency-Key", "op_end_1")
		request.Header.Set("Authorization", "Bearer signed-machine-identity")
		request.Header.Set("X-Paperboat-Machine-Identity", "signed-machine-identity")
		request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString([]byte("signed-proof")))
		request.Header.Set(sharedtunnel.EndLeaseHeader, "1")
		leases := &fakeTunnelLeaseAPI{temporary: temporary}
		response := httptest.NewRecorder()
		tunnelByLifetime(leases, tunnelLeaseStop(leases, verifier), tunnelDelete(&tunnelAPIStub{}, verifier)).ServeHTTP(response, request)
		return response
	}
	// A permanent ID and one that does not exist take the same path: neither has a lease.
	for name, temporary := range map[string]bool{"temporary": true, "permanent or unknown": false} {
		if response := remove(temporary, "op_other"); response.Code != http.StatusUnauthorized || errorCode(t, response) != "machine_identity_invalid" {
			t.Errorf("unproven, %s: %d %s", name, response.Code, response.Body.String())
		}
	}
	if response := remove(false, "op_end_1"); response.Code != http.StatusConflict || errorCode(t, response) != "tunnel_permanent" {
		t.Errorf("proven, permanent: %d %s", response.Code, response.Body.String())
	}
}

// The route of a temporary tunnel is not the caller's to add, change or delete.
func TestTemporaryTunnelRouteCannotBeChanged(t *testing.T) {
	refused := fmt.Errorf("route: %w", tunnelv1.ErrTemporary)
	service := &resourceAPIStub{
		createRouteFn: func(context.Context, tunnelapi.RequestContext, string, tunnelv1.RouteCreateRequest) (tunnelv1.RouteMutationResult, error) {
			return tunnelv1.RouteMutationResult{}, refused
		},
		patchRouteFn: func(context.Context, tunnelapi.RequestContext, string, string, tunnelv1.RoutePatchRequest) (tunnelv1.RouteMutationResult, error) {
			return tunnelv1.RouteMutationResult{}, refused
		},
		deleteRouteFn: func(context.Context, tunnelapi.RequestContext, string, string, tunnelv1.ResourceMutationInput) (tunnelv1.RouteMutationResult, error) {
			return tunnelv1.RouteMutationResult{}, refused
		},
	}
	for _, test := range []struct {
		method, path, body string
		handler            http.HandlerFunc
	}{
		{http.MethodPost, "/v1/tunnels/tun_1/routes", `{"name":"web","protocol":"http","host_match":{"type":"exact","hostname":"a.example.test"},"origin":{"scheme":"http","address":"127.0.0.1:3000","preserve_host":true}}`, tunnelResourceRouteCreate(service)},
		{http.MethodPatch, "/v1/tunnels/tun_1/routes/rte_1", `{"name":"web"}`, tunnelResourceRoutePatch(service)},
		{http.MethodDelete, "/v1/tunnels/tun_1/routes/rte_1", `{}`, tunnelResourceRouteDelete(service)},
	} {
		request := tunnelHandlerRequest(test.method, test.path, []byte(test.body))
		request.SetPathValue("tunnel_id", "tun_1")
		request.SetPathValue("route_id", "rte_1")
		request.Header.Set("Idempotency-Key", "route_1")
		request.Header.Set("If-Match", tunnelapi.ETag("route", "rte_1", 1))
		response := httptest.NewRecorder()
		test.handler.ServeHTTP(response, request)
		if response.Code != http.StatusConflict || errorCode(t, response) != "tunnel_temporary" {
			t.Errorf("%s: %d %s", test.method, response.Code, response.Body.String())
		}
	}
}
