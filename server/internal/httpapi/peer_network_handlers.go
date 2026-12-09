package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/peersessions"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/shared/capver"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
)

type peerNetworkRegisterBody struct {
	OperationID                string `json:"operation_id"`
	WireGuardPublicKey         string `json:"wireguard_public_key"`
	DiscoPublicKey             string `json:"disco_public_key"`
	ExpectedKeyGeneration      int64  `json:"expected_key_generation"`
	QUICCertificateFingerprint string `json:"quic_certificate_fingerprint"`
}
type peerNetworkConfigBody struct {
	OperationID    string                       `json:"operation_id"`
	AdmittedScopes []peersessions.AdmittedScope `json:"admitted_scopes,omitempty"`
	// Endpoints are the engine's own candidate endpoints (ip:port, at most 8; PLAN 3b N5), sent from the first request.
	Endpoints []string `json:"endpoints,omitempty"`
	// HomeRelay is the node id of the regional relay a machine is homed on; peers send their relay handshake there.
	HomeRelay string `json:"home_relay,omitempty"`
	// Authority names the peer-state semantics the daemon understands: "" (every scope expires with the document)
	// or peersessions.AuthorityUntilRevoked (PLAN 3b offline-capable authority, F21-01/F21-11).
	Authority string `json:"authority,omitempty"`
	// BaseGeneration is the generation of the configuration the endpoint holds; the answer may then be a delta.
	BaseGeneration uint64 `json:"base_generation,omitempty"`
}
type peerNetworkService interface {
	Register(context.Context, peersessions.NetworkRegistration) (peersessions.NetworkRegistrationResult, error)
	Configuration(context.Context, peersessions.NetworkConfigRequest) (peersessions.NetworkConfigResult, error)
}

func decodePeerNetworkRegister(body peerNetworkRegisterBody) ([]byte, []byte, []byte, bool) {
	key, e1 := base64.RawURLEncoding.Strict().DecodeString(body.WireGuardPublicKey)
	disco, e2 := base64.RawURLEncoding.Strict().DecodeString(body.DiscoPublicKey)
	fingerprint, e3 := hex.DecodeString(body.QUICCertificateFingerprint)
	return key, disco, fingerprint, e1 == nil && e2 == nil && e3 == nil && len(key) == 32 && len(disco) == 32 && len(fingerprint) == 32 && base64.RawURLEncoding.EncodeToString(key) == body.WireGuardPublicKey && base64.RawURLEncoding.EncodeToString(disco) == body.DiscoPublicKey && hex.EncodeToString(fingerprint) == body.QUICCertificateFingerprint
}
func peerNetworkError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, peersessions.ErrConflict):
		writeError(w, r, http.StatusConflict, "peer_network_conflict", "The peer network key generation changed. Refresh registration state before retrying rotation.")
	case errors.Is(err, peersessions.ErrDenied):
		writeError(w, r, http.StatusForbidden, "peer_network_denied", "Current endpoint authority no longer permits peer networking. Remove installed peers and reauthorize the endpoint.")
	case errors.Is(err, peersessions.ErrResourceLimit):
		writeError(w, r, http.StatusConflict, "peer_network_too_large", "This account has more computers than one peer network configuration can carry. Remove computers you no longer use (pb machine list), then retry.")
	case errors.Is(err, peersessions.ErrInvalid):
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Peer network request is invalid.")
	case errors.Is(err, errPeerNetworkBusy):
		w.Header().Set("Retry-After", peerNetworkBusyRetryAfter())
		// An answer the server chose to give, not a failure: no support report per shed request in a storm.
		httpaccess.NoteCode(r.Context(), "peer_network_unavailable")
		httpaccess.MarkReported(r.Context())
		writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: APIError{Code: "peer_network_unavailable", Message: "Peer network authority is busy. Retry after the delay.", RequestID: requestIDFromContext(r.Context()), Details: map[string]any{}}})
	default:
		// The causes here are package sentinels (no keys or addresses), and the
		// step that failed is otherwise invisible in the error-type chain.
		slog.Warn("peer network configuration unavailable", "error", err.Error())
		writeError(w, r, http.StatusServiceUnavailable, "peer_network_unavailable", "Peer network authority is temporarily unavailable. Retry before the current configuration expires.", err)
	}
}

func peerNetworkRegister(s peerNetworkService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "authentication_required", "CLI authentication is required.")
			return
		}
		var body peerNetworkRegisterBody
		if !decodeStrictJSON(w, r, &body) {
			return
		}
		key, disco, fingerprint, valid := decodePeerNetworkRegister(body)
		if !valid {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Peer network registration is invalid.")
			return
		}
		value, err := s.Register(r.Context(), peersessions.NetworkRegistration{OperationID: body.OperationID, UserID: p.User.ID, EndpointID: p.Client.SessionID, Role: "cli", EndpointGeneration: 1, ExpectedKeyGeneration: body.ExpectedKeyGeneration, WireGuardPublicKey: key, DiscoPublicKey: disco, QUICCertificateFingerprint: fingerprint})
		if err != nil {
			peerNetworkError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: value})
	}
}
func peerNetworkConfig(s peerNetworkService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "authentication_required", "CLI authentication is required.")
			return
		}
		var body peerNetworkConfigBody
		if !decodeStrictJSON(w, r, &body) {
			return
		}
		value, err := s.Configuration(r.Context(), peersessions.NetworkConfigRequest{OperationID: body.OperationID, UserID: p.User.ID, EndpointID: p.Client.SessionID, AdmittedScopes: body.AdmittedScopes, Endpoints: body.Endpoints, HomeRelay: body.HomeRelay, Authority: body.Authority, BaseGeneration: body.BaseGeneration, CapVersion: capver.FromRequest(r)})
		if err != nil {
			peerNetworkError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: value})
	}
}

