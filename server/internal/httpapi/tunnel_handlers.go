package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	sharedtunnel "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

const maxTunnelRequest = 1 << 20

// tunnelCreate is intentionally separate from the ordinary account handlers.
// The only source of HostID is a successful signed machine proof. No body or
// caller-supplied host header is inspected for ownership.
func tunnelCreate(service tunnelv1.API, identities machineRequestVerifier, addressLimiter *ratelimit.Limiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, ok := readTunnelRequestBody(w, r)
		if !ok {
			return
		}
		var document tunnelCreateDocument
		if !decodeTunnelJSON(body, &document) || !validPublisherWorkspaceField(body, document.Workspace) {
			writeTunnelError(w, r, fmt.Errorf("%w: invalid tunnel create document", tunnelv1.ErrInvalidInput))
			return
		}
		hash, err := tunnelapi.RequestHash(body)
		if err != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, err))
			return
		}
		idempotencyKey, err := tunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		var request tunnelapi.RequestContext
		if tunnelMachineHeadersPresent(r) {
			var valid bool
			request, valid = tunnelMachineRequestContext(w, r, body, idempotencyKey, identities)
			if !valid {
				return
			}
		} else {
			_, authenticated := principalFromContext(r.Context())
			if !authenticated {
				writeTunnelAPIError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.", "unchanged", false, "authenticate")
				return
			}
			writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_required", "Run `pb tunnel create` on the machine itself. Shared access lets you manage existing tunnels, not create new ones.", "unchanged", false, "run_on_authorized_host")
			return
		}
		bound, _, _, bindErr := BindWorkspaceSelector(r, document.Workspace, document.Workspace != nil || r.URL.Query().Has("workspace"))
		if bindErr != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, bindErr))
			return
		}
		if r, ok = inHostTeam(w, bound, request.Actor); !ok {
			return
		}
		input := document.request()
		if input.Subdomain != "" { // a refusal says that the name is taken, as an address change does
			if ok, wait := addressLimiter.Allow("tunnel-address:" + request.Actor.Authority()); !ok {
				writeRateLimited(w, r, wait)
				return
			}
		}
		input.MutationInput = tunnelv1.MutationInput{IdempotencyKey: idempotencyKey, RequestHash: hash}
		r = withSSONamed(r, request.Actor.Authority(), usermachines.SSOSubject{Machine: request.Actor.HostID})
		result, err := service.CreateTunnel(r.Context(), request, input)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		writeTunnelMutation(w, result, result.Replayed, true)
	}
}

// tunnelMachineHeadersPresent identifies the machine-auth path without
// attempting to authenticate it. The handler must receive requests carrying
// either machine header so malformed or incomplete proofs fail closed there,
// instead of being consumed as ordinary DeviceService bearer tokens.
func tunnelMachineHeadersPresent(r *http.Request) bool {
	return strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Identity")) != "" || strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Proof")) != ""
}

