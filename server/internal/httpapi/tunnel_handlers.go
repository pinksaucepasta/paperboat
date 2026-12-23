package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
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
		hash, err := previewtunnelapi.RequestHash(body)
		if err != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, err))
			return
		}
		idempotencyKey, err := previewtunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		var request previewtunnelapi.RequestContext
		if tunnelMachineHeadersPresent(r) {
			var valid bool
			request, valid = tunnelMachineRequestContext(w, r, body, idempotencyKey, identities)
			if !valid {
				return
			}
		} else {
			_, authenticated := principalFromContext(r.Context())
			if !authenticated {
				writePreviewTunnelError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.", "unchanged", false, "authenticate")
				return
			}
			writePreviewTunnelError(w, r, http.StatusUnauthorized, "machine_identity_required", "Create tunnels on the enrolled target with its local Paperboat runtime. Shared machine grants allow existing private/team tunnel management, not remote creation.", "unchanged", false, "run_on_authorized_host")
			return
		}
		bound, _, _, bindErr := BindWorkspaceSelector(r, document.Workspace, document.Workspace != nil || r.URL.Query().Has("workspace"))
		if bindErr != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, bindErr))
			return
		}
		r = bound
		input := document.request()
		if input.Subdomain != "" { // a refusal says that the name is taken, as an address change does
			if ok, wait := addressLimiter.Allow("tunnel-address:" + request.Actor.AccountID); !ok {
				writeRateLimited(w, r, wait)
				return
			}
		}
		input.MutationInput = tunnelv1.MutationInput{IdempotencyKey: idempotencyKey, RequestHash: hash}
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
func tunnelMachineRequestContext(w http.ResponseWriter, r *http.Request, body []byte, idempotencyKey string, identities machineRequestVerifier) (previewtunnelapi.RequestContext, bool) {
	if identities == nil {
		writePreviewTunnelError(w, r, http.StatusUnauthorized, "machine_identity_required", "Create tunnels on the enrolled target with its local Paperboat runtime. Shared machine grants allow existing private/team tunnel management, not remote creation.", "unchanged", false, "run_on_authorized_host")
		return previewtunnelapi.RequestContext{}, false
	}
	bearer, bearerOK := bearerToken(r)
	if !bearerOK {
		writePreviewTunnelError(w, r, http.StatusUnauthorized, "unauthenticated", "A machine identity is required.", "unchanged", false, "run_on_authorized_host")
		return previewtunnelapi.RequestContext{}, false
	}
	identity := strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Identity"))
	if identity == "" || identity != bearer {
		writePreviewTunnelError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The signed host identity could not be verified.", "unchanged", false, "run_on_authorized_host")
		return previewtunnelapi.RequestContext{}, false
	}
	proof, err := base64url.Decode(strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Proof")))
	if err != nil || len(proof) == 0 {
		writePreviewTunnelError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The signed host identity could not be verified.", "unchanged", false, "run_on_authorized_host")
		return previewtunnelapi.RequestContext{}, false
	}
	claims, err := identities.VerifyMachineRequest(r.Context(), identity, proof, r.Method, r.URL.Path, body)
	if err != nil {
		writePreviewMachineProofFailure(w, r, err)
		return previewtunnelapi.RequestContext{}, false
	}
	if claims.UserID == "" || claims.MachineID == "" || claims.InstallationGeneration <= 0 || claims.OperationID != idempotencyKey {
		logHTTPRejection(r, http.StatusUnauthorized, "machine_identity_invalid", nil)
		writePreviewTunnelError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The signed host identity could not be verified.", "unchanged", false, "run_on_authorized_host")
		return previewtunnelapi.RequestContext{}, false
	}
	if principal, ok := principalFromContext(r.Context()); ok && principal.User.ID != "" && principal.User.ID != claims.UserID {
		writePreviewTunnelError(w, r, http.StatusForbidden, "forbidden", "You are not allowed to access this tunnel.", "unchanged", false, "authenticate_with_required_scope")
		return previewtunnelapi.RequestContext{}, false
	}
	return previewtunnelapi.RequestContext{
		Actor: previewtunnelapi.Actor{
			AccountID: claims.UserID, ActorID: claims.UserID, MachineID: claims.MachineID, HostID: claims.MachineID,
			Role: "user", Scopes: []string{"tunnels:write"},
		},
		RequestID: requestIDFromContext(r.Context()), CorrelationID: serverdiagnostics.CorrelationID(r.Context()),
	}, true
}

func tunnelList(service tunnelv1.API) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := tunnelRequestFromHTTP(w, r)
		if !ok {
			return
		}
		filters, valid := readCursorInventoryQuery(w, r, []string{tunnelv1.DesiredActive, tunnelv1.DesiredPaused, tunnelv1.DesiredDeleted}, "machine_id")
		if !valid {
			return
		}
		machineID, valid := readMachineIDFilter(w, r)
		if !valid {
			return
		}
		if r.URL.Query().Has("offset") {
			writeError(w, r, 400, "invalid_inventory_query", "Use cursor for this collection.")
			return
		}
		r = r.WithContext(workspace.WithInventoryFilters(r.Context(), workspace.InventoryFilters{Q: filters.Q, State: filters.State, Owner: filters.Owner, MachineID: machineID}))
		limit, err := previewtunnelapi.PageLimit(r.URL.Query().Get("limit"))
		if err != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, err))
			return
		}
		page, err := service.ListTunnels(r.Context(), request, r.URL.Query().Get("cursor"), limit)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: page})
	}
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
		key, err := previewtunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		request, ok := tunnelRequestFromHTTP(w, r)
		if !ok {
			return
		}
		hash := sha256.Sum256([]byte(r.PathValue("preview_id") + "\n" + document.Name))
		result, err := service.MakeLasting(r.Context(), request, r.PathValue("preview_id"), document.Name, tunnelv1.MutationInput{IdempotencyKey: key, RequestHash: hash})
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
		hash, err := previewtunnelapi.RequestHash(body)
		if err != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, err))
			return
		}
		idempotencyKey, err := previewtunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		generation, err := previewtunnelapi.ParseIfMatch(r.Header, "tunnel", tunnelIDFromPath(r))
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
			if ok, wait := addressLimiter.Allow("tunnel-address:" + request.Actor.AccountID); !ok {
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
	return tunnelStateMutationHandler(identities, service.DeleteTunnel)
}