func machinePeerNetworkRegister(s peerNetworkService, v machineEndpointProofVerifier) http.HandlerFunc {
	return machinePeerNetwork(s, v, true, nil)
}

// machinePeerNetworkConfig answers a machine's configuration refresh. limiter bounds refreshes per machine credential,
// before any database work: a client that loops (2-6 requests a second per machine, 2026-10-26) gets 429 with
// Retry-After instead of loading the control plane.
func machinePeerNetworkConfig(s peerNetworkService, v machineEndpointProofVerifier, limiter *ratelimit.Limiter) http.HandlerFunc {
	return machinePeerNetwork(s, v, false, limiter)
}

// verifyMachinePeerNetwork reads a machine-proof request body and verifies it: the per-credential limiter first
// (before any proof or database work), then the proof over the exact body and its operation id.
func verifyMachinePeerNetwork(w http.ResponseWriter, r *http.Request, v machineEndpointProofVerifier, limiter *ratelimit.Limiter) (controlplane.MachineRequestClaims, []byte, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxMachineControlRequest+1))
	if err != nil || len(raw) > maxMachineControlRequest {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Peer network request is invalid.")
		return controlplane.MachineRequestClaims{}, nil, false
	}
	var operation struct {
		OperationID string `json:"operation_id"`
	}
	if json.Unmarshal(raw, &operation) != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Peer network request is invalid.")
		return controlplane.MachineRequestClaims{}, nil, false
	}
	proof, e1 := base64.RawURLEncoding.Strict().DecodeString(r.Header.Get("X-Paperboat-Machine-Proof"))
	scheme, credential, found := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	if e1 != nil || len(proof) == 0 || !found || !strings.EqualFold(scheme, "Bearer") {
		writeError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "Machine identity proof was rejected.")
		return controlplane.MachineRequestClaims{}, nil, false
	}
	if machineCredentialLimited(w, r, limiter, "Peer network requests are sent too often. Retry after the delay.") {
		return controlplane.MachineRequestClaims{}, nil, false
	}
	claims, e2 := v.VerifyMachineRequest(r.Context(), strings.TrimSpace(credential), proof, r.Method, r.URL.Path, raw)
	if e2 != nil {
		writeMachineProofFailure(w, r, e2, "machine_identity_invalid", "Machine identity proof was rejected.")
		return controlplane.MachineRequestClaims{}, nil, false
	}
	if claims.OperationID != operation.OperationID {
		logHTTPRejection(r, http.StatusUnauthorized, "machine_identity_invalid", nil)
		writeError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "Machine identity proof was rejected.")
		return controlplane.MachineRequestClaims{}, nil, false
	}
	return claims, raw, true
}

// machineCredentialLimited takes one token from limiter for the request's machine credential (keyed by its hash),
// before any proof or database work, and answers 429 rate_limited with Retry-After when none is left. Each machine
// credential has its own bucket, so a looping machine never limits another.
func machineCredentialLimited(w http.ResponseWriter, r *http.Request, limiter *ratelimit.Limiter, message string) bool {
	_, credential, _ := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	sum := sha256.Sum256([]byte(strings.TrimSpace(credential)))
	allowed, wait := limiter.Allow(hex.EncodeToString(sum[:]))
	if allowed {
		return false
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
	writeError(w, r, http.StatusTooManyRequests, "rate_limited", message)
	return true
}

func machinePeerNetwork(s peerNetworkService, v machineEndpointProofVerifier, register bool, limiter *ratelimit.Limiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		claims, raw, ok := verifyMachinePeerNetwork(w, r, v, limiter)
		if !ok {
			return
		}
		if register {
			var body peerNetworkRegisterBody
			decoder := json.NewDecoder(bytes.NewReader(raw))
			if decoder.Decode(&body) != nil {
				writeError(w, r, http.StatusBadRequest, "invalid_request", "Peer network registration is invalid.")
				return
			}
			key, disco, fingerprint, valid := decodePeerNetworkRegister(body)
			if !valid {
				writeError(w, r, http.StatusBadRequest, "invalid_request", "Peer network registration is invalid.")
				return
			}
			value, e := s.Register(r.Context(), peersessions.NetworkRegistration{OperationID: body.OperationID, UserID: claims.UserID, EndpointID: claims.MachineID, Role: "machine", MachineID: claims.MachineID, EndpointGeneration: claims.InstallationGeneration, MachineGeneration: claims.InstallationGeneration, ExpectedKeyGeneration: body.ExpectedKeyGeneration, WireGuardPublicKey: key, DiscoPublicKey: disco, QUICCertificateFingerprint: fingerprint})
			if e != nil {
				peerNetworkError(w, r, e)
				return
			}
			writeJSON(w, http.StatusOK, SuccessResponse{Data: value})
			return
		}
		var body peerNetworkConfigBody
		decoder := json.NewDecoder(bytes.NewReader(raw))
		if decoder.Decode(&body) != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Peer network configuration request is invalid.")
			return
		}
		value, e := s.Configuration(r.Context(), peersessions.NetworkConfigRequest{OperationID: body.OperationID, UserID: claims.UserID, EndpointID: claims.MachineID, AdmittedScopes: body.AdmittedScopes, Endpoints: body.Endpoints, HomeRelay: body.HomeRelay, Authority: body.Authority, BaseGeneration: body.BaseGeneration, CapVersion: capver.FromRequest(r)})
		if e != nil {
			peerNetworkError(w, r, e)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: value})
	}
}