// tunnelMachineRequestContext verifies the canonical host request and derives
// every actor identity from the verified claims. It deliberately does not
// manufacture a browser principal or use a CLI client-session ID as HostID.
func tunnelMachineRequestContext(w http.ResponseWriter, r *http.Request, body []byte, idempotencyKey string, identities machineRequestVerifier) (tunnelapi.RequestContext, bool) {
	if identities == nil {
		writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_required", "Run `pb tunnel create` on the machine itself. Shared access lets you manage existing tunnels, not create new ones.", "unchanged", false, "run_on_authorized_host")
		return tunnelapi.RequestContext{}, false
	}
	bearer, bearerOK := bearerToken(r)
	if !bearerOK {
		writeTunnelAPIError(w, r, http.StatusUnauthorized, "unauthenticated", "A machine identity is required.", "unchanged", false, "run_on_authorized_host")
		return tunnelapi.RequestContext{}, false
	}
	identity := strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Identity"))
	if identity == "" || identity != bearer {
		writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The signed host identity could not be verified.", "unchanged", false, "run_on_authorized_host")
		return tunnelapi.RequestContext{}, false
	}
	proof, err := base64url.Decode(strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Proof")))
	if err != nil || len(proof) == 0 {
		writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The signed host identity could not be verified.", "unchanged", false, "run_on_authorized_host")
		return tunnelapi.RequestContext{}, false
	}
	claims, err := identities.VerifyMachineRequest(r.Context(), identity, proof, r.Method, r.URL.Path, body)
	if err != nil {
		writeTunnelMachineProofFailure(w, r, err)
		return tunnelapi.RequestContext{}, false
	}
	if claims.UserID == "" || claims.MachineID == "" || claims.InstallationGeneration <= 0 || claims.OperationID != idempotencyKey {
		logHTTPRejection(r, http.StatusUnauthorized, "machine_identity_invalid", nil)
		writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The signed host identity could not be verified.", "unchanged", false, "run_on_authorized_host")
		return tunnelapi.RequestContext{}, false
	}
	if principal, ok := principalFromContext(r.Context()); ok && principal.User.ID != "" && principal.User.ID != claims.UserID {
		writeTunnelAPIError(w, r, http.StatusForbidden, "forbidden", "You are not allowed to access this tunnel.", "unchanged", false, "authenticate_with_required_scope")
		return tunnelapi.RequestContext{}, false
	}
	actor := tunnelapi.Actor{
		AccountID: claims.UserID, ActorID: claims.UserID, MachineID: claims.MachineID, HostID: claims.MachineID,
		Role: "user", Scopes: []string{"tunnels:write"},
	}
	if claims.OwnerTeamID != "" { // a team's machine acts for its team, never for whoever added it
		actor.HostTeamID, actor.ActorID = claims.OwnerTeamID, claims.MachineID
		if asked, ok := r.Context().Value(askedByKey{}).(mint.CredentialClaims); ok {
			if asked.MachineID != claims.MachineID || asked.IdempotencyKey != idempotencyKey || !askedForBody(asked, body) {
				writeAskedByInvalid(w, r)
				return tunnelapi.RequestContext{}, false
			}
			actor.ActorID = asked.AccountID
		}
	}
	return tunnelapi.RequestContext{
		Actor:     actor,
		RequestID: requestIDFromContext(r.Context()), CorrelationID: serverdiagnostics.CorrelationID(r.Context()),
	}, true
}

// askedByKey holds the verified claims of the credential a person's request reached the machine with.
type askedByKey struct{}

// askedByPerson verifies the credential in sharedtunnel.AskedByHeader: the control plane asked the machine in that person's name
// (tunneldispatch), so on a team's machine the tunnel is made with their rights.
func askedByPerson(signer *mint.Provider, issuer string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token := r.Header.Get(sharedtunnel.AskedByHeader); token != "" {
			if signer == nil {
				writeAskedByInvalid(w, r)
				return
			}
			claims, err := signer.VerifyCredential(token, issuer, "tunnel_create", time.Now().UTC())
			if err != nil || claims.AccountID == "" {
				writeAskedByInvalid(w, r)
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), askedByKey{}, claims))
		}
		next.ServeHTTP(w, r)
	})
}

// askedForBody reports whether a machine's create request is the one the person asked for: the fields the control plane passed
// on, not others that the machine put in their name.
func askedForBody(asked mint.CredentialClaims, body []byte) bool {
	var document tunnelCreateDocument
	if !decodeTunnelJSON(body, &document) {
		return false
	}
	passed, err := document.passedOn()
	digest := sha256.Sum256(passed)
	return err == nil && hex.EncodeToString(digest[:]) == asked.RequestHash
}

func writeAskedByInvalid(w http.ResponseWriter, r *http.Request) {
	writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The request this machine was asked with could not be verified. Try again.", "unchanged", false, "retry")
}

// inHostTeam selects the team that owns the machine when its request names no workspace: a team's machine makes tunnels in no
// other, and a request that names another one is refused with the way to make it.
func inHostTeam(w http.ResponseWriter, r *http.Request, actor tunnelapi.Actor) (*http.Request, bool) {
	if actor.HostTeamID == "" {
		return r, true
	}
	if scope, selected := workspace.FromContext(r.Context()); selected {
		if scope.TeamID != actor.HostTeamID {
			writeTunnelAPIError(w, r, http.StatusForbidden, "machine_team_owned", "This machine belongs to team "+actor.HostTeamID+", so its tunnels are that team's. Run the command again with --workspace "+actor.HostTeamID+".", "unchanged", false, "select_machine_team")
			return r, false
		}
		return r, true
	}
	return r.WithContext(workspace.WithContext(r.Context(), workspace.Scope{ID: actor.HostTeamID, TeamID: actor.HostTeamID})), true
}

