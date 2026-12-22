package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/browseraccess"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
)

// A new public raw-TCP tunnel past the plan's limit is a typed 409 that names the limit and both ways out.
func TestPublicTCPLimitIsATyped409(t *testing.T) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/tunnels", nil)
	err := fmt.Errorf("create tunnel: %w", &planlimits.LimitError{Kind: planlimits.PublicTCP, Plan: planlimits.Free, Limit: 1, Used: 1})
	if !writePreviewTunnelLimitReached(recorder, request, err) {
		t.Fatal("the limit was not handled")
	}
	var body struct {
		Error struct{ Code, Message string }
	}
	if recorder.Code != http.StatusConflict || json.Unmarshal(recorder.Body.Bytes(), &body) != nil {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if body.Error.Code != "public_tcp_limit_reached" || !strings.Contains(body.Error.Message, "limit of 1 public TCP tunnels") || !strings.Contains(body.Error.Message, "upgrade your plan") || !strings.Contains(body.Error.Message, "own tunnel edge") {
		t.Fatalf("error=%+v", body.Error)
	}
}

// Free includes no public TCP tunnel (user decision 2026-11-28): the refusal says Pro is needed and names private access.
func TestPublicTCPOnFreeNeedsPro(t *testing.T) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/tunnels", nil)
	err := &planlimits.LimitError{Kind: planlimits.PublicTCP, Plan: planlimits.Free, Limit: 0, Used: 0}
	if !writePreviewTunnelLimitReached(recorder, request, err) {
		t.Fatal("the limit was not handled")
	}
	var body struct {
		Error struct {
			Code, Message string
			Details       map[string]any
		}
	}
	if recorder.Code != http.StatusConflict || json.Unmarshal(recorder.Body.Bytes(), &body) != nil {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	// R7 b: pb words the refusal from these details (cli/internal/api planLimitMessage); without them it printed the
	// generic plan-limit text.
	if limit, ok := body.Error.Details["limit"].(float64); !ok || limit != 0 || body.Error.Details["plan"] != "free" || body.Error.Details["kind"] != string(planlimits.PublicTCP) {
		t.Fatalf("details=%#v (want plan free, limit 0)", body.Error.Details)
	}
	if body.Error.Code != "public_tcp_limit_reached" || !strings.HasPrefix(body.Error.Message, "Public TCP tunnels need Pro. Or run them on your own edge: self-hosted edges have no plan limits (`pb edge --help`). To reach the port privately from your own machines, use the machine's private address (`pb resolve <machine>` shows its 127.100.x.y address).") || strings.Contains(body.Error.Message, "limit of 0") {
		t.Fatalf("error=%+v", body.Error)
	}
}

// UDP is counted apart from TCP, so its refusals name UDP.
func TestPublicUDPLimitNamesUDP(t *testing.T) {
	for want, limit := range map[string]*planlimits.LimitError{
		PublicUDPNeedsPro:                {Kind: planlimits.PublicUDP, Plan: planlimits.Free},
		"limit of 10 public UDP tunnels": {Kind: planlimits.PublicUDP, Plan: planlimits.Pro, Limit: 10, Used: 10},
	} {
		recorder := httptest.NewRecorder()
		if !writePreviewTunnelLimitReached(recorder, httptest.NewRequest(http.MethodPost, "/v1/tunnels", nil), limit) {
			t.Fatal("the limit was not handled")
		}
		var body struct {
			Error struct{ Code, Message string }
		}
		if recorder.Code != http.StatusConflict || json.Unmarshal(recorder.Body.Bytes(), &body) != nil || body.Error.Code != "public_udp_limit_reached" || !strings.Contains(body.Error.Message, want) {
			t.Fatalf("status=%d body=%s, want %q", recorder.Code, recorder.Body.String(), want)
		}
	}
}

// P4 on Free: a fully public viewer policy is refused, naming Pro and the self-hosted edge that is not gated.
func TestBrowserPublicOnFreeNamesSelfHostedEdge(t *testing.T) {
	recorder := httptest.NewRecorder()
	browserViewerPolicyError(recorder, httptest.NewRequest(http.MethodPut, "/v1/previews/p/viewer-policy", nil), browseraccess.ErrPlanBrowserPublic)
	var body struct {
		Error struct{ Code, Message string }
	}
	if recorder.Code != http.StatusConflict || json.Unmarshal(recorder.Body.Bytes(), &body) != nil {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if body.Error.Code != "browser_public_needs_pro" || body.Error.Message != "On the free plan, browser visitors must sign in; APIs and webhooks still pass. Upgrade to Pro for fully public. Or run it on your own edge: self-hosted edges have no plan limits (`pb edge --help`)." {
		t.Fatalf("error=%+v", body.Error)
	}
}

// R7: `pb tunnel route add --protocol tcp` on Free reached writeTunnelResourceError, which had no plan-limit case, and
// answered 500 (pb retried and said "temporarily unavailable"). It is the same typed 409, details and text as create.
func TestPublicTCPRouteAddOnFreeIsATyped409(t *testing.T) {
	// Through the real route-create handler (P2, F13-03T): the service refuses as tunnelv1 does on Free.
	service := &resourceAPIStub{createRouteFn: func(context.Context, previewtunnelapi.RequestContext, string, tunnelv1.RouteCreateRequest) (tunnelv1.RouteMutationResult, error) {
		return tunnelv1.RouteMutationResult{}, fmt.Errorf("create route: %w", &planlimits.LimitError{Kind: planlimits.PublicTCP, Plan: planlimits.Free, Limit: 0, Used: 0})
	}}
	reqBody := []byte(`{"name":"db","protocol":"tcp","host_match":{"type":"managed_exact"},"origin":{"scheme":"tcp","address":"127.0.0.1:5432","preserve_host":false}}`)
	request := tunnelHandlerRequest(http.MethodPost, "/v1/tunnels/tun_1/routes", reqBody)
	request.SetPathValue("tunnel_id", "tun_1")
	request.Header.Set("Idempotency-Key", "route_tcp_free_1")
	recorder := httptest.NewRecorder()
	tunnelResourceRouteCreate(service).ServeHTTP(recorder, request)
	var body struct {
		Error struct {
			Code, Message string
			Retryable     *bool
			Details       map[string]any
		}
	}
	if recorder.Code != http.StatusConflict || json.Unmarshal(recorder.Body.Bytes(), &body) != nil {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if body.Error.Code != "public_tcp_limit_reached" || body.Error.Retryable == nil || *body.Error.Retryable || body.Error.Details["plan"] != "free" || body.Error.Details["limit"] != float64(0) {
		t.Fatalf("error=%+v", body.Error)
	}
	if !strings.HasPrefix(body.Error.Message, PublicTCPNeedsPro) || !strings.Contains(body.Error.Message, "self-hosted edges have no plan limits") || !strings.Contains(body.Error.Message, "pb resolve <machine>") {
		t.Fatalf("message=%q", body.Error.Message)
	}
}