// tunnelMutationRequest takes the host actor from a verified machine proof when the request carries one (the
// service then allows only tunnels that host created), else the authenticated account principal.
func tunnelMutationRequest(w http.ResponseWriter, r *http.Request, body []byte, idempotencyKey string, identities machineRequestVerifier) (previewtunnelapi.RequestContext, bool) {
	if tunnelMachineHeadersPresent(r) {
		return tunnelMachineRequestContext(w, r, body, idempotencyKey, identities)
	}
	return tunnelRequestFromHTTP(w, r)
}

type tunnelStateMutationFunc func(context.Context, previewtunnelapi.RequestContext, string, tunnelv1.MutationInput) (tunnelv1.MutationResult, error)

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
		hash, err := previewtunnelapi.RequestHash(body)
		if err != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, err))
			return
		}
		idempotencyKey, err := previewtunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		generation, err := previewtunnelapi.ParseIfMatch(r.Header, "tunnel", tunnelIDFromPath(r))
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
	OwnDomain  bool                  `json:"own_domain,omitempty"`
}

func (d tunnelCreateDocument) request() tunnelv1.CreateTunnelRequest {
	input := tunnelv1.CreateTunnelRequest{Name: d.Name, Subdomain: d.Subdomain, AccessMode: d.AccessMode, ExpiresAt: d.ExpiresAt, Region: d.Region, OwnDomain: d.OwnDomain, Origin: d.Origin.request()}
	if d.UDPOrigin != nil {
		udp := d.UDPOrigin.request()
		input.UDPOrigin = &udp
	}
	return input
}

func (d tunnelOriginDocument) request() tunnelv1.OriginRequest {
	return tunnelv1.OriginRequest{Scheme: d.Scheme, Address: d.Address, PreserveHost: d.PreserveHost, HostOverride: d.HostOverride, AcknowledgeAbuseRisk: d.Acknowledge}
}