func tunnelGet(service tunnelv1.API) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := tunnelRequestFromHTTP(w, r)
		if !ok {
			return
		}
		value, err := service.GetTunnel(r.Context(), request, tunnelIDFromPath(r))
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		w.Header().Set("ETag", value.ETag)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: value})
	}
}

// tunnelMakeLasting takes the time limit off a temporary tunnel (tunnelv1 MakeLasting). It is checked under its lock, so
// the request needs no If-Match.
func tunnelMakeLasting(service tunnelv1.API) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, ok := readTunnelRequestBody(w, r)
		if !ok {
			return
		}
		var document struct {
			Name string `json:"name,omitempty"`
		}
		if !decodeTunnelJSON(body, &document) {
			writeTunnelError(w, r, fmt.Errorf("%w: invalid make-permanent document", tunnelv1.ErrInvalidInput))
			return
		}
		key, err := tunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		request, ok := tunnelRequestFromHTTP(w, r)
		if !ok {
			return
		}
		hash := sha256.Sum256([]byte(tunnelIDFromPath(r) + "\n" + document.Name))
		result, err := service.MakeLasting(r.Context(), request, tunnelIDFromPath(r), document.Name, tunnelv1.MutationInput{IdempotencyKey: key, RequestHash: hash})
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		writeTunnelMutation(w, result, result.Replayed, true)
	}
}

// tunnelPatch applies one tunnel patch. An address change (subdomain) also takes a token from addressLimiter,
// keyed by the account, so a client cannot churn or scan the public names; a nil limiter allows everything.
func tunnelPatch(service tunnelv1.API, identities machineRequestVerifier, addressLimiter *ratelimit.Limiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, ok := readTunnelRequestBody(w, r)
		if !ok {
			return
		}
		var document tunnelPatchDocument
		if !decodeTunnelJSON(body, &document) {
			writeTunnelError(w, r, fmt.Errorf("%w: invalid tunnel patch document", tunnelv1.ErrInvalidInput))
			return
		}
		hash, err := tunnelapi.RequestHash(body)
		if err != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, err))
			return
		}
		idempotencyKey, err := tunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		generation, err := tunnelapi.ParseIfMatch(r.Header, "tunnel", tunnelIDFromPath(r))
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		patch, err := document.request()
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		request, ok := tunnelMutationRequest(w, r, body, idempotencyKey, identities)
		if !ok {
			return
		}
		if patch.Subdomain != nil {
			if ok, wait := addressLimiter.Allow("tunnel-address:" + request.Actor.Authority()); !ok {
				writeRateLimited(w, r, wait)
				return
			}
		}
		patch.MutationInput = tunnelv1.MutationInput{ExpectedGeneration: generation, IdempotencyKey: idempotencyKey, RequestHash: hash}
		result, err := service.PatchTunnel(r.Context(), request, tunnelIDFromPath(r), patch)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		writeTunnelMutation(w, result, result.Replayed, false)
	}
}

// tunnelSubdomainAvailability tells the owner whether the tunnel in the path, or a new one without, could take ?subdomain=
// as its address; a per-account limiter (the address changes' rates) bounds it, since it answers which public names are
// taken.
func tunnelSubdomainAvailability(service tunnelv1.API, addressLimiter *ratelimit.Limiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := tunnelRequestFromHTTP(w, r)
		if !ok {
			return
		}
		// Its own bucket per account: typing ahead in the console must not use up the budget of the change itself.
		if ok, wait := addressLimiter.Allow("tunnel-address-check:" + request.Actor.AccountID); !ok {
			writeRateLimited(w, r, wait)
			return
		}
		query := r.URL.Query()
		value, err := service.CheckSubdomain(r.Context(), request, tunnelIDFromPath(r), query.Get("subdomain"), query.Get("protocol"))
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: value})
	}
}

func tunnelPause(service tunnelv1.API, identities machineRequestVerifier) http.HandlerFunc {
	return tunnelStateMutationHandler(identities, service.PauseTunnel)
}

func tunnelResume(service tunnelv1.API, identities machineRequestVerifier) http.HandlerFunc {
	return tunnelStateMutationHandler(identities, service.ResumeTunnel)
}

