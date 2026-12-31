package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/capver"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

const ClientID = "paperboat"

var ClientScopes = []string{
	"account:read", "clients:revoke", "machines:read", "machines:connect", "session:refresh", "diagnostics:upload",
	"tunnels:read", "tunnels:write", "operations:read", "operations:write",
}

// AppScopes is what the mobile app asks for: the server refuses an app that asks for more
// (server/internal/auth/device.go appScopes). inbox:share is accepted only on the Inbox share route.
var AppScopes = []string{"account:read", "machines:read", "machines:connect", "session:refresh", "tunnels:read", "inbox:share"}

type DeviceAuthorization struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

// DeviceJoin tells the server whether approving this login should also add the device: Enroll for
// a device that is not a machine yet (Workspace is the destination it asks for), or the machine
// it already is, which only signs it back in; and which installation the login comes from.
type DeviceJoin struct {
	Enroll            bool
	EnrolledMachineID string
	Workspace         string
	// Installation is this install's id (config.InstallationID): the new session replaces the install's older one.
	Installation string
}

// Validate refuses an approval link the browser should not open: https only, no credentials or fragment, the same
// page as verification_uri carrying this login's code, and bounded timings. pb and the Paperboat app both call it.
func (a DeviceAuthorization) Validate() error {
	u, e := url.Parse(a.VerificationURIComplete)
	base, b := url.Parse(a.VerificationURI)
	if e != nil || b != nil || u.User != nil || u.Fragment != "" || u.Scheme != "https" || u.Host == "" || u.Scheme != base.Scheme || u.Host != base.Host || u.Path != base.Path || u.Query().Get("code") != a.UserCode || a.UserCode == "" || a.ExpiresIn < 1 || a.ExpiresIn > 3600 || a.Interval < 1 || a.Interval > 60 {
		return errors.New("server returned an invalid browser approval link")
	}
	return nil
}

func DeviceAuthorize(ctx context.Context, baseURL, label, deviceType, osName string, join DeviceJoin, hc *http.Client) (DeviceAuthorization, error) {
	var out DeviceAuthorization
	scopes := ClientScopes
	if deviceType == "app" {
		scopes = AppScopes
	}
	body := map[string]any{"client_id": ClientID, "client_label": label, "device_type": deviceType, "os": osName, "scopes": scopes}
	if join.Installation != "" {
		body["installation_id"] = join.Installation
	}
	if join.Enroll {
		body["enroll"] = true
		if join.Workspace != "" {
			body["workspace"] = join.Workspace
		}
	} else if join.EnrolledMachineID != "" {
		body["enrolled_machine_id"] = join.EnrolledMachineID
	}
	err := retryBusy(ctx, func() error { return publicCall(ctx, baseURL, "/v1/auth/device/authorize", body, "", &out, hc) })
	return out, err
}

func RevokeToken(ctx context.Context, baseURL, token string, hc *http.Client) error {
	return (&clientapi.Client{BaseURL: baseURL, Options: publicCallOptions(hc)}).RevokeToken(ctx, token)
}
func RefreshToken(ctx context.Context, baseURL, refreshToken, attemptID string, hc *http.Client) (clientapi.TokenSet, error) {
	return (&clientapi.Client{BaseURL: baseURL, Options: publicCallOptions(hc)}).RefreshToken(ctx, refreshToken, attemptID)
}

func publicCall(ctx context.Context, baseURL, path string, body any, bearer string, out any, hc *http.Client) error {
	return clientapi.Call(ctx, baseURL, http.MethodPost, path, body, bearer, out, publicCallOptions(hc))
}

