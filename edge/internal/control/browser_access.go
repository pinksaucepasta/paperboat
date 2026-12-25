package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/strictjson"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

var (
	ErrBrowserUnauthenticated = errors.New("browser authentication required")
	ErrBrowserDenied          = errors.New("browser resource unavailable")
	// ErrBrowserNoAccess is control's 403: the name exists and this account may not open it (a 404 is a name that
	// does not exist). It is an ErrBrowserDenied.
	ErrBrowserNoAccess = fmt.Errorf("%w: this account may not open it", ErrBrowserDenied)
	// ErrBrowserRouteUnavailable: the visitor's grant holds, but no live machine serves the route right now
	// (offline, removed, or its carrier moving). Control's 409 route_unavailable.
	ErrBrowserRouteUnavailable = errors.New("browser route has no live machine")
	// ErrBrowserCapacity: control's 429 browser_access_busy (too many sign-ins or credentials in progress for the
	// address), a retryable state, not an outage.
	ErrBrowserCapacity        = errors.New("browser access is busy")
	ErrLazyHostOffline        = errors.New("lazy tunnel host offline")
	ErrLazyOriginUnavailable  = errors.New("lazy tunnel origin unavailable")
	ErrLazyActivationTimeout  = errors.New("lazy temporary tunnel activation timed out")
	ErrLazyGenerationConflict = errors.New("lazy temporary tunnel generation changed")
	ErrLazyForwardingFailed   = errors.New("lazy temporary tunnel forwarding failed")
	ErrLazyCooldown           = errors.New("lazy temporary tunnel activation cooling down")
	ErrLazyCapacity           = errors.New("lazy temporary tunnel activation capacity exceeded")
)

type BrowserBegin struct {
	TransactionID string    `json:"transaction_id"`
	State         string    `json:"state"`
	ExpiresAt     time.Time `json:"expires_at"`
	LoginOrigin   string    `json:"login_origin"`
}
type BrowserSession struct {
	Token      string    `json:"token"`
	ReturnPath string    `json:"return_path"`
	ExpiresAt  time.Time `json:"expires_at"`
}
type BrowserAuthorizeRequest struct {
	GrantID        string `json:"grant_id,omitempty"`
	CredentialKind string `json:"credential_kind,omitempty"`
	Token          string `json:"token"`
	Host           string `json:"host"`
	ResourceKind   string `json:"resource_kind"`
	ResourceID     string `json:"resource_id"`
	RouteID        string `json:"route_id"`
}

// BrowserAccessClient uses the existing authenticated edge control connection.
// Browser credentials are carried only in bounded request bodies, never URLs.
type BrowserAccessClient struct {
	HTTP         *HTTPClient
	NodeID       string
	ProcessEpoch string
}

type clientIPKey struct{}

// WithClientIP records the visitor's address, as the edge resolved it behind its trusted proxies, for a sign-in begin:
// the control plane rate-limits anonymous begins per client address and cannot see it from the edge's own connection.
func WithClientIP(ctx context.Context, ip string) context.Context {
	return context.WithValue(ctx, clientIPKey{}, ip)
}

func (c *BrowserAccessClient) Begin(ctx context.Context, host, path string) (BrowserBegin, error) {
	var out BrowserBegin
	clientIP, _ := ctx.Value(clientIPKey{}).(string)
	err := c.call(ctx, "begin", struct {
		Host       string `json:"host"`
		ReturnPath string `json:"return_path"`
		ClientIP   string `json:"client_ip,omitempty"`
	}{host, path, clientIP}, &out)
	return out, err
}
func (c *BrowserAccessClient) Redeem(ctx context.Context, transaction, state, handoff, host, origin string) (BrowserSession, error) {
	var out BrowserSession
	err := c.call(ctx, "redeem", struct {
		TransactionID string `json:"transaction_id"`
		State         string `json:"state"`
		Handoff       string `json:"handoff"`
		Host          string `json:"host"`
		Origin        string `json:"origin"`
	}{transaction, state, handoff, host, origin}, &out)
	return out, err
}
func (c *BrowserAccessClient) Authorize(ctx context.Context, in BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error) {
	var out connectorprotocol.IngressDecision
	err := c.call(ctx, "authorize", in, &out)
	return out, err
}

// Lookup asks about a name the edge cannot serve for a browser session. Control never answers 200: 401 is sign in
// again (ErrBrowserUnauthenticated), 403 the name exists and this account may not open it (ErrBrowserNoAccess), 404 no
// such name (ErrBrowserDenied), 409 route_unavailable it may, and no live machine serves it (ErrBrowserRouteUnavailable).
func (c *BrowserAccessClient) Lookup(ctx context.Context, token, host, path string) error {
	return c.call(ctx, "lookup", struct {
		Token      string `json:"token"`
		Host       string `json:"host"`
		ReturnPath string `json:"return_path"`
	}{token, host, path}, &struct{}{})
}

// Activate asks the browser authority to instantiate a dormant restricted
// temporary tunnel. The returned decision is evidence of server authorization; callers
// still acquire the resulting route and authorize its concrete binding.
func (c *BrowserAccessClient) Activate(ctx context.Context, in BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error) {
	var out connectorprotocol.IngressDecision
	err := c.call(ctx, "activate", in, &out)
	return out, err
}