func tunnelDelete(service tunnelv1.API, identities machineRequestVerifier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		remove := service.DeleteTunnel
		if r.Header.Get(sharedtunnel.EndLeaseHeader) != "" { // only its lease was to end, and it has none; said to who proved to be the machine
			remove = func(context.Context, tunnelapi.RequestContext, string, tunnelv1.MutationInput) (tunnelv1.MutationResult, error) {
				return tunnelv1.MutationResult{}, tunnellease.ErrPermanent
			}
		}
		tunnelStateMutationHandler(identities, remove)(w, r)
	}
}

// tunnelMutationRequest takes the host actor from a verified machine proof when the request carries one (the
// service then allows only tunnels that host created), else the authenticated account principal.
func tunnelMutationRequest(w http.ResponseWriter, r *http.Request, body []byte, idempotencyKey string, identities machineRequestVerifier) (tunnelapi.RequestContext, bool) {
	if tunnelMachineHeadersPresent(r) {
		return tunnelMachineRequestContext(w, r, body, idempotencyKey, identities)
	}
	return tunnelRequestFromHTTP(w, r)
}

type tunnelStateMutationFunc func(context.Context, tunnelapi.RequestContext, string, tunnelv1.MutationInput) (tunnelv1.MutationResult, error)

func tunnelStateMutationHandler(identities machineRequestVerifier, mutate tunnelStateMutationFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, ok := readTunnelRequestBody(w, r)
		if !ok {
			return
		}
		signed := body // the machine proof covers the bytes sent, before the empty-body default
		if len(bytes.TrimSpace(body)) == 0 {
			body = []byte("{}")
		}
		if !isEmptyTunnelMutation(body) {
			writeTunnelError(w, r, fmt.Errorf("%w: state mutation body must be an empty JSON object", tunnelv1.ErrInvalidInput))
			return
		}
		hash, err := tunnelapi.RequestHash(body)
		if err != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, err))
			return
		}
		idempotencyKey, err := tunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		generation, err := tunnelapi.ParseIfMatch(r.Header, "tunnel", tunnelIDFromPath(r))
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		request, ok := tunnelMutationRequest(w, r, signed, idempotencyKey, identities)
		if !ok {
			return
		}
		result, err := mutate(r.Context(), request, tunnelIDFromPath(r), tunnelv1.MutationInput{
			ExpectedGeneration: generation, IdempotencyKey: idempotencyKey, RequestHash: hash,
		})
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		writeTunnelMutation(w, result, result.Replayed, false)
	}
}

func tunnelStatus(service tunnelv1.API) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := tunnelRequestFromHTTP(w, r)
		if !ok {
			return
		}
		status, err := service.Status(r.Context(), request, tunnelIDFromPath(r))
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: status})
	}
}

type tunnelCreateDocument struct {
	Workspace  *string               `json:"workspace,omitempty"`
	Name       string                `json:"name"`
	Subdomain  string                `json:"subdomain,omitempty"`
	AccessMode string                `json:"access_mode"`
	Origin     tunnelOriginDocument  `json:"origin"`
	UDPOrigin  *tunnelOriginDocument `json:"udp_origin,omitempty"`
	ExpiresAt  *time.Time            `json:"expires_at"`
	Region     string                `json:"region,omitempty"`
	// Service is the published service it opens; the origins then have no address.
	Service *tunnelServiceDocument `json:"service,omitempty"`
}

type tunnelServiceDocument struct {
	ID   string `json:"id"`
	Port int    `json:"port"`
	// Name is what a read of a route says; a request that sends it back is not refused for it.
	Name string `json:"name,omitempty"`
}

// passedOn is the create document as the control plane sends it to a machine: written anew, with the fields this server knows.
func (d tunnelCreateDocument) passedOn() ([]byte, error) {
	if d.Service != nil {
		d.Service = &tunnelServiceDocument{ID: d.Service.ID, Port: d.Service.Port}
	}
	return json.Marshal(d)
}

func (d tunnelCreateDocument) request() tunnelv1.CreateTunnelRequest {
	input := tunnelv1.CreateTunnelRequest{Name: d.Name, Subdomain: d.Subdomain, AccessMode: d.AccessMode, ExpiresAt: d.ExpiresAt, Region: d.Region, Origin: d.Origin.request()}
	if d.UDPOrigin != nil {
		udp := d.UDPOrigin.request()
		input.UDPOrigin = &udp
	}
	if d.Service != nil {
		input.Service = &tunnelv1.ServiceTarget{ID: d.Service.ID, Port: d.Service.Port}
	}
	return input
}