func publicCallOptions(hc *http.Client) clientapi.CallOptions {
	if hc == nil {
		hc = defaultHTTPClient()
	}
	options := clientapi.CallOptions{
		HTTPClient:      hc,
		Headers:         http.Header{"User-Agent": {"paperboat/" + buildinfo.Version}, "X-Paperboat-Client": {ClientID}, "X-Paperboat-Protocol": {buildinfo.ProtocolVersion}, capver.Header: {strconv.Itoa(capver.Version)}},
		DecodeError:     func(err error) error { return &ResponseDecodeError{Err: err} },
		StatusFailure:   errorreport.HTTPStatusFailure,
		AttemptObserved: errorreport.HTTPAttemptObserved,
		ObserveFailure: func(ctx context.Context, err error) error {
			errorreport.Current().ObserveFailure(ctx, "paperboat-cli", "control_request", "control_request", "control_request_failed", err)
			switch failure := err.(type) {
			case *APIError:
				failure.cause = errorreport.RecordedHTTPFailure(failure.cause)
			case *ResponseDecodeError:
				failure.Err = errorreport.RecordedHTTPFailure(failure.Err)
			case *clientapi.CallFailure:
				failure.Err = errorreport.RecordedHTTPFailure(failure.Err)
			}
			return err
		},
		ResponseError: func(resp *http.Response, env clientapi.Envelope, requestSupportReference string, cause error) error {
			if resp.StatusCode == http.StatusUpgradeRequired || env.Error.Code == "incompatible_client_version" {
				required, _ := env.Error.Details["required_protocol"].(string)
				versionErr := &ErrIncompatibleVersion{Required: safeRequiredProtocol(required), Message: apiErrorMessage("incompatible_client_version", resp.StatusCode)}
				return &clientapi.CallFailure{Message: versionErr.Error(), Err: errors.Join(versionErr, cause)}
			}
			return &APIError{Status: resp.StatusCode, Code: env.Error.Code, Message: apiErrorMessageFor(env.Error.Code, resp.StatusCode, env.Error.Details), ServerMessage: BoundedServerMessage(env.Error.Message), RequestID: responseRequestID(resp.Header), SupportReference: responseOrRequestSupportReference(resp.Header, env.Error.SupportReference, requestSupportReference), Details: env.Error.Details, RetryAfter: retryAfter(resp.Header), Needed: neededPath(resp.Request.URL.Path), cause: cause}
		},
	}
	return options
}

// DeviceLoginWait is how long the server may hold a sign-in poll while the approval is pending: it answers the
// approval at once. It stays below the sign-in client's 15 s timeout.
const DeviceLoginWait = 10 * time.Second

// DeviceLoginDelay is the wait before the next sign-in poll after one that took this long: none after a held poll
// longer than the server's interval, so an approval is never left waiting between two polls.
func DeviceLoginDelay(interval, took time.Duration) time.Duration {
	if took < DeviceLoginWait {
		return interval
	}
	return max(0, interval-took)
}

// WaitingForApprovalCode: the account is there, and an admin of the server has to let the person in first.
const WaitingForApprovalCode = "approval_pending"

func PollDeviceLogin(ctx context.Context, baseURL, deviceCode string, hc *http.Client) (out clientapi.TokenSet, err error) {
	err = retryBusy(ctx, func() error {
		return publicCall(ctx, baseURL, "/v1/auth/device/token", map[string]any{"client_id": ClientID, "device_code": deviceCode, "wait_seconds": int(DeviceLoginWait / time.Second)}, "", &out, hc)
	})
	return
}
func CancelDeviceLogin(ctx context.Context, baseURL, deviceCode string, hc *http.Client) error {
	return publicCall(ctx, baseURL, "/v1/auth/device/cancel", map[string]string{"client_id": ClientID, "device_code": deviceCode}, "", nil, hc)
}

// StartAPITokenSession exchanges an API token for a CLI session of its creator that carries the
// token (PLAN F18-06): the token is the request's bearer and is not stored by the caller.
func StartAPITokenSession(ctx context.Context, baseURL, apiToken, label, deviceType, osName, machineID string, hc *http.Client) (clientapi.TokenSet, error) {
	return (&clientapi.Client{BaseURL: baseURL, Options: publicCallOptions(hc)}).StartAPITokenSession(ctx, apiToken, label, deviceType, osName, machineID)
}

// PairingOwner asks, without a session, which account a pairing token enrols its machine into. The answer is the
// server's signed statement (auth.VerifiedPairingOwner checks it). enrolled asks about the machine a used token enrolled.
func PairingOwner(ctx context.Context, baseURL, token string, enrolled bool, hc *http.Client) (string, error) {
	var out struct {
		Signed string `json:"signed"`
	}
	err := clientapi.Call(ctx, baseURL, http.MethodPost, "/v1/machines/pairings/owner", map[string]any{"token": strings.TrimSpace(token), "enrolled": enrolled}, "", &out, publicCallOptions(hc))
	return out.Signed, err
}

// StartRecipeSession exchanges a recipe token for a CLI session limited to the recipe's machine (F26).
func StartRecipeSession(ctx context.Context, baseURL string, token recipe.Token, label, deviceType, osName string, hc *http.Client) (clientapi.RecipeSession, error) {
	return (&clientapi.Client{BaseURL: baseURL, Options: publicCallOptions(hc)}).StartRecipeSession(ctx, token, label, deviceType, osName)
}
