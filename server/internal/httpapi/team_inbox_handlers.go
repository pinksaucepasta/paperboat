package httpapi

import (
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
)

func teamInboxError(w http.ResponseWriter, r *http.Request, err error) {
	var limit *teaminbox.ManifestLimitError
	var large *teaminbox.HeldTooLargeError
	switch {
	case errors.As(err, &large):
		writeErrorDetails(w, r, http.StatusConflict, "transfer_too_large", large.Error(), map[string]any{"total_bytes": large.TotalBytes, "max_bytes": large.MaxBytes})
	case errors.As(err, &limit):
		writeErrorDetails(w, r, http.StatusRequestEntityTooLarge, "file_transfer_limit_exceeded", limit.Error(), map[string]any{"max_batch_files": limit.MaxBatchFiles})
	case errors.Is(err, teaminbox.ErrInvalid):
		writeError(w, r, http.StatusBadRequest, "invalid_team_inbox_request", "The Team Inbox request is invalid.")
	case expectedHTTPErrorOnly(err, teams.ErrSSORequired):
		writeWorkspaceError(w, r, workspace.ErrSSORequired)
	case errors.Is(err, auth.ErrOutsideTokenScope):
		writeError(w, r, http.StatusForbidden, "outside_token_scope", "The API token does not allow this file transfer.")
	case errors.Is(err, teaminbox.ErrForbidden):
		writeError(w, r, http.StatusForbidden, "team_inbox_forbidden", "The file grant does not authorize this transfer.")
	case errors.Is(err, teaminbox.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "team_inbox_request_not_found", "The Team Inbox request was not found.")
	case errors.Is(err, teaminbox.ErrPending):
		writeError(w, r, http.StatusConflict, "team_inbox_pending", "The recipient has not approved this transfer yet.")
	case errors.Is(err, teaminbox.ErrDeclined):
		writeError(w, r, http.StatusConflict, "team_inbox_declined", "The recipient declined this transfer.")
	case errors.Is(err, teaminbox.ErrExpired):
		writeError(w, r, http.StatusGone, "team_inbox_expired", "The transfer request expired.")
	case errors.Is(err, teaminbox.ErrRevoked):
		writeError(w, r, http.StatusForbidden, "team_inbox_revoked", "Team access for this transfer was revoked.")
	case errors.Is(err, teaminbox.ErrRestart):
		writeError(w, r, http.StatusConflict, teambucket.CodeRestart, "The file storage changed during the upload. Send the files again.")
	case errors.Is(err, teaminbox.ErrSendModeChanged):
		writeError(w, r, http.StatusConflict, "send_mode_changed", "How the recipient's team receives files changed. Check the send mode and retry.")
	case errors.Is(err, teaminbox.ErrConflict):
		writeError(w, r, http.StatusConflict, "team_inbox_conflict", "The Team Inbox request changed; refresh its status.")
	case errors.Is(err, teaminbox.ErrLimit):
		writeError(w, r, http.StatusTooManyRequests, "team_inbox_limit", "The recipient has too many pending transfer requests.")
	case errors.Is(err, teaminbox.ErrHoldRefused):
		writeError(w, r, http.StatusConflict, "team_inbox_recipient_offline", holdRefusedText)
	case errors.Is(err, teaminbox.ErrHolder):
		writeError(w, r, http.StatusConflict, "holder_unavailable", "That machine cannot hold the files: it must be online, receive files from you, and be signed in to pb by somebody who may send files to the destination.")
	case errors.Is(err, teaminbox.ErrNoKey):
		writeError(w, r, http.StatusConflict, "receiver_key_missing", "Files can't wait for this computer yet: it has not registered the key they are encrypted for. It does that when Paperboat starts there. Send again then.")
	case errors.Is(err, teaminbox.ErrNoStorage):
		writeError(w, r, http.StatusConflict, "team_inbox_recipient_offline", "The recipient's machine is offline. "+teamStorageHint)
	case errors.Is(err, teaminbox.ErrOffline):
		writeError(w, r, http.StatusConflict, "team_inbox_recipient_offline", "The recipient's machine is offline or does not receive files. Retry when it is online.")
	default:
		writeError(w, r, http.StatusServiceUnavailable, "team_inbox_unavailable", "Team Inbox is temporarily unavailable.", err)
	}
}

