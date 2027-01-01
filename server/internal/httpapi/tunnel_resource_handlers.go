package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/publicationdns"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
)

// The resource handlers deliberately keep the wire documents separate from
// the service records. This prevents database vocabulary (for example
// private_tcp) and server-owned fields from crossing the API boundary.

type tunnelResourceRouteHostMatchDocument struct {
	Type           string `json:"type"`
	Hostname       string `json:"hostname"`
	WildcardLabels *int   `json:"wildcard_labels"`
}

type tunnelResourceRouteTLSDocument struct {
	Verification              string  `json:"verification"`
	ServerName                *string `json:"server_name"`
	CA                        *string `json:"ca_pem"`
	ClientCredentialReference *string `json:"client_credential_reference"`
	Pin                       *string `json:"pin"`
}

type tunnelResourceRouteOriginDocument struct {
	Scheme       string                          `json:"scheme"`
	Address      string                          `json:"address"`
	PreserveHost *bool                           `json:"preserve_host"`
	HostOverride *string                         `json:"host_override"`
	TLS          *tunnelResourceRouteTLSDocument `json:"tls"`
	Acknowledge  bool                            `json:"acknowledge_abuse_risk"`
	// Service names the published service it leads to; Address is then not read.
	Service *tunnelServiceDocument `json:"service"`
}

type tunnelResourceRouteCreateDocument struct {
	Name                 string                               `json:"name"`
	Protocol             string                               `json:"protocol"`
	HostMatch            tunnelResourceRouteHostMatchDocument `json:"host_match"`
	PathPrefix           *string                              `json:"path_prefix"`
	Origin               tunnelResourceRouteOriginDocument    `json:"origin"`
	Priority             int32                                `json:"priority"`
	ConnectTimeoutMS     int32                                `json:"connect_timeout_ms"`
	IdleTimeoutMS        int32                                `json:"idle_timeout_ms"`
	MaxConcurrentStreams int32                                `json:"max_concurrent_streams"`
	RewriteRules         *tunnelrouterules.Rules              `json:"rewrite_rules"`
	ProxyProtocol        string                               `json:"proxy_protocol"`
	Region               string                               `json:"region"`
}

type tunnelResourceRoutePatchDocument struct {
	Name                 *string                               `json:"name"`
	Protocol             *string                               `json:"protocol"`
	HostMatch            *tunnelResourceRouteHostMatchDocument `json:"host_match"`
	PathPrefix           *string                               `json:"path_prefix"`
	Origin               *tunnelResourceRouteOriginDocument    `json:"origin"`
	Priority             *int32                                `json:"priority"`
	ConnectTimeoutMS     *int32                                `json:"connect_timeout_ms"`
	IdleTimeoutMS        *int32                                `json:"idle_timeout_ms"`
	MaxConcurrentStreams *int32                                `json:"max_concurrent_streams"`
	DesiredState         *string                               `json:"desired_state"`
	RewriteRules         *tunnelrouterules.Rules               `json:"rewrite_rules"`
	ProxyProtocol        *string                               `json:"proxy_protocol"`
	raw                  map[string]json.RawMessage
}

func (d *tunnelResourceRoutePatchDocument) UnmarshalJSON(data []byte) error {
	type alias tunnelResourceRoutePatchDocument
	var decoded alias
	if !decodeTunnelJSON(data, &decoded) {
		return errors.New("invalid route patch document")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return errors.New("route patch body must be a JSON object")
	}
	*d = tunnelResourceRoutePatchDocument(decoded)
	d.raw = fields
	return nil
}

type tunnelResourceDomainCreateDocument struct {
	Hostname            string `json:"hostname"`
	RouteID             string `json:"route_id"`
	Provider            string `json:"provider,omitempty"`
	CertificateStrategy string `json:"certificate_strategy,omitempty"`
}