func (d tunnelOriginDocument) request() tunnelv1.OriginRequest {
	return tunnelv1.OriginRequest{Scheme: d.Scheme, Address: d.Address, PreserveHost: d.PreserveHost, HostOverride: d.HostOverride, AcknowledgeAbuseRisk: d.Acknowledge, TLSPin: d.TLSPin}
}

type tunnelOriginDocument struct {
	Scheme       string  `json:"scheme"`
	Address      string  `json:"address"`
	PreserveHost *bool   `json:"preserve_host"`
	HostOverride *string `json:"host_override"`
	Acknowledge  bool    `json:"acknowledge_abuse_risk"`
	TLSPin       string  `json:"tls_pin,omitempty"`
}

type tunnelPatchDocument struct {
	Name       *string         `json:"name"`
	Subdomain  *string         `json:"subdomain"`
	AccessMode *string         `json:"access_mode"`
	ExpiresAt  json.RawMessage `json:"expires_at"`
	raw        map[string]json.RawMessage
}

func (d *tunnelPatchDocument) UnmarshalJSON(data []byte) error {
	type alias tunnelPatchDocument
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return errors.New("patch body must be a JSON object")
	}
	for key := range fields {
		switch key {
		case "name", "access_mode", "subdomain", "expires_at":
		default:
			return errors.New("unknown tunnel patch field")
		}
	}
	*d = tunnelPatchDocument(decoded)
	d.raw = fields
	return nil
}

func (d tunnelPatchDocument) request() (tunnelv1.PatchTunnelRequest, error) {
	var expiresAt *time.Time
	expirySet := false
	if raw, ok := d.raw["expires_at"]; ok {
		expirySet = true
		if string(bytes.TrimSpace(raw)) != "null" {
			var parsed time.Time
			if err := json.Unmarshal(raw, &parsed); err != nil {
				return tunnelv1.PatchTunnelRequest{}, fmt.Errorf("%w: expires_at must be RFC3339 or null", tunnelv1.ErrInvalidInput)
			}
			expiresAt = &parsed
		}
	}
	if raw, ok := d.raw["name"]; ok && string(bytes.TrimSpace(raw)) == "null" {
		return tunnelv1.PatchTunnelRequest{}, fmt.Errorf("%w: name cannot be null", tunnelv1.ErrInvalidInput)
	}
	if raw, ok := d.raw["access_mode"]; ok && string(bytes.TrimSpace(raw)) == "null" {
		return tunnelv1.PatchTunnelRequest{}, fmt.Errorf("%w: access_mode cannot be null", tunnelv1.ErrInvalidInput)
	}
	if raw, ok := d.raw["subdomain"]; ok && string(bytes.TrimSpace(raw)) == "null" {
		return tunnelv1.PatchTunnelRequest{}, fmt.Errorf("%w: subdomain cannot be null", tunnelv1.ErrInvalidInput)
	}
	return tunnelv1.PatchTunnelRequest{Name: d.Name, AccessMode: d.AccessMode, Subdomain: d.Subdomain, ExpiresAt: expiresAt, ExpirySet: expirySet}, nil
}

func tunnelRequestFromHTTP(w http.ResponseWriter, r *http.Request) (tunnelapi.RequestContext, bool) {
	principal, ok := principalFromContext(r.Context())
	if !ok {
		writeTunnelAPIError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.", "unchanged", false, "authenticate")
		return tunnelapi.RequestContext{}, false
	}
	return tunnelRequestContext(principal, r), true
}

func tunnelRequestContext(principal principal, r *http.Request) tunnelapi.RequestContext {
	actor := tunnelapi.Actor{AccountID: principal.User.ID, ActorID: principal.User.ID, Role: string(principal.User.Role)}
	if principal.Client != nil {
		actor.MachineID = principal.Client.SessionID
		actor.Scopes = append([]string(nil), principal.Client.Scopes...)
	}
	return tunnelapi.RequestContext{
		Actor: actor, RequestID: serverdiagnostics.RequestID(r.Context()), CorrelationID: serverdiagnostics.CorrelationID(r.Context()),
	}
}

func readTunnelRequestBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxTunnelRequest+1))
	if err != nil || len(body) > maxTunnelRequest {
		writeTunnelAPIError(w, r, http.StatusBadRequest, "invalid_request", "Tunnel request is invalid.", "unchanged", false, "fix_request")
		return nil, false
	}
	return body, true
}

func decodeTunnelJSON(body []byte, target any) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(target); err != nil {
		return false
	}
	return decoder.Decode(&struct{}{}) == io.EOF
}

func isEmptyTunnelMutation(body []byte) bool {
	var fields map[string]json.RawMessage
	if !decodeTunnelJSON(body, &fields) || fields == nil {
		return false
	}
	return len(fields) == 0
}

func tunnelIDFromPath(r *http.Request) string {
	if value := strings.TrimSpace(r.PathValue("tunnel_id")); value != "" {
		return value
	}
	return strings.TrimSpace(r.PathValue("tunnelId"))
}

func writeTunnelMutation(w http.ResponseWriter, result tunnelv1.MutationResult, replayed, create bool) {
	w.Header().Set("ETag", result.Tunnel.ETag)
	w.Header().Set("Cache-Control", "no-store")
	status := http.StatusOK
	if result.Operation.State == "running" {
		status = http.StatusAccepted
	} else if create && !replayed {
		status = http.StatusCreated
	}
	// The wire data is always one canonical v1 resource. Replay and changed
	// booleans are service-internal decisions and are intentionally not exposed
	// as an undocumented mutation envelope.
	if result.Operation.State == "running" {
		writeJSON(w, status, SuccessResponse{Data: result.Operation})
		return
	}
	writeJSON(w, status, SuccessResponse{Data: result.Tunnel})
}

// hostTeamOwned is the machine-belongs-to-a-team refusal of a tunnel create, or nil.
func hostTeamOwned(err error) *tunnelv1.HostTeamOwnedError {
	var owned *tunnelv1.HostTeamOwnedError
	if errors.As(err, &owned) {
		return owned
	}
	return nil
}

// hostTeamOwnedMessage says who can allow tunnels on a machine a team owns.
func hostTeamOwnedMessage(team string) string {
	return "This machine belongs to team " + team + ", and the team's policy doesn't allow this tunnel on it. Ask a team owner or admin to allow tunnels there in the policy."
}

