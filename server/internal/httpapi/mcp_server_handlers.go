package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/pinksaucepasta/paperboat/server/internal/mcpservers"
)

func mcpServerList(service *mcpservers.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Sign in to list MCP servers.")
			return
		}
		query := r.URL.Query()
		limit := 50
		if raw := query.Get("limit"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil {
				writeError(w, r, http.StatusBadRequest, "invalid_request", "limit must be a number from 1 to 200.")
				return
			}
			limit = parsed
		}
		page, err := service.List(r.Context(), p.User.ID, mcpservers.ListRequest{Q: query.Get("q"), MachineID: query.Get("machine_id"), Cursor: query.Get("cursor"), Limit: limit})
		if err != nil {
			writeMCPServerError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: page})
	}
}

func mcpServerGet(service *mcpservers.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Sign in to read this MCP server.")
			return
		}
		server, err := service.Get(r.Context(), p.User.ID, r.PathValue("id"))
		if err != nil {
			writeMCPServerError(w, r, err)
			return
		}
		w.Header().Set("ETag", server.ETag)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: server})
	}
}

// mcpServerPatch changes the tool allowlist: {"allowed_tools": [...]} or null for every tool. If-Match is required.
func mcpServerPatch(service *mcpservers.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Sign in to change this MCP server.")
			return
		}
		ifMatch := r.Header.Get("If-Match")
		if ifMatch == "" {
			writeError(w, r, http.StatusPreconditionRequired, "precondition_required", "Read the MCP server first and send its ETag in If-Match.")
			return
		}
		body, ok := readTunnelRequestBody(w, r)
		if !ok {
			return
		}
		// A map keeps "allowed_tools": null (every tool) apart from a missing field.
		var document map[string]json.RawMessage
		raw, present := json.RawMessage(nil), false
		if decodeTunnelJSON(body, &document) && len(document) == 1 {
			raw, present = document["allowed_tools"]
		}
		var tools []string
		if !present || json.Unmarshal(raw, &tools) != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", `Send {"allowed_tools": ["tool", ...]} or {"allowed_tools": null} for every tool.`)
			return
		}
		if string(raw) != "null" && tools == nil {
			tools = []string{}
		}
		server, err := service.SetTools(r.Context(), p.User.ID, r.PathValue("id"), ifMatch, tools)
		if err != nil {
			writeMCPServerError(w, r, err)
			return
		}
		w.Header().Set("ETag", server.ETag)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: server})
	}
}

func writeMCPServerError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, mcpservers.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", "No MCP server with that ID that you can use.")
	case errors.Is(err, mcpservers.ErrForbidden):
		writeError(w, r, http.StatusForbidden, "forbidden", "Only someone who manages this MCP server can change it.")
	case errors.Is(err, mcpservers.ErrPrecondition):
		writeError(w, r, http.StatusPreconditionFailed, "precondition_failed", "The MCP server changed since you read it. Read it again and retry.")
	case errors.Is(err, mcpservers.ErrInvalid):
		writeError(w, r, http.StatusBadRequest, "invalid_request", "The request is invalid: check limit, cursor and tool names (1-128 printable characters, at most 256).", err)
	default:
		writeError(w, r, http.StatusInternalServerError, "internal_error", "Couldn't read MCP servers. Try again.", err)
	}
}