func tunnelResourceRouteOrigin(document tunnelResourceRouteOriginDocument) (tunnelv1.RouteOriginRequest, error) {
	if document.PreserveHost == nil {
		return tunnelv1.RouteOriginRequest{}, fmt.Errorf("%w: origin.preserve_host is required", tunnelv1.ErrInvalidInput)
	}
	origin := tunnelv1.RouteOriginRequest{Scheme: document.Scheme, Address: document.Address, PreserveHost: *document.PreserveHost, HostOverride: document.HostOverride, AcknowledgeAbuseRisk: document.Acknowledge}
	if document.Service != nil {
		origin.Service = &tunnelv1.ServiceTarget{ID: document.Service.ID, Port: document.Service.Port}
	}
	if document.TLS != nil {
		origin.TLS = &tunnelv1.RouteTLSRequest{Verification: document.TLS.Verification, ServerName: document.TLS.ServerName, CA: document.TLS.CA, ClientCredentialReference: document.TLS.ClientCredentialReference, Pin: document.TLS.Pin}
	}
	return origin, nil
}

func tunnelResourceRouteHostMatch(document tunnelResourceRouteHostMatchDocument) (string, string, string, error) {
	if document.Type == "" {
		return "", "", "", fmt.Errorf("%w: host_match.type is required", tunnelv1.ErrInvalidInput)
	}
	if document.Type == "catch_all" {
		if document.Hostname != "" || document.WildcardLabels != nil {
			return "", "", "", fmt.Errorf("%w: catch-all host_match cannot include a hostname or wildcard_labels", tunnelv1.ErrInvalidInput)
		}
		return document.Type, "", "", nil
	}
	// An empty managed_exact host is a public TCP route whose hostname the service names; the service refuses it elsewhere.
	if document.Hostname == "" && document.Type != "managed_exact" {
		return "", "", "", fmt.Errorf("%w: host_match.hostname is required", tunnelv1.ErrInvalidInput)
	}
	if document.Type == "one_label_wildcard" {
		if document.WildcardLabels == nil || *document.WildcardLabels != 1 || !strings.HasPrefix(document.Hostname, "*.") {
			return "", "", "", fmt.Errorf("%w: one-label wildcard requires hostname *.suffix and wildcard_labels 1", tunnelv1.ErrInvalidInput)
		}
	} else if document.WildcardLabels != nil {
		return "", "", "", fmt.Errorf("%w: wildcard_labels is only valid for one-label wildcard routes", tunnelv1.ErrInvalidInput)
	}
	return document.Type, document.Hostname, "", nil
}

func (d tunnelResourceRouteCreateDocument) request() (tunnelv1.RouteCreateRequest, error) {
	origin, err := tunnelResourceRouteOrigin(d.Origin)
	if err != nil {
		return tunnelv1.RouteCreateRequest{}, err
	}
	matchType, hostname, wildcard, err := tunnelResourceRouteHostMatch(d.HostMatch)
	if err != nil {
		return tunnelv1.RouteCreateRequest{}, err
	}
	if d.HostMatch.Type == "one_label_wildcard" {
		wildcard = d.HostMatch.Hostname
		hostname = ""
	}
	if d.HostMatch.Type == "one_label_wildcard" {
		wildcard = strings.TrimPrefix(wildcard, "*.")
	}
	return tunnelv1.RouteCreateRequest{Name: d.Name, Protocol: d.Protocol, MatchType: matchType, Hostname: hostname, WildcardSuffix: wildcard, PathPrefix: d.PathPrefix, Origin: origin, Priority: d.Priority,
		ConnectTimeoutMS: d.ConnectTimeoutMS, IdleTimeoutMS: d.IdleTimeoutMS, MaxConcurrentStreams: d.MaxConcurrentStreams, RewriteRules: d.RewriteRules, ProxyProtocol: d.ProxyProtocol, Region: d.Region}, nil
}