func writeTunnelError(w http.ResponseWriter, r *http.Request, err error) {
	if expectedHTTPErrorOnly(err, workspace.ErrForbidden, workspace.ErrSSORequired) || expectedHTTPErrorOnly(err, workspace.ErrInvalid) {
		writeWorkspaceError(w, r, err)
		return
	}
	if writeTunnelLimitReached(w, r, err) {
		return
	}
	if expectedHTTPErrorOnly(err, tunnelv1.ErrDomainConflict, tunnelv1.ErrDomainQuarantined, workspacedomain.ErrNotCovered, workspacedomain.ErrNotVerified) {
		writeTunnelResourceError(w, r, err) // a custom hostname
		return
	}
	switch {
	case expectedHTTPErrorOnly(err, tunnelstore.ErrTeamSubscriptionRequired):
		writeTunnelAPIError(w, r, http.StatusForbidden, "team_subscription_required", "This team needs an active Team plan to create tunnels. Ask the owner or a billing admin to update Billing, or switch to Personal.", "unchanged", false, "manage_team_billing", err)
	case expectedHTTPErrorOnly(err, tunnelstore.ErrSelfhostLeaseDomainRequired):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "tunnel_domain_required", "Self-hosted workspaces require a customer-owned tunnel domain. Configure a custom tunnel domain, or stop active publications and switch the workspace to managed edges.", "unchanged", false, "configure_tunnel_domain_or_pool", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrMachinePublicationDenied):
		writeTunnelAPIError(w, r, http.StatusForbidden, "publication_not_granted", publicationNotGranted, "unchanged", false, "ask_owner", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrTeamAccessWithoutTeam):
		writeTunnelAPIError(w, r, http.StatusConflict, "tunnel_without_team", "This tunnel is in no team, so there is no team to open it to. Make it in a team's workspace, or let people in by email.", "unchanged", false, "choose_people", err)
	case expectedHTTPErrorOnly(err, tunnellease.ErrPermanent):
		writeTunnelAPIError(w, r, http.StatusConflict, "tunnel_permanent", "The tunnel was made permanent: it stays open without this command.", "unchanged", false, "none", err)
	case expectedHTTPErrorOnly(err, tunnelapi.ErrIfMatchRequired):
		writeTunnelAPIError(w, r, http.StatusPreconditionRequired, "if_match_required", "If-Match is required for this tunnel mutation.", "unchanged", false, "fetch_current_tunnel", err)
	case expectedHTTPErrorOnly(err, tunnelapi.ErrInvalidETag):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "invalid_etag", "This tunnel changed before your save. Reload the page and try again.", "unchanged", false, "fetch_current_tunnel", err)
	case expectedHTTPErrorOnly(err, tunnelapi.ErrInvalidCursor):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "invalid_cursor", "The tunnel cursor is invalid.", "unchanged", false, "restart_pagination", err)
	case expectedHTTPErrorOnly(err, tunnelapi.ErrIdempotencyRequired):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "idempotency_required", "Idempotency-Key is required.", "unchanged", false, "retry_with_idempotency_key", err)
	case expectedHTTPErrorOnly(err, tunnelapi.ErrInvalidIdempotency):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "invalid_idempotency_key", "Idempotency-Key is invalid.", "unchanged", false, "send_valid_idempotency_key", err)
	case hostTeamOwned(err) != nil:
		writeTunnelAPIError(w, r, http.StatusForbidden, "machine_team_owned", hostTeamOwnedMessage(hostTeamOwned(err).Team), "unchanged", false, "grant_machine_tunnel_access", err)
	case expectedHTTPErrorOnly(err, tunnelstore.ErrOwnerOffline):
		writeTunnelAPIError(w, r, http.StatusConflict, "machine_offline", "The machine is offline. Start Paperboat on it, then try again.", "unchanged", true, "refresh_and_retry", err)
	case expectedHTTPErrorOnly(err, tunnelapi.ErrHostActorRequired, tunnelapi.ErrForbidden, tunnelv1.ErrHostNotFound, tunnellease.ErrOwnerDenied, tunnelstore.ErrOwnerNotFound):
		writeTunnelAPIError(w, r, http.StatusForbidden, "forbidden", "You are not allowed to perform this tunnel operation.", "unchanged", false, "authenticate_with_required_host", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrNotFound):
		writeTunnelAPIError(w, r, http.StatusNotFound, "tunnel_not_found", "The tunnel was not found.", "unchanged", false, "refresh", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrGenerationConflict):
		writeTunnelAPIError(w, r, http.StatusPreconditionFailed, "generation_conflict", "The tunnel changed before this update was applied.", "unchanged", false, "fetch_current_tunnel", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrIdempotencyConflict):
		writeTunnelAPIError(w, r, http.StatusConflict, "idempotency_conflict", "The idempotency key was already used for different tunnel input.", "unchanged", false, "retry_with_new_idempotency_key", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrHostnameModeConflict):
		writeTunnelAPIError(w, r, http.StatusConflict, "tunnel_conflict", "This hostname already uses TLS pass-through on port 443. Remove that tunnel or choose another hostname.", "unchanged", false, "choose_different_hostname", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrConflict):
		writeTunnelAPIError(w, r, http.StatusConflict, "tunnel_conflict", "The tunnel could not be changed because it conflicts with current state.", "unchanged", false, "refresh_and_retry", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrTemporary):
		writeTemporaryTunnel(w, r, err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrEnded, tunnelv1.ErrTemporaryEnded, tunnelstore.ErrTunnelLeaseExpired, tunnelstore.ErrTunnelLeaseDeadlineExceeded):
		writeTunnelAPIError(w, r, http.StatusConflict, "tunnel_ended", "This tunnel has ended. Create a new one instead.", "unchanged", false, "create_new_tunnel", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrLastingOwnerOnly):
		writeTunnelAPIError(w, r, http.StatusForbidden, "tunnel_owner_required", "Only the person who shared this tunnel can make it permanent.", "unchanged", false, "ask_tunnel_owner", err)
	case errors.Is(err, tunnelv1.ErrCannotLast):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "tunnel_not_permanent", "This one cannot be made permanent: a shared file or folder always ends, and a TCP tunnel has no list of people.", "unchanged", false, "create_new_tunnel", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrNameConflict):
		writeTunnelAPIError(w, r, http.StatusConflict, "tunnel_name_conflict", "A tunnel with this name already exists in the account.", "unchanged", false, "choose_another_name", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrTerminalState):
		writeTunnelAPIError(w, r, http.StatusConflict, "tunnel_deleted", "The tunnel is deleted and cannot be changed.", "unchanged", false, "create_new_tunnel", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrOperationInProgress):
		writeTunnelAPIError(w, r, http.StatusConflict, "operation_in_progress", "An earlier tunnel operation is still in progress.", "uncertain", true, "inspect_operation", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrSubdomainInvalid):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "invalid_subdomain", subdomainRule(err), "unchanged", false, "choose_another_subdomain", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrSubdomainReserved):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "subdomain_reserved", "This name is reserved. Choose another.", "unchanged", false, "choose_another_subdomain", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrSubdomainTaken):
		writeTunnelAPIError(w, r, http.StatusConflict, "subdomain_taken", "This name is already taken. Choose another.", "unchanged", false, "choose_another_subdomain", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrAddressUnavailable):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "address_not_available", tunnelv1.FixedAddressMessage, "unchanged", false, "use_custom_domain", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrAddressChangePending):
		writeTunnelAPIError(w, r, http.StatusConflict, "address_change_pending", "This tunnel is already moving to a new address. Wait for it to finish, then try again.", "unchanged", false, "retry_later", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrAddressBlocked):
		writeTunnelAPIError(w, r, http.StatusForbidden, "address_blocked", "This tunnel’s address is disabled and can’t be changed. If you think this is a mistake, contact support.", "unchanged", false, "contact_support", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrAbusedService):
		writeTunnelAPIError(w, r, http.StatusConflict, "confirm_abused_service", err.Error(), "unchanged", false, "send_origin_acknowledge_abuse_risk", err)
	case expectedHTTPErrorOnly(err, tunnelstore.ErrMachineTeamLimit):
		writeTunnelAPIError(w, r, http.StatusConflict, "machine_team_limit", err.Error(), "unchanged", false, "delete_or_pause_tunnels", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrTargetBlocked, tunnelv1.ErrTargetPB, tunnelv1.ErrTargetElsewhere):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "target_refused", err.Error(), "unchanged", false, "fix_request", err)
	case expectedHTTPErrorOnly(err, tunnelstore.ErrServiceUnavailable):
		writeTunnelAPIError(w, r, http.StatusConflict, "service_not_published", err.Error(), "unchanged", false, "fix_request", err)
	case expectedHTTPErrorOnly(err, tunnelstore.ErrServiceTCPOnly):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "target_refused", err.Error(), "unchanged", false, "fix_request", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrOwnDomainRequired):
		writeTunnelAPIError(w, r, http.StatusConflict, "tunnel_domain_required", err.Error(), "unchanged", false, "configure_tunnel_domain_or_pool", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrRegionChoice):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "region_not_available", err.Error(), "unchanged", false, "choose_another_region", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrInvalidInput):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "invalid_request", "Tunnel request is invalid.", "unchanged", false, "fix_request", err)
	default:
		writeTunnelAPIError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", "uncertain", true, "retry", err)
	}
}

// publicationNotGranted answers somebody who may not open a tunnel to more people.
const publicationNotGranted = "You can't open this tunnel to more people: it is on somebody else's machine, or a policy rule doesn't allow it there. Choose private access (a new tunnel can also use team access), or ask its owner or a team admin."

// writeTemporaryTunnel refuses what a temporary tunnel does not take: its settings and its one route are its command's.
func writeTemporaryTunnel(w http.ResponseWriter, r *http.Request, err error) {
	writeTunnelAPIError(w, r, http.StatusConflict, "tunnel_temporary", "This tunnel is temporary, so its settings and route cannot be changed. Make it permanent first.", "unchanged", false, "make_permanent", err)
}

// subdomainRule is the validation message after "subdomain is invalid: ".
func subdomainRule(err error) string {
	_, rule, ok := strings.Cut(err.Error(), tunnelv1.ErrSubdomainInvalid.Error()+": ")
	if !ok || rule == "" {
		return "This name is not valid. Choose another."
	}
	return strings.ToUpper(rule[:1]) + rule[1:] + "."
}
