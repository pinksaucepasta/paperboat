package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// The servers of a workspace's own regions (console only, like its regions), and the two requests pbh makes about them: Join with the
// token of an install line, and ServerPorts with its part of a port check.

// serverRoute answers one servers or joins request; code is the status of a success.
func (h *SelfhostHandlers) serverRoute(code int, run func(w http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := principalFromContext(r.Context())
		if !ok || principal.User.ID == "" {
			w.Header().Set("Cache-Control", "no-store")
			writeError(w, r, 401, "unauthenticated", "Sign into Paperboat.")
			return
		}
		q := r.URL.Query()
		for key, values := range q {
			if (key != "scope_kind" && key != "scope_id") || len(values) != 1 {
				selfhostError(w, r, selfhost.ErrInvalid)
				return
			}
		}
		out, err := run(w, r, principal.User.ID, selfhost.Scope{Kind: q.Get("scope_kind"), ID: q.Get("scope_id")})
		if err != nil {
			selfhostError(w, r, err)
			return
		}
		if code == http.StatusNoContent {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(code)
			return
		}
		selfhostJSON(w, code, map[string]any{"data": out})
	})
}

// markServer adds what the published releases say about the server's version.
func (h *SelfhostHandlers) markServer(r *http.Request, v selfhost.Server) selfhost.Server {
	component := "edge"
	if !v.Tunnels.On && v.Relay.On {
		component = "relay"
	}
	v.UpdateAvailable, v.UpdateRequired = controlplane.NodeUpdateState(r.Context(), h.Floors[component], component, v.Version, time.Now())
	return v
}

// registerServers adds the routes. read and write require a browser session; installer is the address the install script is served from,
// version the pbh release a node takes ("": the newest), and api the address pbh joins through.
func (h *SelfhostHandlers) registerServers(mux *http.ServeMux, read, write func(http.Handler) http.Handler, installer, version, api string) {
	if version != "" {
		version = "PB_VERSION=" + version + " "
	}
	one := func(run func(r *http.Request, actor string, scope selfhost.Scope, id string) (selfhost.Server, error)) http.Handler {
		return h.serverRoute(200, func(_ http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
			v, err := run(r, actor, scope, r.PathValue("serverID"))
			return h.markServer(r, v), err
		})
	}
	mux.Handle("GET /v1/selfhost/servers", read(h.serverRoute(200, func(_ http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		list, err := h.Service.ListServers(r.Context(), actor, scope)
		for i := range list {
			list[i] = h.markServer(r, list[i])
		}
		return list, err
	})))
	mux.Handle("GET /v1/selfhost/servers/{serverID}", read(one(func(r *http.Request, actor string, scope selfhost.Scope, id string) (selfhost.Server, error) {
		return h.Service.GetServer(r.Context(), actor, scope, id)
	})))
	mux.Handle("PATCH /v1/selfhost/servers/{serverID}", write(h.serverRoute(200, func(w http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		var change selfhost.ServerChange
		body, err := selfhostRead(w, r)
		if err == nil {
			err = selfhostDecodeStrict(body, &change)
		}
		if err != nil {
			return nil, err
		}
		v, err := h.Service.ChangeServer(r.Context(), actor, scope, r.PathValue("serverID"), change)
		return h.markServer(r, v), err
	})))
	mux.Handle("DELETE /v1/selfhost/servers/{serverID}", write(h.serverRoute(200, func(_ http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		return map[string]any{}, h.Service.RemoveServer(r.Context(), actor, scope, r.PathValue("serverID"))
	})))
	mux.Handle("POST /v1/selfhost/servers/{serverID}/update", write(one(func(r *http.Request, actor string, scope selfhost.Scope, id string) (selfhost.Server, error) {
		floor := h.Floors["edge"]
		if floor == nil {
			return selfhost.Server{}, selfhost.ErrUpdateUnavailable
		}
		target, err := floor.Latest()
		if err != nil {
			return selfhost.Server{}, err
		}
		return h.Service.UpdateServer(r.Context(), actor, scope, id, target)
	})))
	mux.Handle("POST /v1/selfhost/servers/{serverID}/port-check", write(h.limitPortChecks(one(func(r *http.Request, actor string, scope selfhost.Scope, id string) (selfhost.Server, error) {
		return h.Service.CheckServerPorts(r.Context(), actor, scope, id)
	}))))
	mux.Handle("POST /v1/selfhost/joins", write(h.serverRoute(201, func(w http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		var in struct {
			Region string `json:"region"`
			ID     string `json:"id"`
			Name   string `json:"name"`
		}
		body, err := selfhostRead(w, r)
		if err == nil {
			err = selfhostDecodeStrict(body, &in)
		}
		if err != nil {
			return nil, err
		}
		join, token, err := h.Service.CreateJoin(r.Context(), actor, scope, in.Region, in.ID, in.Name)
		// The token is in the environment: a command line can be read by everyone on the server.
		return struct {
			selfhost.Join
			Command string `json:"command"`
		}{join, "curl -fsSL " + installer + " | " + version + "PAPERBOAT_JOIN=" + token + " sh -s -- --api " + api}, err
	})))
	mux.Handle("GET /v1/selfhost/joins/{joinID}", read(h.serverRoute(200, func(_ http.ResponseWriter, r *http.Request, actor string, _ selfhost.Scope) (any, error) {
		return h.Service.GetJoin(r.Context(), actor, r.PathValue("joinID"))
	})))
	// What a server's firewall must let in, before there is a server.
	mux.Handle("GET /v1/selfhost/ports", read(h.serverRoute(200, func(http.ResponseWriter, *http.Request, string, selfhost.Scope) (any, error) {
		return edgeports.ServerPorts(true, true), nil
	})))
	h.registerShared(mux, write)
	mux.HandleFunc("POST /v1/selfhost/join", h.Join)
	mux.HandleFunc("POST /v1/selfhost/port-report", h.PortReport)
}