func (d tunnelResourceRoutePatchDocument) request() (tunnelv1.RoutePatchRequest, error) {
	result := tunnelv1.RoutePatchRequest{Name: d.Name, Protocol: d.Protocol, PathPrefix: d.PathPrefix, PathPrefixSet: hasJSONField(d.raw, "path_prefix"), Priority: d.Priority,
		ConnectTimeoutMS: d.ConnectTimeoutMS, IdleTimeoutMS: d.IdleTimeoutMS, MaxConcurrentStreams: d.MaxConcurrentStreams, DesiredState: d.DesiredState,
		RewriteRules: d.RewriteRules, RewriteRulesSet: hasJSONField(d.raw, "rewrite_rules"), ProxyProtocol: d.ProxyProtocol}
	if d.HostMatch != nil {
		matchType, hostname, wildcard, err := tunnelResourceRouteHostMatch(*d.HostMatch)
		if err != nil {
			return tunnelv1.RoutePatchRequest{}, err
		}
		if d.HostMatch.Type == "one_label_wildcard" {
			wildcard = d.HostMatch.Hostname
			hostname = ""
			wildcard = strings.TrimPrefix(wildcard, "*.")
		}
		result.MatchType, result.Hostname, result.WildcardSuffix = stringPtr(matchType), stringPtr(hostname), stringPtr(wildcard)
		if matchType == "catch_all" {
			result.Hostname = nil
			result.WildcardSuffix = nil
		}
	}
	if d.Origin != nil {
		origin, err := tunnelResourceRouteOrigin(*d.Origin)
		if err != nil {
			return tunnelv1.RoutePatchRequest{}, err
		}
		result.Origin = &origin
	}
	if hasJSONField(d.raw, "name") && d.Name == nil || hasJSONField(d.raw, "protocol") && d.Protocol == nil || hasJSONField(d.raw, "desired_state") && d.DesiredState == nil {
		return tunnelv1.RoutePatchRequest{}, fmt.Errorf("%w: nullable route patch fields are invalid", tunnelv1.ErrInvalidInput)
	}
	if hasJSONField(d.raw, "host_match") && d.HostMatch == nil || hasJSONField(d.raw, "origin") && d.Origin == nil {
		return tunnelv1.RoutePatchRequest{}, fmt.Errorf("%w: host_match and origin cannot be null", tunnelv1.ErrInvalidInput)
	}
	return result, nil
}

func hasJSONField(fields map[string]json.RawMessage, name string) bool {
	_, ok := fields[name]
	return ok
}

func stringPtr(value string) *string {
	return &value
}

func resourceMutationBody(w http.ResponseWriter, r *http.Request, allowEmpty bool) ([]byte, [32]byte, bool) {
	body, ok := readTunnelRequestBody(w, r)
	if !ok {
		return nil, [32]byte{}, false
	}
	if len(bytes.TrimSpace(body)) == 0 && allowEmpty {
		body = []byte("{}")
	}
	if allowEmpty && !isEmptyTunnelMutation(body) {
		writeTunnelResourceError(w, r, fmt.Errorf("%w: mutation body must be an empty JSON object", tunnelv1.ErrInvalidInput))
		return nil, [32]byte{}, false
	}
	if len(bytes.TrimSpace(body)) == 0 {
		writeTunnelResourceError(w, r, fmt.Errorf("%w: JSON body is required", tunnelv1.ErrInvalidInput))
		return nil, [32]byte{}, false
	}
	hash, err := tunnelapi.RequestHash(body)
	if err != nil {
		writeTunnelResourceError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, err))
		return nil, [32]byte{}, false
	}
	return body, hash, true
}

func resourceRequestContext(w http.ResponseWriter, r *http.Request) (tunnelapi.RequestContext, bool) {
	request, ok := tunnelRequestFromHTTP(w, r)
	return request, ok
}

func resourceMutationInput(r *http.Request, kind, id string, bodyHash [32]byte, requireETag bool) (tunnelv1.ResourceMutationInput, error) {
	idempotencyKey, err := tunnelapi.ParseIdempotencyKey(r.Header)
	if err != nil {
		return tunnelv1.ResourceMutationInput{}, err
	}
	input := tunnelv1.ResourceMutationInput{IdempotencyKey: idempotencyKey, RequestHash: bodyHash}
	if requireETag {
		generation, err := tunnelapi.ParseIfMatch(r.Header, kind, id)
		if err != nil {
			return tunnelv1.ResourceMutationInput{}, err
		}
		input.ExpectedGeneration = generation
	}
	return input, nil
}

