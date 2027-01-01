package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/recordings"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	shared "github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// A workspace's own bucket (shared/teambucket): a team's owners and admins, or on a server without plans a person for
// their own, configure it.
func registerTeamBucketRoutes(mux *http.ServeMux, s *teambucket.Service, read, write func(http.Handler) http.Handler) {
	mux.Handle("GET /v1/teams/{team_id}/bucket", read(teamBucket(s, "get")))
	mux.Handle("PUT /v1/teams/{team_id}/bucket", write(teamBucket(s, "put")))
	mux.Handle("DELETE /v1/teams/{team_id}/bucket", write(teamBucket(s, "delete")))
	if s.PersonalBuckets() {
		mux.Handle("GET /v1/me/bucket", read(personalBucket(s, "get")))
		mux.Handle("PUT /v1/me/bucket", write(personalBucket(s, "put")))
		mux.Handle("DELETE /v1/me/bucket", write(personalBucket(s, "delete")))
	}
}

// personalBucket serves the caller's own bucket, to a signed-in person only: an API token or an agent is held to one
// workspace's machines and may not move where a person's files go.
func personalBucket(s *teambucket.Service, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		p, _ := principalFromContext(r.Context())
		if _, pinned := workspace.Pinned(r.Context()); pinned || p.APIToken != nil || p.MCP {
			writeError(w, r, http.StatusForbidden, "forbidden", "Only the signed-in person can manage their own bucket.")
			return
		}
		limitEnvironmentJSON(w, r, 16<<10)
		var out any
		var err error
		switch action {
		case "get":
			out, err = s.GetPersonal(r.Context(), account)
		case "put":
			var in shared.Input
			if !decodeStrictJSON(w, r, &in) {
				return
			}
			out, err = s.PutPersonal(r.Context(), account, in)
		case "delete":
			if err = s.DeletePersonal(r.Context(), account); err == nil {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		if action == "get" && errors.Is(err, teambucket.ErrNotFound) {
			writeJSON(w, http.StatusOK, SuccessResponse{Data: nil})
			return
		}
		if errors.Is(err, teambucket.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "no_bucket", "You have no bucket of your own.")
			return
		}
		writeBucketResult(w, r, out, err)
	}
}

func teamBucket(s *teambucket.Service, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		limitEnvironmentJSON(w, r, 16<<10)
		team := r.PathValue("team_id")
		var out any
		var err error
		switch action {
		case "get":
			out, err = s.Get(r.Context(), account, team)
		case "put":
			var in shared.Input
			if !decodeStrictJSON(w, r, &in) {
				return
			}
			out, err = s.Put(r.Context(), account, team, in)
		case "delete":
			err = s.Delete(r.Context(), account, team)
			out = map[string]bool{"removed": err == nil}
		}
		if action == "get" && errors.Is(err, teambucket.ErrNotFound) {
			writeJSON(w, http.StatusOK, SuccessResponse{Data: nil})
			return
		}
		if errors.Is(err, teambucket.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "bucket_not_configured", "This team has no bucket.")
			return
		}
		writeBucketResult(w, r, out, err)
	}
}

func writeBucketResult(w http.ResponseWriter, r *http.Request, out any, err error) {
	var probe *teambucket.ProbeError
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
	case writeConfirmEmailFirst(w, r, err):
	case errors.As(err, &probe):
		writeError(w, r, http.StatusUnprocessableEntity, "bucket_check_failed", "The bucket was not saved: "+probe.Error()+".")
	case errors.Is(err, secrets.ErrAddressChanged):
		writeError(w, r, http.StatusBadRequest, "secret_required", "Enter the password or secret again: the stored one is only used at the address it was saved for.")
	case errors.Is(err, shared.ErrInvalid):
		writeError(w, r, http.StatusBadRequest, "invalid_team_bucket", err.Error())
	case errors.Is(err, teambucket.ErrForbidden):
		writeError(w, r, http.StatusForbidden, "forbidden", teambucket.ErrForbidden.Error())
	case errors.Is(err, teambucket.ErrInUse):
		writeError(w, r, http.StatusConflict, "bucket_has_pending_files", teambucket.ErrInUse.Error())
	case errors.Is(err, teambucket.ErrNeedsTeam):
		writeError(w, r, http.StatusConflict, "team_plan_required", "The team bucket is part of the Team plan. Upgrade in Billing to turn it on.")
	default:
		writeError(w, r, http.StatusServiceUnavailable, "team_bucket_unavailable", "The bucket is unavailable. Try again.", err)
	}
}