// holdRefusedText names the policy key that keeps a machine from holding files for an offline computer.
const holdRefusedText = "The destination machine is offline, and your team’s access rules don’t allow this machine to hold files for it. Try again when it is online."

// teamStorageHint is what a sender can do about a teammate's offline machine.
const teamStorageHint = "Retry when it is online, or ask a team owner or admin to connect storage for the team: files then wait there for up to 30 days."

// registerTeamInboxRoutes adds the inbox's routes. ownRead and ownWrite ask for no workspace: one's own setting, and taking
// one's own send back, wait for no team's SSO sign-in.
func registerTeamInboxRoutes(mux *http.ServeMux, service *teaminbox.Service, read, write, ownRead, ownWrite func(http.Handler) http.Handler) {
	registerStoredSenderRoutes(mux, service, read, write)
	principal := func(w http.ResponseWriter, r *http.Request) (string, bool) { return vaultScopePrincipal(w, r) }
	mux.Handle("GET /v1/team-inbox/policy", ownRead(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, ok := principal(w, r)
		if !ok {
			return
		}
		out, err := service.Policy(r.Context(), account)
		if err != nil {
			teamInboxError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
	})))
	mux.Handle("PUT /v1/team-inbox/policy", ownWrite(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, ok := principal(w, r)
		if !ok {
			return
		}
		limitEnvironmentJSON(w, r, 4096)
		var in struct {
			Acceptance         string `json:"acceptance"`
			ReceiptEmail       bool   `json:"receipt_email"`
			ExpectedGeneration uint64 `json:"expected_generation"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		out, err := service.SetPolicy(r.Context(), account, teaminbox.Policy{Acceptance: in.Acceptance, ReceiptEmail: in.ReceiptEmail}, in.ExpectedGeneration)
		if err != nil {
			teamInboxError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
	})))
	mux.Handle("GET /v1/team-inbox/requests", read(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, ok := principal(w, r)
		if !ok {
			return
		}
		query, valid := readInventoryQuery(w, r, []string{"pending", "approved", "rejected", "revoked", "expired", "completed", "consumed", "transfer"}, false)
		if !valid {
			return
		}
		out, total, err := service.Inventory(r.Context(), account, query.Q, query.State, query.Owner, query.Limit, query.Offset)
		if err != nil {
			teamInboxError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: paging.ByOffset(out.Requests, query.Limit, query.Offset, total)})
	})))
	mux.Handle("GET /v1/team-inbox/send-mode", read(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, ok := principal(w, r)
		if !ok {
			return
		}
		destination := r.URL.Query().Get("destination_machine_id")
		r = withSSONamed(r, account, usermachines.SSOSubject{Machine: destination})
		mode, err := service.SendMode(r.Context(), account, r.URL.Query().Get("source_machine_id"), destination, r.URL.Query().Get("holder_machine_id"))
		if err != nil {
			teamInboxError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: mode})
	})))
	mux.Handle("GET /v1/team-inbox/holders", read(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, ok := principal(w, r)
		if !ok {
			return
		}
		destination := r.URL.Query().Get("destination_machine_id")
		r = withSSONamed(r, account, usermachines.SSOSubject{Machine: destination})
		holders, err := service.Holders(r.Context(), account, r.URL.Query().Get("source_machine_id"), destination)
		if err != nil {
			teamInboxError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: holders})
	})))
	mux.Handle("POST /v1/team-inbox/requests/{request_id}/cancel", ownWrite(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, ok := principal(w, r)
		if !ok {
			return
		}
		out, err := service.CancelStored(r.Context(), account, r.PathValue("request_id"))
		if err != nil {
			teamInboxError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
	})))
	mux.Handle("POST /v1/team-inbox/requests", write(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, ok := principal(w, r)
		if !ok {
			return
		}
		limitEnvironmentJSON(w, r, teaminbox.MaximumRequestBytes)
		var in struct {
			RequestID            string            `json:"request_id"`
			OperationID          string            `json:"operation_id"`
			SourceMachineID      string            `json:"source_machine_id"`
			DestinationMachineID string            `json:"destination_machine_id"`
			HolderMachineID      string            `json:"holder_machine_id"`
			BatchID              string            `json:"batch_id"`
			SealedManifest       []byte            `json:"sealed_manifest"`
			SealedKeys           map[string][]byte `json:"sealed_keys"`
			WriterPublic         []byte            `json:"writer_public"`
			FileCount            int               `json:"file_count"`
			TotalBytes           int64             `json:"total_bytes"`
			ExpiresAt            time.Time         `json:"expires_at"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		r = withSSONamed(r, account, usermachines.SSOSubject{Machine: in.DestinationMachineID})
		out, err := service.Create(r.Context(), teaminbox.RequestInput{HolderMachineID: in.HolderMachineID, RequestID: in.RequestID, OperationID: in.OperationID, SenderAccount: account, SourceMachineID: in.SourceMachineID, DestinationMachineID: in.DestinationMachineID, BatchID: in.BatchID, SealedManifest: in.SealedManifest, SealedKeys: in.SealedKeys, WriterPublic: in.WriterPublic, FileCount: in.FileCount, TotalBytes: in.TotalBytes, ExpiresAt: in.ExpiresAt})
		if err != nil {
			teamInboxError(w, r, err)
			return
		}
		writeJSON(w, http.StatusCreated, SuccessResponse{Data: out})
	})))
	mux.Handle("GET /v1/team-inbox/requests/{request_id}", read(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, ok := principal(w, r)
		if !ok {
			return
		}
		out, err := service.Get(r.Context(), account, r.PathValue("request_id"))
		if err != nil {
			teamInboxError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
	})))
	for action, decision := range map[string]string{"approve": "approved", "decline": "declined"} {
		decision := decision
		mux.Handle("POST /v1/team-inbox/requests/{request_id}/"+action, write(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			account, ok := principal(w, r)
			if !ok {
				return
			}
			limitEnvironmentJSON(w, r, 1024)
			var in struct {
				ExpectedGeneration uint64 `json:"expected_generation"`
				MachineID          string `json:"machine_id"`
			}
			if !decodeStrictJSON(w, r, &in) {
				return
			}
			out, err := service.Decide(r.Context(), account, r.PathValue("request_id"), decision, in.ExpectedGeneration, in.MachineID)
			if err != nil {
				teamInboxError(w, r, err)
				return
			}
			writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
		})))
	}
	mux.Handle("POST /v1/team-inbox/requests/{request_id}/complete", write(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, ok := principal(w, r)
		if !ok {
			return
		}
		limitEnvironmentJSON(w, r, 1024)
		var in struct {
			ManifestDigest string `json:"manifest_digest"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		request, err := service.Get(r.Context(), account, r.PathValue("request_id"))
		if err != nil {
			teamInboxError(w, r, err)
			return
		}
		out, err := service.Complete(r.Context(), request.RecipientAccount, request.RequestID, in.ManifestDigest)
		if err != nil {
			teamInboxError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
	})))
	// The sender's transfer progress (PLAN 3b): mode, state, pause reason and committed bytes.
	mux.Handle("POST /v1/team-inbox/requests/{request_id}/progress", write(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, ok := principal(w, r)
		if !ok {
			return
		}
		limitEnvironmentJSON(w, r, 1024)
		var in teaminbox.Progress
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		out, err := service.ReportProgress(r.Context(), account, r.PathValue("request_id"), in)
		if err != nil {
			teamInboxError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
	})))
}