func resourceIDs(r *http.Request) (string, string) {
	return tunnelIDFromPath(r), strings.TrimSpace(r.PathValue("route_id"))
}

func tunnelResourceRouteCreate(service tunnelv1.ResourceAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, hash, ok := resourceMutationBody(w, r, false)
		if !ok {
			return
		}
		var document tunnelResourceRouteCreateDocument
		if !decodeTunnelJSON(body, &document) {
			writeTunnelResourceError(w, r, fmt.Errorf("%w: invalid route create document", tunnelv1.ErrInvalidInput))
			return
		}
		input, err := resourceMutationInput(r, "", "", hash, false)
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		request, ok := resourceRequestContext(w, r)
		if !ok {
			return
		}
		value, err := document.request()
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		value.Mutation = input
		result, err := service.CreateRoute(r.Context(), request, tunnelIDFromPath(r), value)
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		writeRouteMutation(w, result, true)
	}
}

func tunnelResourceRouteList(service tunnelv1.ResourceAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := resourceRequestContext(w, r)
		if !ok {
			return
		}
		limit, err := paging.Limit(r.URL.Query())
		if err != nil {
			writeTunnelResourceError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, err))
			return
		}
		page, err := service.ListRoutes(r.Context(), request, tunnelIDFromPath(r), r.URL.Query().Get("cursor"), limit)
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		writeResourceJSON(w, http.StatusOK, page)
	}
}

func tunnelResourceRouteGet(service tunnelv1.ResourceAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := resourceRequestContext(w, r)
		if !ok {
			return
		}
		value, err := service.GetRoute(r.Context(), request, tunnelIDFromPath(r), strings.TrimSpace(r.PathValue("route_id")))
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		w.Header().Set("ETag", value.ETag)
		writeResourceJSON(w, http.StatusOK, value)
	}
}

func tunnelResourceRoutePatch(service tunnelv1.ResourceAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, hash, ok := resourceMutationBody(w, r, false)
		if !ok {
			return
		}
		var document tunnelResourceRoutePatchDocument
		if !decodeTunnelJSON(body, &document) {
			writeTunnelResourceError(w, r, fmt.Errorf("%w: invalid route patch document", tunnelv1.ErrInvalidInput))
			return
		}
		tunnelID, routeID := resourceIDs(r)
		input, err := resourceMutationInput(r, "route", routeID, hash, true)
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		request, ok := resourceRequestContext(w, r)
		if !ok {
			return
		}
		value, err := document.request()
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		value.Mutation = input
		result, err := service.PatchRoute(r.Context(), request, tunnelID, routeID, value)
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		writeRouteMutation(w, result, false)
	}
}

func tunnelResourceRouteDelete(service tunnelv1.ResourceAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, hash, ok := resourceMutationBody(w, r, true)
		if !ok {
			return
		}
		_ = body
		tunnelID, routeID := resourceIDs(r)
		input, err := resourceMutationInput(r, "route", routeID, hash, true)
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		request, ok := resourceRequestContext(w, r)
		if !ok {
			return
		}
		input.RemoveDomain = r.URL.Query().Get("remove_domain") == "true"
		result, err := service.DeleteRoute(r.Context(), request, tunnelID, routeID, input)
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		writeRouteMutation(w, result, false)
	}
}

func tunnelResourceDomainCreate(service tunnelv1.ResourceAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, hash, ok := resourceMutationBody(w, r, false)
		if !ok {
			return
		}
		var document tunnelResourceDomainCreateDocument
		if !decodeTunnelJSON(body, &document) {
			writeTunnelResourceError(w, r, fmt.Errorf("%w: invalid domain create document", tunnelv1.ErrInvalidInput))
			return
		}
		input, err := resourceMutationInput(r, "", "", hash, false)
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		request, ok := resourceRequestContext(w, r)
		if !ok {
			return
		}
		result, err := service.CreateDomain(r.Context(), request, tunnelIDFromPath(r), tunnelv1.DomainCreateRequest{Hostname: document.Hostname, RouteID: document.RouteID, Provider: document.Provider, CertificateStrategy: document.CertificateStrategy, Mutation: input})
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		writeDomainMutation(w, result, true)
	}
}

