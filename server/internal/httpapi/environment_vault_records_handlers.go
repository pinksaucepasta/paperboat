package httpapi

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"net/http"
	"strconv"

	"github.com/pinksaucepasta/paperboat/server/internal/environment"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

type environmentVaultRecordsAPI interface {
	PutVaultRecords(context.Context, string, environment.VaultLayerCoordinate, environment.VaultRecordsPut) (environment.VaultRecordsWritten, error)
	ListVaultRecords(context.Context, string, environment.VaultLayerCoordinate, environment.VaultRecordsQuery) (environment.VaultRecordsPage, error)
	GetVaultRecord(context.Context, string, environment.VaultLayerCoordinate, string) (environment.VaultRecordState, error)
	ListVaultWorkspaceRecords(context.Context, string, string, string, int) (environment.VaultWorkspaceRecords, error)
	ListVaultHostRecords(context.Context, string, string, string, string, environment.VaultLayerCoordinate, environment.VaultRecordsQuery) (environment.VaultRecordsPage, error)
}

func writeVaultRecordResult(w http.ResponseWriter, r *http.Request, out any, err error) {
	if errors.Is(err, environment.ErrVaultRecordCursorExpired) {
		writeError(w, r, http.StatusConflict, "record_snapshot_required", "Encrypted ENV history changed or the snapshot expired. Fetch a new complete snapshot before applying changes.")
		return
	}
	if errors.Is(err, environment.ErrLimitExceeded) {
		writeError(w, r, http.StatusConflict, "record_capacity_exceeded", fmt.Sprintf("One place holds up to %d KiB of names and values, and this would be more. Nothing was changed. Remove a variable or shorten a value, then try again.", vaultprotocol.MaximumScopeBytes>>10))
		return
	}
	writeVaultScopeResult(w, r, out, err)
}
func vaultRecordQuery(w http.ResponseWriter, r *http.Request) (environment.VaultRecordsQuery, bool) {
	q := environment.VaultRecordsQuery{}
	values := r.URL.Query()
	for key, v := range values {
		if len(v) != 1 {
			writeError(w, r, 400, "invalid_record_query", "Use one value for each record query field.")
			return q, false
		}
		switch key {
		case "workspace", "workspace_id", "machine_id", "owner_kind", "owner_id", "source_machine_id", "actor_account_id", "limit", "after_sequence", "through_sequence", "cursor":
		default:
			writeError(w, r, 400, "invalid_record_query", "Unsupported record query field.")
			return q, false
		}
	}
	for _, key := range []string{"after_sequence", "through_sequence"} {
		if values.Has(key) {
			n, err := strconv.ParseUint(values.Get(key), 10, 64)
			if err != nil || n > 9007199254740991 {
				writeError(w, r, 400, "invalid_record_query", "Use a valid record sequence.")
				return q, false
			}
			if key == "after_sequence" {
				q.AfterSequence = n
			} else {
				q.ThroughSequence = &n
			}
		}
	}
	var limitErr error
	if q.Limit, limitErr = paging.Limit(values); limitErr != nil {
		writeError(w, r, 400, "invalid_record_query", fmt.Sprintf("Record page limit must be between 1 and %d.", paging.MaximumLimit))
		return q, false
	}
	q.Cursor = values.Get("cursor")
	if len(q.Cursor) > 4096 {
		writeError(w, r, 400, "invalid_record_query", "Record cursor is invalid.")
		return q, false
	}
	return q, true
}
func registerEnvironmentVaultRecordRoutes(mux *http.ServeMux, service environmentVaultRecordsAPI, verifier machineEndpointProofVerifier, read, write func(http.Handler) http.Handler) {
	handler := func(mutation, one bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			account, ok := vaultScopePrincipal(w, r)
			if !ok {
				return
			}
			ws, ok := vaultLayerWorkspace(w, r)
			if !ok {
				return
			}
			c := environment.VaultLayerCoordinate{WorkspaceID: ws, OwnerKind: r.PathValue("owner_kind"), OwnerID: r.PathValue("owner_id"), MachineID: r.URL.Query().Get("machine_id")}
			if mutation {
				if _, ok := vaultRecordQuery(w, r); !ok {
					return
				}
				release, ok := admitVaultUpload(w, r, account)
				if !ok {
					return
				}
				defer release()
				limitEnvironmentJSON(w, r, environment.MaximumVaultRecordsBodyBytes)
				var in environment.VaultRecordsPut
				if !decodeStrictJSON(w, r, &in) {
					return
				}
				out, err := service.PutVaultRecords(r.Context(), account, c, in)
				writeVaultRecordResult(w, r, out, err)
				return
			}
			q, ok := vaultRecordQuery(w, r)
			if !ok {
				return
			}
			if one {
				out, err := service.GetVaultRecord(r.Context(), account, c, r.PathValue("record_id"))
				writeVaultRecordResult(w, r, out, err)
			} else {
				out, err := service.ListVaultRecords(r.Context(), account, c, q)
				writeVaultRecordResult(w, r, out, err)
			}
		}
	}
	mux.Handle("GET /v1/environment/records", read(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		ws, ok := vaultLayerWorkspace(w, r)
		if !ok {
			return
		}
		for key, values := range r.URL.Query() {
			if len(values) != 1 || key != "workspace" && key != "cursor" && key != "limit" || len(values[0]) > 4096 {
				writeError(w, r, 400, "invalid_record_query", "Use workspace, cursor and limit once each.")
				return
			}
		}
		limit, err := paging.Limit(r.URL.Query())
		if err != nil {
			writeError(w, r, 400, "invalid_record_query", "Record page limit must be between 1 and 200.")
			return
		}
		out, err := service.ListVaultWorkspaceRecords(r.Context(), account, ws, r.URL.Query().Get("cursor"), limit)
		writeVaultRecordResult(w, r, out, err)
	})))
	mux.Handle("GET /v1/environment/scopes/{owner_kind}/{owner_id}/records", read(handler(false, false)))
	mux.Handle("PUT /v1/environment/scopes/{owner_kind}/{owner_id}/records", write(handler(true, false)))
	mux.Handle("GET /v1/environment/scopes/{owner_kind}/{owner_id}/records/{record_id}", read(handler(false, true)))
	// Machine proof binds this exact GET path; query coordinates are reauthorized. Human scope reads use the
	// separate authenticated route; this route never accepts a human actor claim.
	denied := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, 401, "machine_identity_required", "A signed machine identity request is required.")
	})
	machine := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		p, ok := r.Context().Value(environmentMachinePrincipalKey{}).(environmentMachinePrincipal)
		if !ok || p.MachineID != r.PathValue("machine_id") {
			writeError(w, r, 403, "forbidden", "The machine identity does not authorize this resource.")
			return
		}
		ws, ok := vaultLayerWorkspace(w, r)
		if !ok {
			return
		}
		q, ok := vaultRecordQuery(w, r)
		if !ok {
			return
		}
		values := r.URL.Query()
		c := environment.VaultLayerCoordinate{WorkspaceID: ws, OwnerKind: values.Get("owner_kind"), OwnerID: values.Get("owner_id"), MachineID: values.Get("source_machine_id")}
		out, err := service.ListVaultHostRecords(r.Context(), p.AccountID, p.MachineID, values.Get("actor_account_id"), ws, c, q)
		writeVaultRecordResult(w, r, out, err)
	})
	mux.Handle("GET /v1/environment/layers/{machine_id}/records", environmentEnrollmentMachineOrHuman(verifier, denied, machine))
}