func (h *SelfhostHandlers) limitPortChecks(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, _ := principalFromContext(r.Context()) // per person: nobody uses up another workspace's checks
		if allowed, wait := h.PortProbeLimit.Allow("server:" + principal.User.ID + ":" + r.PathValue("serverID")); !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
			writeError(w, r, http.StatusTooManyRequests, "rate_limited", "The ports were checked a moment ago. Try again in "+strconv.Itoa(int(wait/time.Second)+1)+" seconds.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Join is pbh with the token of its install line. Without an address it asks where the server goes; with its address and claim code it is
// added (JoinServer), and a machine that is a node already sends its runtime credential instead (JoinNode). The token is only ever in the body, which nothing logs.
func (h *SelfhostHandlers) Join(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var in struct {
		Token   string `json:"token"`
		Address string `json:"address"`
		Code    string `json:"code"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in) != nil || in.Token == "" || (in.Address == "") != (in.Code == "") {
		writeError(w, r, 400, "invalid_request", "Send the token of an install line, and with it the address and code of the server or neither.")
		return
	}
	if credential, ok := bearerToken(r); ok && in.Address == "" {
		if err := h.Service.JoinNode(r.Context(), in.Token, credential); err != nil {
			selfhostError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{}})
		return
	}
	if in.Address == "" {
		target, err := h.Service.JoinTarget(r.Context(), in.Token)
		if err != nil {
			selfhostError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: target})
		return
	}
	if err := h.Service.JoinServer(r.Context(), in.Token, in.Address, in.Code); err != nil {
		selfhostError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{}})
}

// PortReport is pbh's part of a port check, with its node's runtime credential.
func (h *SelfhostHandlers) PortReport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	credential, ok := bearerToken(r)
	if !ok || len(r.Header.Values("Authorization")) != 1 {
		writeError(w, r, 401, "runtime_unauthorized", "Supply this node's runtime credential.")
		return
	}
	sum := sha256.Sum256([]byte(credential))
	if allowed, wait := h.PortProbeLimit.Allow("report:" + hex.EncodeToString(sum[:])); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "Port reports are sent too often. Retry after the delay.")
		return
	}
	var in selfhost.ReportedPorts
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in) != nil {
		writeError(w, r, 400, "invalid_request", `Send {"tcp_range": "open"|"closed", "udp_range": "open"|"closed", "firewall": <name>}.`)
		return
	}
	switch err := h.Service.ReportPorts(r.Context(), credential, in); {
	case errors.Is(err, selfhost.ErrUnauthorized):
		writeError(w, r, 401, "runtime_unauthorized", "This node's credential is no longer accepted; contact its operator.")
	case err != nil:
		selfhostError(w, r, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// joinStatus is the HTTP status of a refused join.
func joinStatus(code string) int {
	switch strings.TrimPrefix(code, "join_") {
	case "unknown":
		return http.StatusNotFound
	case "expired":
		return http.StatusGone
	case "not_allowed":
		return http.StatusForbidden
	case "unreachable":
		return http.StatusBadGateway
	}
	return http.StatusConflict
}