func tunnelResourceDomainList(service tunnelv1.ResourceAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := resourceRequestContext(w, r)
		if !ok {
			return
		}
		limit, err := paging.Limit(r.URL.Query())
		if err != nil {
			writeTunnelResourceError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, err))
			return
		}
		page, err := service.ListDomains(r.Context(), request, tunnelIDFromPath(r), r.URL.Query().Get("cursor"), limit)
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		writeResourceJSON(w, http.StatusOK, page)
	}
}

func tunnelResourceDomainGet(service tunnelv1.ResourceAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := resourceRequestContext(w, r)
		if !ok {
			return
		}
		value, err := service.GetDomain(r.Context(), request, tunnelIDFromPath(r), strings.TrimSpace(r.PathValue("domain_id")))
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		w.Header().Set("ETag", value.ETag)
		writeResourceJSON(w, http.StatusOK, value)
	}
}

func tunnelResourceDomainDelete(service tunnelv1.ResourceAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, hash, ok := resourceMutationBody(w, r, true)
		if !ok {
			return
		}
		_ = body
		domainID := strings.TrimSpace(r.PathValue("domain_id"))
		input, err := resourceMutationInput(r, "domain_binding", domainID, hash, true)
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		request, ok := resourceRequestContext(w, r)
		if !ok {
			return
		}
		result, err := service.DeleteDomain(r.Context(), request, tunnelIDFromPath(r), domainID, input)
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		writeDomainMutation(w, result, false)
	}
}

func tunnelResourceTunnelLogs(service tunnelv1.ResourceAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := resourceRequestContext(w, r)
		if !ok {
			return
		}
		limit, err := paging.Limit(r.URL.Query())
		if err != nil {
			writeTunnelResourceError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, err))
			return
		}
		page, err := service.ListTunnelLogs(r.Context(), request, tunnelIDFromPath(r), r.URL.Query().Get("cursor"), limit)
		if err != nil {
			writeTunnelResourceError(w, r, err)
			return
		}
		writeResourceJSON(w, http.StatusOK, page)
	}
}

func writeRouteMutation(w http.ResponseWriter, result tunnelv1.RouteMutationResult, create bool) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", result.Route.ETag)
	if result.Operation.State == "running" {
		writeJSON(w, http.StatusAccepted, SuccessResponse{Data: result.Operation})
		return
	}
	status := http.StatusOK
	if create && !result.Replayed {
		status = http.StatusCreated
	}
	writeJSON(w, status, SuccessResponse{Data: result.Route})
}

func writeDomainMutation(w http.ResponseWriter, result tunnelv1.DomainMutationResult, create bool) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", result.Domain.ETag)
	if result.Operation.State == "running" {
		writeJSON(w, http.StatusAccepted, SuccessResponse{Data: result.Operation})
		return
	}
	status := http.StatusOK
	if create && !result.Replayed {
		status = http.StatusCreated
	}
	writeJSON(w, status, SuccessResponse{Data: result.Domain})
}

func writeResourceJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, SuccessResponse{Data: value})
}