func (c *BrowserAccessClient) call(ctx context.Context, action string, input, output any) (resultErr error) {
	if c == nil || c.HTTP == nil || ctx == nil || connectorprotocol.ValidateIdentifier(c.NodeID) != nil || connectorprotocol.ValidateOpaqueEpoch(c.ProcessEpoch) != nil {
		return ErrControlInvalid
	}
	if err := c.HTTP.awaitNodeReady(ctx); err != nil {
		return err
	}
	ctx, finish := c.HTTP.startRequest(ctx, "connector_admission", "browser_"+action)
	defer func() { finish(resultErr) }()
	body, err := json.Marshal(input)
	defer clearControlBytes(body)
	if err != nil || len(body) > 16<<10 {
		return ErrControlInvalid
	}
	endpoint := c.HTTP.base.ResolveReference(&url.URL{Path: "/v1/edge/browser-access/" + action})
	client := c.HTTP.client
	if action == "activate" {
		bounded := *client
		bounded.Timeout = 10 * time.Second
		client = &bounded
	}
	// A resend after a rollout cut is safe for every action: authorize is a read, activate joins
	// the activation already claimed, a resent begin leaves one unused transaction that expires,
	// and the server redeems a handoff once, so a resent redeem can only be refused.
	var response *http.Response
	for attempt := 1; ; attempt++ {
		request, buildErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
		if buildErr != nil {
			return ErrControlInvalid
		}
		request.Header.Set("Authorization", "Bearer "+c.HTTP.credential)
		request.Header.Set("X-Paperboat-Edge-Node-ID", c.NodeID)
		request.Header.Set("X-Paperboat-Edge-Process-Epoch", c.ProcessEpoch)
		request.Header.Set("Content-Type", "application/json")
		c.HTTP.applyTraceHeaders(ctx, request.Header)
		if response, err = client.Do(request); err == nil || !resendAfterCut(ctx, attempt, err) {
			break
		}
	}
	if err != nil {
		if action == "activate" && (errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded) {
			return &RequestFailure{Path: "/v1/edge/browser-access/activate", Category: "transport", SupportReference: controlReference(ctx), Err: ErrLazyActivationTimeout, Cause: err}
		}
		return &RequestFailure{Path: "/v1/edge/browser-access/" + action, Category: "transport", SupportReference: controlReference(ctx), Err: ErrControlUnavailable, Cause: err}
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusUnauthorized:
		return &RequestFailure{Path: "/v1/edge/browser-access/" + action, Status: response.StatusCode, Category: "http_status", SupportReference: controlReference(ctx), Err: ErrBrowserUnauthenticated}
	case http.StatusForbidden:
		return &RequestFailure{Path: "/v1/edge/browser-access/" + action, Status: response.StatusCode, Category: "http_status", SupportReference: controlReference(ctx), Err: ErrBrowserNoAccess}
	case http.StatusNotFound:
		return &RequestFailure{Path: "/v1/edge/browser-access/" + action, Status: response.StatusCode, Category: "http_status", SupportReference: controlReference(ctx), Err: ErrBrowserDenied}
	case http.StatusOK:
	default:
		// The answer's responder and code are kept, so a report tells capacity from an outage (12-08: 503 bursts could
		// not be told apart in the edge logs).
		data, _ := io.ReadAll(io.LimitReader(response.Body, (4<<10)+1))
		defer clearControlBytes(data)
		failure := answeredFailure(ctx, "/v1/edge/browser-access/"+action, response, data)
		if classified := classifyBrowserAccessError(data, action); classified != nil {
			failure.Err = classified
		}
		return failure
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (32<<10)+1))
	defer clearControlBytes(data)
	if err != nil {
		return &RequestFailure{Path: "/v1/edge/browser-access/" + action, Category: "transport", SupportReference: controlReference(ctx), Err: ErrControlUnavailable, Cause: err}
	}
	if len(data) > 32<<10 {
		return ErrControlUnavailable
	}
	if err := strictjson.DecodeResponse(data, output, 64); err != nil {
		return &RequestFailure{Path: "/v1/edge/browser-access/" + action, Category: "response_invalid", SupportReference: controlReference(ctx), Err: ErrControlUnavailable, Cause: err}
	}
	return nil
}

func classifyBrowserAccessError(data []byte, action string) error {
	if len(data) > 4<<10 {
		return nil
	}
	var wire struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &wire) != nil {
		return nil
	}
	if wire.Error.Code == "route_unavailable" {
		return ErrBrowserRouteUnavailable
	}
	if wire.Error.Code == "browser_access_busy" {
		return ErrBrowserCapacity
	}
	if action != "activate" {
		return nil
	}
	switch wire.Error.Code {
	case "host_offline":
		return ErrLazyHostOffline
	case "origin_unavailable":
		return ErrLazyOriginUnavailable
	case "activation_timeout":
		return ErrLazyActivationTimeout
	case "forwarding_failed":
		return ErrLazyForwardingFailed
	case "activation_cooldown":
		return ErrLazyCooldown
	case "generation_conflict", "owner_replaced":
		return ErrLazyGenerationConflict
	case "activation_capacity", "activation_limit", "capacity", "policy_limit":
		return ErrLazyCapacity
	default:
		return nil
	}
}