// registerMachineArchiveRoutes: a machine asks for upload URLs for its closed recording segments and reports how many
// are in the bucket, with its runtime credential and proof like the audit backlog.
func registerMachineArchiveRoutes(mux *http.ServeMux, identities machineRequestVerifier, s *recordings.Service) {
	mux.HandleFunc("POST /v1/machine/recordings/{recording_id}/upload-urls", machineArchive(identities, s, "upload"))
	mux.HandleFunc("POST /v1/machine/recordings/{recording_id}/archived", machineArchive(identities, s, "archived"))
}

func machineArchive(identities machineRequestVerifier, s *recordings.Service, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		body, err := io.ReadAll(io.LimitReader(r.Body, 16<<10+1))
		proof, perr := base64url.Decode(r.Header.Get("X-Paperboat-Machine-Proof"))
		if err != nil || len(body) > 16<<10 || perr != nil || len(proof) == 0 || identities == nil {
			writeError(w, r, 401, "unauthenticated", "Current signed runtime identity is required.")
			return
		}
		identity, err := identities.VerifyMachineRequest(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), proof, r.Method, r.URL.Path, body)
		if err != nil {
			writeMachineProofFailure(w, r, err, "unauthenticated", "Current signed runtime identity is required.")
			return
		}
		id := r.PathValue("recording_id")
		var out any
		switch action {
		case "upload":
			var in shared.UploadRequest
			if !strictBody(body, &in) {
				writeError(w, r, 400, "invalid_request", "The upload request is not valid.")
				return
			}
			out, err = s.UploadURLs(r.Context(), identity.MachineID, id, in)
		case "archived":
			var in shared.ArchivedRequest
			if !strictBody(body, &in) {
				writeError(w, r, 400, "invalid_request", "The archive report is not valid.")
				return
			}
			err = s.Archived(r.Context(), identity.MachineID, id, in.Segments)
			out = map[string]bool{"recorded": err == nil}
		}
		writeMachineArchiveResult(w, r, out, err)
	}
}

func strictBody(body []byte, into any) bool {
	d := json.NewDecoder(bytes.NewReader(body))
	return d.Decode(into) == nil && d.Decode(&struct{}{}) == io.EOF
}

func writeMachineArchiveResult(w http.ResponseWriter, r *http.Request, out any, err error) {
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
	case errors.Is(err, recordings.ErrNoBucket):
		writeError(w, r, http.StatusConflict, "bucket_not_configured", "There is no bucket for recordings.")
	case errors.Is(err, recordings.ErrRestart):
		writeError(w, r, http.StatusConflict, shared.CodeRestart, "The file storage changed. The recording is copied again from its start.")
	case errors.Is(err, recordings.ErrPersonal):
		writeError(w, r, http.StatusConflict, shared.CodePersonal, "A personal recording stays on its machine.")
	case errors.Is(err, recordings.ErrNotFound), errors.Is(err, recordings.ErrDeleted):
		writeError(w, r, http.StatusNotFound, "recording_not_found", "This recording is not known for this machine.")
	case errors.Is(err, recordings.ErrInvalid):
		writeError(w, r, http.StatusBadRequest, "invalid_request", "The request is not valid.")
	default:
		writeError(w, r, http.StatusServiceUnavailable, "recordings_unavailable", "Recording archive is unavailable; retry.", err)
	}
}