func writeTunnelResourceError(w http.ResponseWriter, r *http.Request, err error) {
	// A route add (public tcp) past the plan's limit is the same typed 409 as tunnel create, not a 500 (R7).
	if writeTunnelLimitReached(w, r, err) {
		return
	}
	if expectedHTTPErrorOnly(err, tunnelv1.ErrTemporary) {
		writeTemporaryTunnel(w, r, err)
		return
	}
	status, code, message, outcome, retryable, action := http.StatusInternalServerError, "internal_error", "Internal server error.", "uncertain", true, "retry"
	switch {
	case expectedHTTPErrorOnly(err, tunnelv1.ErrMachinePublicationDenied):
		status, code, message, outcome, retryable, action = http.StatusForbidden, "publication_not_granted", publicationNotGranted, "unchanged", false, "ask_owner"
	case expectedHTTPErrorOnly(err, tunnelapi.ErrIfMatchRequired):
		status, code, message, outcome, retryable, action = http.StatusPreconditionRequired, "if_match_required", "If-Match is required for this resource mutation.", "unchanged", false, "fetch_current_resource"
	case expectedHTTPErrorOnly(err, tunnelapi.ErrInvalidETag):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "invalid_etag", "If-Match does not identify this resource.", "unchanged", false, "fetch_current_resource"
	case expectedHTTPErrorOnly(err, tunnelapi.ErrInvalidCursor):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "invalid_cursor", "The resource cursor is invalid.", "unchanged", false, "restart_pagination"
	case expectedHTTPErrorOnly(err, tunnelapi.ErrIdempotencyRequired):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "idempotency_required", "Idempotency-Key is required.", "unchanged", false, "retry_with_idempotency_key"
	case expectedHTTPErrorOnly(err, tunnelapi.ErrInvalidIdempotency):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "invalid_idempotency_key", "Idempotency-Key is invalid.", "unchanged", false, "send_valid_idempotency_key"
	case expectedHTTPErrorOnly(err, tunnelapi.ErrForbidden, tunnelapi.ErrHostActorRequired, tunnelv1.ErrHostNotFound):
		status, code, message, outcome, retryable, action = http.StatusForbidden, "forbidden", "You are not allowed to access this resource.", "unchanged", false, "authenticate_with_required_scope"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrNotFound, tunnelv1.ErrRouteNotFound, tunnelv1.ErrDomainNotFound):
		status, code, message, outcome, retryable, action = http.StatusNotFound, "resource_not_found", "The resource was not found.", "unchanged", false, "refresh"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrGenerationConflict):
		status, code, message, outcome, retryable, action = http.StatusPreconditionFailed, "generation_conflict", "The resource changed before this update was applied.", "unchanged", false, "fetch_current_resource"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrIdempotencyConflict):
		status, code, message, outcome, retryable, action = http.StatusConflict, "idempotency_conflict", "The idempotency key was already used for different input.", "unchanged", false, "retry_with_new_idempotency_key"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrHostnameModeConflict, tunnelv1.ErrRouteConflict) && errors.Is(err, tunnelv1.ErrHostnameModeConflict):
		status, code, message, outcome, retryable, action = http.StatusConflict, "route_conflict", "This hostname already uses the other TLS mode on port 443. Delete the conflicting publication or choose another hostname.", "unchanged", false, "choose_different_match"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrRouteConflict):
		status, code, message, outcome, retryable, action = http.StatusConflict, "route_conflict", "Another route of this tunnel already answers at this hostname and path. Choose another hostname or path, or change that route.", "unchanged", false, "choose_different_match"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrPublicListenerCapacity):
		status, code, message, outcome, retryable, action = http.StatusServiceUnavailable, "public_listener_capacity", "No public listener port is currently available.", "unchanged", true, "retry_later"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrDomainConflict, tunnelv1.ErrDomainQuarantined) && errors.Is(err, tunnelv1.ErrDomainQuarantined):
		status, code, message, outcome, retryable, action = http.StatusConflict, "domain_quarantined", "This domain was removed from a tunnel recently and is held for a week before it can be added again.", "unchanged", false, "choose_different_domain"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrDomainConflict):
		status, code, message, outcome, retryable, action = http.StatusConflict, "domain_conflict", "The domain binding conflicts with an existing binding.", "unchanged", false, "inspect_domain"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrConflict):
		status, code, message, outcome, retryable, action = http.StatusConflict, "resource_conflict", "The resource conflicts with current state.", "unchanged", false, "refresh_and_retry"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrEnded):
		status, code, message, outcome, retryable, action = http.StatusConflict, "tunnel_ended", "This tunnel has ended. Create a new one instead.", "unchanged", false, "create_new_tunnel"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrTerminalState):
		status, code, message, outcome, retryable, action = http.StatusConflict, "resource_deleted", "The resource is terminal and cannot be changed.", "unchanged", false, "create_new_resource"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrOperationInProgress):
		status, code, message, outcome, retryable, action = http.StatusConflict, "operation_in_progress", "An earlier resource operation is still in progress.", "uncertain", true, "inspect_operation"
	case expectedHTTPErrorOnly(err, workspacedomain.ErrNotCovered):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "domain_not_in_workspace", "This hostname is not under a domain of this workspace. Add the domain on the Domains page (or pb domain add <domain>), verify it, then use any name one level under it.", "unchanged", false, "add_workspace_domain"
	case expectedHTTPErrorOnly(err, workspacedomain.ErrNotVerified):
		status, code, message, outcome, retryable, action = http.StatusConflict, "domain_not_verified", "This hostname's domain is not verified yet. Add its DNS records (Domains page or pb domain show <domain>), then check again.", "unchanged", true, "verify_workspace_domain"
	case expectedHTTPErrorOnly(err, publicationdns.ErrSelfhostPlacementRequired):
		status, code, message, outcome, retryable, action = http.StatusConflict, "region_not_available", "No node of this region can be reached from the internet yet. A new node is checked within a minute; its page under Network shows which ports are closed. Then add the domain again.", "unchanged", true, "retry"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrAbusedService):
		status, code, message, outcome, retryable, action = http.StatusConflict, "confirm_abused_service", err.Error(), "unchanged", false, "send_origin_acknowledge_abuse_risk"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrTargetBlocked, tunnelv1.ErrTargetPB, tunnelv1.ErrTargetElsewhere):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "target_refused", err.Error(), "unchanged", false, "fix_request"
	case expectedHTTPErrorOnly(err, tunnelstore.ErrServiceUnavailable):
		status, code, message, outcome, retryable, action = http.StatusConflict, "service_not_published", err.Error(), "unchanged", false, "fix_request"
	case expectedHTTPErrorOnly(err, tunnelstore.ErrServiceTCPOnly):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "target_refused", err.Error(), "unchanged", false, "fix_request"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrForeignHostname):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "hostname_not_available", err.Error(), "unchanged", false, "fix_request"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrSubdomainInvalid):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "invalid_subdomain", subdomainRule(err), "unchanged", false, "choose_another_subdomain"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrSubdomainReserved):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "subdomain_reserved", "This name is reserved. Choose another.", "unchanged", false, "choose_another_subdomain"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrSubdomainTaken):
		status, code, message, outcome, retryable, action = http.StatusConflict, "subdomain_taken", "This name is already taken. Choose another.", "unchanged", false, "choose_another_subdomain"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrAddressUnavailable):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "address_not_available", tunnelv1.FixedAddressMessage, "unchanged", false, "use_custom_domain"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrPathPrefix):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "invalid_request", err.Error(), "unchanged", false, "fix_request"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrPortHostname):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "hostname_not_available", err.Error(), "unchanged", false, "use_region_address"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrRegionHostname):
		status, code, message, outcome, retryable, action = http.StatusConflict, "domain_conflict", err.Error(), "unchanged", false, "choose_different_hostname"
	case expectedHTTPErrorOnly(err, tunnelstore.ErrMachineTeamLimit):
		status, code, message, outcome, retryable, action = http.StatusConflict, "machine_team_limit", err.Error(), "unchanged", false, "delete_or_pause_tunnels"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrOwnDomainRequired):
		status, code, message, outcome, retryable, action = http.StatusConflict, "tunnel_domain_required", err.Error(), "unchanged", false, "configure_tunnel_domain_or_pool"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrRegionChoice):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "region_not_available", err.Error(), "unchanged", false, "choose_another_region"
	case expectedHTTPErrorOnly(err, tunnelv1.ErrInvalidInput):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "invalid_request", "The resource request is invalid.", "unchanged", false, "fix_request"
	}
	if status == http.StatusServiceUnavailable && expectedHTTPErrorOnly(err, tunnelv1.ErrPublicListenerCapacity) {
		err = supportreport.WithExpectedRetryableStatus(status, err)
	}
	writeTunnelAPIError(w, r, status, code, message, outcome, retryable, action, err)
}
