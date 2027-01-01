package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/machinelatency"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

type machineLatencyService interface {
	SaveRelays(context.Context, string, string, []machinelatency.RelaySample) error
	List(context.Context, string) ([]machinelatency.Item, error)
	RelaysSilentSince(context.Context, string) (time.Time, error)
	RelaysMissing(context.Context, string) (string, error)
}

type machineLookup interface {
	Get(context.Context, string, string) (usermachines.UserMachine, error)
}

// machineLatencyList shows what the machine measured to the edges and relays it can use.
func machineLatencyList(machines machineLookup, latency machineLatencyService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		machine, err := machines.Get(r.Context(), p.User.ID, r.PathValue("machine_id"))
		if errors.Is(err, usermachines.ErrNotFound) || err == nil && machine.Reach != nil {
			writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
			return
		}
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		items, err := latency.List(r.Context(), machine.ID)
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		since, err := latency.RelaysSilentSince(r.Context(), machine.ID)
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		data := map[string]any{"items": items}
		if !since.IsZero() {
			data["relays_silent_since"] = since
		} else if !slices.ContainsFunc(items, func(item machinelatency.Item) bool { return item.Role == "relay" }) {
			if data["relays_missing"], err = latency.RelaysMissing(r.Context(), machine.ID); err != nil {
				writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
				return
			}
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: data})
	}
}

// maxRelayLatencyBody bounds one relay report, from a daemon or a machine.
const maxRelayLatencyBody = 16 << 10

// runtimeRelayLatency serves POST /v1/runtime-relay-latency from the machine itself, which reports for no other:
// a machine with no person signed in has no daemon that could.
func runtimeRelayLatency(identities machineRequestVerifier, latency machineLatencyService, limiter *ratelimit.Limiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		claims, body, ok := verifyRuntimeClaims(w, r, identities, maxRelayLatencyBody)
		if !ok || machineLimited(w, r, limiter, claims.MachineID, "This machine reports too often. Retry after the delay.") {
			return
		}
		var in struct {
			Relays []machinelatency.RelaySample `json:"relays"`
		}
		decoder := json.NewDecoder(bytes.NewReader(body))
		if decoder.Decode(&in) != nil || decoder.Decode(&struct{}{}) != io.EOF {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Send the relay measurements as JSON.")
			return
		}
		saveRelayLatency(w, r, latency, claims.UserID, claims.MachineID, in.Relays)
	}
}

func saveRelayLatency(w http.ResponseWriter, r *http.Request, latency machineLatencyService, account, machine string, relays []machinelatency.RelaySample) {
	if err := latency.SaveRelays(r.Context(), account, machine, relays); err != nil {
		if errors.Is(err, machinelatency.ErrInvalid) {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Report up to 64 relays this account can use, with a time from 0 to 10000 ms; an empty list when none answers.")
			return
		}
		writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// machineLatencyReport stores a machine's relay measurements, sent by its signed-in daemon. Edge
// measurements travel on the machine's runtime attachment instead, where the server can check them
// against the candidates it issued.
func machineLatencyReport(machines machineLookup, latency machineLatencyService) http.HandlerFunc {
	type request struct {
		Relays []machinelatency.RelaySample `json:"relays"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		var in request
		decoder := json.NewDecoder(io.LimitReader(r.Body, maxRelayLatencyBody))
		if decoder.Decode(&in) != nil || decoder.Decode(&struct{}{}) != io.EOF {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Send the relay measurements as JSON.")
			return
		}
		machine := r.PathValue("machine_id")
		// A daemon signed in with a scoped API token manages nothing and may see nothing of the machine it runs on; it
		// still reports for that one, which its session was bound to when it signed in.
		if own := auth.ScopedToken(r.Context()).Valid && p.Client != nil && p.Client.MachineID != "" && p.Client.MachineID == machine; !own {
			found, err := machines.Get(r.Context(), p.User.ID, machine)
			if errors.Is(err, usermachines.ErrNotFound) {
				writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
				return
			}
			if err != nil {
				writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
				return
			}
			if !found.CanManage {
				writeError(w, r, http.StatusForbidden, "forbidden", "This account cannot report for that machine.")
				return
			}
		}
		saveRelayLatency(w, r, latency, p.User.ID, machine, in.Relays)
	}
}