type tunnelOriginDocument struct {
	Scheme       string  `json:"scheme"`
	Address      string  `json:"address"`
	PreserveHost *bool   `json:"preserve_host"`
	HostOverride *string `json:"host_override"`
	Acknowledge  bool    `json:"acknowledge_abuse_risk"`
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

func tunnelRequestFromHTTP(w http.ResponseWriter, r *http.Request) (previewtunnelapi.RequestContext, bool) {
	principal, ok := principalFromContext(r.Context())
	if !ok {
		writePreviewTunnelError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.", "unchanged", false, "authenticate")
		return previewtunnelapi.RequestContext{}, false
	}
	return tunnelRequestContext(principal, r), true
}

func tunnelRequestContext(principal principal, r *http.Request) previewtunnelapi.RequestContext {
	actor := previewtunnelapi.Actor{AccountID: principal.User.ID, ActorID: principal.User.ID, Role: string(principal.User.Role)}
	if principal.Client != nil {
		actor.MachineID = principal.Client.SessionID
		actor.Scopes = append([]string(nil), principal.Client.Scopes...)
	}
	return previewtunnelapi.RequestContext{
		Actor: actor, RequestID: serverdiagnostics.RequestID(r.Context()), CorrelationID: serverdiagnostics.CorrelationID(r.Context()),
	}
}

func readTunnelRequestBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxTunnelRequest+1))
	if err != nil || len(body) > maxTunnelRequest {
		writePreviewTunnelError(w, r, http.StatusBadRequest, "invalid_request", "Tunnel request is invalid.", "unchanged", false, "fix_request")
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

// hostTeamOwnedMessage tells the owner why a machine of theirs may not create tunnels and the two ways out.
func hostTeamOwnedMessage(team string) string {
	return "This machine belongs to team " + team + ", so it gets tunnel access only from that team's machine grants (team roles alone grant none). " +
		"Ask a team owner or admin to grant it (pb team machine grant), or move it back to your account (pb team machine transfer-to-personal)."
}

func writeTunnelError(w http.ResponseWriter, r *http.Request, err error) {
	if expectedHTTPErrorOnly(err, workspace.ErrForbidden, workspace.ErrSSORequired) || expectedHTTPErrorOnly(err, workspace.ErrInvalid) {
		writeWorkspaceError(w, r, err)
		return
	}
	if writePreviewTunnelLimitReached(w, r, err) {
		return
	}
	switch {
	case expectedHTTPErrorOnly(err, previewtunnelstore.ErrTeamSubscriptionRequired):
		writePreviewTunnelError(w, r, http.StatusForbidden, "team_subscription_required", "An active team subscription is required to publish in this workspace. Ask a team owner or admin to manage team billing, or select Personal and retry. No resource was created.", "unchanged", false, "manage_team_billing", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrMachinePublicationDenied):
		writePreviewTunnelError(w, r, http.StatusForbidden, "publication_not_granted", "Machine management permits existing private/team tunnels. Public publication and connector enrollment require an explicit target-local owner action.", "unchanged", false, "use_target_local_owner", err)
	case expectedHTTPErrorOnly(err, previewtunnelapi.ErrIfMatchRequired):
		writePreviewTunnelError(w, r, http.StatusPreconditionRequired, "if_match_required", "If-Match is required for this tunnel mutation.", "unchanged", false, "fetch_current_tunnel", err)
	case expectedHTTPErrorOnly(err, previewtunnelapi.ErrInvalidETag):
		writePreviewTunnelError(w, r, http.StatusBadRequest, "invalid_etag", "If-Match does not identify this tunnel.", "unchanged", false, "fetch_current_tunnel", err)
	case expectedHTTPErrorOnly(err, previewtunnelapi.ErrInvalidCursor):
		writePreviewTunnelError(w, r, http.StatusBadRequest, "invalid_cursor", "The tunnel cursor is invalid.", "unchanged", false, "restart_pagination", err)
	case expectedHTTPErrorOnly(err, previewtunnelapi.ErrIdempotencyRequired):
		writePreviewTunnelError(w, r, http.StatusBadRequest, "idempotency_required", "Idempotency-Key is required.", "unchanged", false, "retry_with_idempotency_key", err)
	case expectedHTTPErrorOnly(err, previewtunnelapi.ErrInvalidIdempotency):
		writePreviewTunnelError(w, r, http.StatusBadRequest, "invalid_idempotency_key", "Idempotency-Key is invalid.", "unchanged", false, "send_valid_idempotency_key", err)
	case hostTeamOwned(err) != nil:
		writePreviewTunnelError(w, r, http.StatusForbidden, "machine_team_owned", hostTeamOwnedMessage(hostTeamOwned(err).Team), "unchanged", false, "grant_machine_tunnel_access", err)
	case expectedHTTPErrorOnly(err, previewtunnelapi.ErrHostActorRequired, previewtunnelapi.ErrForbidden, tunnelv1.ErrHostNotFound):
		writePreviewTunnelError(w, r, http.StatusForbidden, "forbidden", "You are not allowed to perform this tunnel operation.", "unchanged", false, "authenticate_with_required_host", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrNotFound):
		writePreviewTunnelError(w, r, http.StatusNotFound, "tunnel_not_found", "The tunnel was not found.", "unchanged", false, "refresh", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrGenerationConflict):
		writePreviewTunnelError(w, r, http.StatusPreconditionFailed, "generation_conflict", "The tunnel changed before this update was applied.", "unchanged", false, "fetch_current_tunnel", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrIdempotencyConflict):
		writePreviewTunnelError(w, r, http.StatusConflict, "idempotency_conflict", "The idempotency key was already used for different tunnel input.", "unchanged", false, "retry_with_new_idempotency_key", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrConflict):
		writePreviewTunnelError(w, r, http.StatusConflict, "tunnel_conflict", "The tunnel could not be changed because it conflicts with current state.", "unchanged", false, "refresh_and_retry", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrTemporary):
		writeTemporaryTunnel(w, r, err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrTemporaryEnded):
		writePreviewTunnelError(w, r, http.StatusConflict, "tunnel_ended", "This tunnel has ended, so it cannot be made permanent. Create a new one instead.", "unchanged", false, "create_new_tunnel", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrLastingOwnerOnly):
		writePreviewTunnelError(w, r, http.StatusForbidden, "tunnel_owner_required", "Only the person who shared this tunnel can make it permanent.", "unchanged", false, "ask_tunnel_owner", err)
	case errors.Is(err, tunnelv1.ErrCannotLast):
		writePreviewTunnelError(w, r, http.StatusBadRequest, "tunnel_not_permanent", "This one cannot be made permanent: a shared file always ends, and a TCP tunnel has no list of people.", "unchanged", false, "create_new_tunnel", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrNameConflict):
		writePreviewTunnelError(w, r, http.StatusConflict, "tunnel_name_conflict", "A tunnel with this name already exists in the account.", "unchanged", false, "choose_another_name", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrTerminalState):
		writePreviewTunnelError(w, r, http.StatusConflict, "tunnel_deleted", "The tunnel is deleted and cannot be changed.", "unchanged", false, "create_new_tunnel", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrOperationInProgress):
		writePreviewTunnelError(w, r, http.StatusConflict, "operation_in_progress", "An earlier tunnel operation is still in progress.", "uncertain", true, "inspect_operation", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrSubdomainInvalid):
		writePreviewTunnelError(w, r, http.StatusBadRequest, "invalid_subdomain", subdomainRule(err), "unchanged", false, "choose_another_subdomain", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrSubdomainReserved):
		writePreviewTunnelError(w, r, http.StatusBadRequest, "subdomain_reserved", "This name is reserved. Choose another.", "unchanged", false, "choose_another_subdomain", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrSubdomainTaken):
		writePreviewTunnelError(w, r, http.StatusConflict, "subdomain_taken", "This name is already taken. Choose another.", "unchanged", false, "choose_another_subdomain", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrAddressUnavailable):
		writePreviewTunnelError(w, r, http.StatusBadRequest, "address_not_available", tunnelv1.FixedAddressMessage, "unchanged", false, "use_custom_domain", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrAddressChangePending):
		writePreviewTunnelError(w, r, http.StatusConflict, "address_change_pending", "This tunnel is already moving to a new address. Wait for it to finish, then try again.", "unchanged", false, "retry_later", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrAddressBlocked):
		writePreviewTunnelError(w, r, http.StatusForbidden, "address_blocked", "This tunnel's address is blocked by Paperboat and cannot be changed.", "unchanged", false, "contact_support", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrAbusedService):
		writePreviewTunnelError(w, r, http.StatusConflict, "confirm_abused_service", err.Error(), "unchanged", false, "send_origin_acknowledge_abuse_risk", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrRegionChoice):
		writePreviewTunnelError(w, r, http.StatusBadRequest, "region_not_available", err.Error(), "unchanged", false, "choose_another_region", err)
	case expectedHTTPErrorOnly(err, tunnelv1.ErrInvalidInput):
		writePreviewTunnelError(w, r, http.StatusBadRequest, "invalid_request", "Tunnel request is invalid.", "unchanged", false, "fix_request", err)
	default:
		writePreviewTunnelError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", "uncertain", true, "retry", err)
	}
}

// writeTemporaryTunnel refuses what a temporary tunnel does not take: its settings and its one route are its command's.
func writeTemporaryTunnel(w http.ResponseWriter, r *http.Request, err error) {
	writePreviewTunnelError(w, r, http.StatusConflict, "tunnel_temporary", "This tunnel is temporary, so its settings and route cannot be changed. Make it permanent first.", "unchanged", false, "make_permanent", err)
}

// subdomainRule is the validation message after "subdomain is invalid: ".
func subdomainRule(err error) string {
	_, rule, ok := strings.Cut(err.Error(), tunnelv1.ErrSubdomainInvalid.Error()+": ")
	if !ok || rule == "" {
		return "This name is not valid. Choose another."
	}
	return strings.ToUpper(rule[:1]) + rule[1:] + "."
}
