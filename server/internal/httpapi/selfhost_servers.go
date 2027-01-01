package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// The servers of a workspace's own regions (console only, like its regions) and the nodes for everyone (admin panel), and the two requests pbh makes about them: Join with the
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
		list := strings.HasPrefix(r.Pattern, "GET ") && strings.HasSuffix(r.Pattern, "/servers") // the one that is paged
		for key, values := range q {
			// An operator's are the nodes for everyone: a scope that is ignored would show ours as somebody else's.
			scoped := (key == "scope_kind" || key == "scope_id") && !strings.HasPrefix(r.URL.Path, "/v1/admin/")
			if !scoped && !(list && (key == "limit" || key == "offset")) || len(values) != 1 {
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

// serverRoutes is where the routes of servers and install lines are served: for the owner of a workspace's own servers, or for an
// operator and the nodes for everyone. read and write let the right people through.
type serverRoutes struct {
	prefix      string
	operator    bool
	read, write func(http.Handler) http.Handler
}

// registerServers adds the routes. installer is the address the install script is served from, version the pbh release a node takes
// ("": the newest), and api the address pbh joins through.
func (h *SelfhostHandlers) registerServers(mux *http.ServeMux, at serverRoutes, installer, version, api string) {
	if version != "" {
		version = "PB_VERSION=" + version + " "
	}
	read := func(pattern string, run http.Handler) { mux.Handle("GET "+at.prefix+pattern, at.read(run)) }
	write := func(method, pattern string, run http.Handler) {
		mux.Handle(method+" "+at.prefix+pattern, at.write(run))
	}
	one := func(run func(r *http.Request, actor string, scope selfhost.Scope, id string) (selfhost.Server, error)) http.Handler {
		return h.serverRoute(200, func(_ http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
			v, err := run(r, actor, scope, r.PathValue("serverID"))
			return h.markServer(r, v), err
		})
	}
	read("/servers", h.serverRoute(200, func(_ http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		limit, limitErr := paging.Limit(r.URL.Query())
		offset, offsetErr := paging.Offset(r.URL.Query())
		if limitErr != nil || offsetErr != nil {
			return nil, selfhost.ErrInvalid
		}
		list, err := h.Service.ListServers(r.Context(), actor, scope, at.operator, limit, offset)
		for i := range list.Items {
			list.Items[i] = h.markServer(r, list.Items[i])
		}
		return list, err
	}))
	read("/servers/{serverID}", one(func(r *http.Request, actor string, scope selfhost.Scope, id string) (selfhost.Server, error) {
		return h.Service.GetServer(r.Context(), actor, scope, id, at.operator)
	}))
	write("PATCH", "/servers/{serverID}", h.serverRoute(200, func(w http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		var change selfhost.ServerChange
		body, err := selfhostRead(w, r)
		if err == nil {
			err = selfhostDecodeStrict(body, &change)
		}
		if err != nil {
			return nil, err
		}
		v, err := h.Service.ChangeServer(r.Context(), actor, scope, r.PathValue("serverID"), change, at.operator)
		return h.markServer(r, v), err
	}))
	write("DELETE", "/servers/{serverID}", h.serverRoute(200, func(_ http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		return map[string]any{}, h.Service.RemoveServer(r.Context(), actor, scope, r.PathValue("serverID"), at.operator)
	}))
	write("POST", "/servers/{serverID}/update", one(func(r *http.Request, actor string, scope selfhost.Scope, id string) (selfhost.Server, error) {
		if _, err := h.Service.GetServer(r.Context(), actor, scope, id, at.operator); err != nil {
			return selfhost.Server{}, err // who may not is told so, whether or not there is a release
		}
		floor := h.Floors["edge"]
		if floor == nil {
			return selfhost.Server{}, selfhost.ErrUpdateUnavailable
		}
		target, err := floor.Latest()
		if err != nil {
			return selfhost.Server{}, err
		}
		return h.Service.UpdateServer(r.Context(), actor, scope, id, target, at.operator)
	}))
	write("POST", "/servers/{serverID}/port-check", h.limitPortChecks(one(func(r *http.Request, actor string, scope selfhost.Scope, id string) (selfhost.Server, error) {
		return h.Service.CheckServerPorts(r.Context(), actor, scope, id, at.operator)
	})))
	write("POST", "/joins", h.serverRoute(201, func(w http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		var in struct {
			Region string `json:"region"`
			NodeID string `json:"node_id"`
			Name   string `json:"name"`
		}
		body, err := selfhostRead(w, r)
		if err == nil {
			err = selfhostDecodeStrict(body, &in)
		}
		if err != nil {
			return nil, err
		}
		join, token, err := h.Service.CreateJoin(r.Context(), actor, scope, in.Region, in.NodeID, in.Name, at.operator)
		// The token is in the environment: a command line can be read by everyone on the server.
		return struct {
			selfhost.Join
			Command string `json:"command"`
		}{join, "curl -fsSL " + installer + " | " + version + "PAPERBOAT_JOIN=" + token + " sh -s -- --api " + api}, err
	}))
	read("/joins/{joinID}", h.serverRoute(200, func(_ http.ResponseWriter, r *http.Request, actor string, _ selfhost.Scope) (any, error) {
		return h.Service.GetJoin(r.Context(), actor, r.PathValue("joinID"), at.operator)
	}))
	// What a server's firewall must let in, before there is a server.
	read("/ports", h.serverRoute(200, func(http.ResponseWriter, *http.Request, string, selfhost.Scope) (any, error) {
		return edgeports.ServerPorts(true, true), nil
	}))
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
// added (JoinServer), and a machine that is a node already sends its runtime credential instead (JoinNode,
// or CheckNode to only ask). The token is only ever in the body, which nothing logs.
func (h *SelfhostHandlers) Join(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var in struct {
		Token   string `json:"token"`
		Address string `json:"address"`
		Code    string `json:"code"`
		Check   bool   `json:"check"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in) != nil || in.Token == "" || (in.Address == "") != (in.Code == "") {
		writeError(w, r, 400, "invalid_request", "Send the token of an install command, and with it the address and code of the server or neither.")
		return
	}
	if credential, ok := bearerToken(r); ok && in.Address == "" {
		use := h.Service.JoinNode
		if in.Check {
			use = h.Service.CheckNode
		}
		if err := use(r.Context(), in.Token, credential); err != nil {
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
