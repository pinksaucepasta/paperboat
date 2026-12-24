//go:build darwin || linux || windows

package runtime

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/appidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
	"net/http"
	"net/netip"
)

// BindOwnerUpdateGate exposes the existing deployment gate only to the native
// owner, through the already private loopback listener.
func (h *Host) BindOwnerUpdateGate(capability []byte) error {
	if len(capability) != 32 || h.updateGate == nil {
		return ErrHostInvalid
	}
	mux, ok := h.handler.(*http.ServeMux)
	if !ok {
		return ErrHostInvalid
	}
	token := append([]byte(nil), capability...)
	mux.HandleFunc("/v1/local/runtime-update-gate", func(w http.ResponseWriter, r *http.Request) {
		raw, err := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Paperboat-Owner-Capability"))
		if r.Method != "POST" || err != nil || subtle.ConstantTimeCompare(raw, token) != 1 {
			http.Error(w, "unavailable", http.StatusForbidden)
			return
		}
		var request hostdproto.UpdateGateRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&request) != nil || request.Validate() != nil {
			http.Error(w, "invalid request", 400)
			return
		}
		result, err := h.updateGate.HandleUpdateGate(r.Context(), request)
		if errors.Is(err, hostdproto.ErrUpdateGateDrainTimeout) {
			http.Error(w, "open file transfers", http.StatusConflict)
			return
		}
		if err != nil {
			http.Error(w, "update gate unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	})
	mux.HandleFunc(ownerOpenSSHPath, func(w http.ResponseWriter, r *http.Request) {
		raw, err := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Paperboat-Owner-Capability"))
		if r.Method != "GET" || err != nil || subtle.ConstantTimeCompare(raw, token) != 1 {
			http.Error(w, "unavailable", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ownerOpenSSH{SSH: h.OpenSSHStreams(), Transfers: h.activeTransfers()})
	})
	mux.HandleFunc(ownerWhoisPath, ownerWhoisHandler(token))
	mux.HandleFunc(ownerDiagnosticsPath, ownerDiagnosticsHandler(token))
	return nil
}

// ownerOpenSSHPath reports the managed SSH connections the worker bridges itself and the file transfers it serves,
// so an update can wait while one is open (GET /v1/local/busy).
const ownerOpenSSHPath = "/v1/local/runtime-open-ssh"

type ownerOpenSSH struct {
	SSH       int `json:"ssh"`
	Transfers int `json:"transfers"`
}

// ownerWhoisPath tells who an open private connection to an app belongs to (pb whois).
const ownerWhoisPath = "/v1/local/runtime-whois"

func ownerWhoisHandler(token []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, err := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Paperboat-Owner-Capability"))
		if r.Method != "GET" || err != nil || subtle.ConstantTimeCompare(raw, token) != 1 {
			http.Error(w, "unavailable", http.StatusForbidden)
			return
		}
		address, err := netip.ParseAddrPort(r.URL.Query().Get("address"))
		if err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		who, _ := appidentity.Lookup(r.URL.Query().Get("network"), address)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(who)
	}
}

// ownerDiagnosticsPath gives hostd the worker's sanitized profiles and drop counts for a support bundle.
const ownerDiagnosticsPath = "/v1/local/runtime-diagnostics"

func ownerDiagnosticsHandler(token []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, err := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Paperboat-Owner-Capability"))
		if r.Method != "GET" || err != nil || subtle.ConstantTimeCompare(raw, token) != 1 {
			http.Error(w, "unavailable", http.StatusForbidden)
			return
		}
		item := r.URL.Query().Get("item")
		if !procdiag.ValidItem(item) {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		answer, err := procdiag.Local(item)
		if err != nil {
			http.Error(w, "diagnostics unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}
}
