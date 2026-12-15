package httpapi

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

// Sending files to a phone: the sender lists the account's phones and mints its upload into its own machine's spool;
// the phone lists what waits for it, mints its collection from that machine and forgets the delivery when done.
// Every route takes a CLI bearer; the phone's routes act only for the calling phone session.
func registerPhoneDeliveryRoutes(mux *http.ServeMux, opts Options) {
	read := func(h http.Handler) http.Handler {
		return requireBearerAuth(opts.DeviceAuth, requireScope("machines:read", requireWorkspaceSelection(opts.Workspaces, h)))
	}
	connect := func(h http.Handler) http.Handler {
		return requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", requireWorkspaceSelection(opts.Workspaces, h)))
	}
	mux.Handle("GET /v1/phones", read(phoneList(opts.Machines)))
	mux.Handle("POST /v1/phones/{phone_id}/file-transfer-descriptor", connect(phoneSendDescriptor(opts.Machines)))
	mux.Handle("GET /v1/phone-deliveries", read(phoneDeliveryList(opts.Machines)))
	mux.Handle("POST /v1/phone-deliveries/{delivery_id}/descriptor", connect(phoneDeliveryCollect(opts.Machines)))
	mux.Handle("DELETE /v1/phone-deliveries/{delivery_id}", connect(phoneDeliveryFinish(opts.Machines)))
}

func phoneList(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		phones, err := service.Phones(r.Context(), p.User.ID)
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "phones_unavailable", "Your phones could not be listed. Retry.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"phones": phones}})
	}
}

func phoneSendDescriptor(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		limitEnvironmentJSON(w, r, 4096)
		var body struct {
			SourceMachineID string `json:"source_machine_id"`
			BatchID         string `json:"batch_id"`
			FileCount       int    `json:"file_count"`
			TransferMode    string `json:"transfer_mode"`
			DeclaredBytes   int64  `json:"declared_bytes"`
		}
		if !decodeStrictJSON(w, r, &body) {
			return
		}
		grant, err := service.SendToPhone(r.Context(), p.User.ID, body.SourceMachineID, r.PathValue("phone_id"), p.Client.SessionID, body.BatchID, body.FileCount, usermachines.TransferIntent{Mode: body.TransferMode, DeclaredBytes: body.DeclaredBytes})
		if writePhoneDeliveryError(w, r, err) {
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: grant})
	}
}

func phoneDeliveryList(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		deliveries, err := service.PhoneDeliveries(r.Context(), p.User.ID, p.Client.SessionID)
		if writePhoneDeliveryError(w, r, err) {
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"deliveries": deliveries}})
	}
}

func phoneDeliveryCollect(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		grant, err := service.CollectPhoneDelivery(r.Context(), p.User.ID, p.Client.SessionID, r.PathValue("delivery_id"))
		if writePhoneDeliveryError(w, r, err) {
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: grant})
	}
}

func phoneDeliveryFinish(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		if writePhoneDeliveryError(w, r, service.FinishPhoneDelivery(r.Context(), p.User.ID, p.Client.SessionID, r.PathValue("delivery_id"))) {
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// writePhoneDeliveryError answers a failed phone delivery call; it reports whether it wrote a response.
func writePhoneDeliveryError(w http.ResponseWriter, r *http.Request, err error) bool {
	var tooLarge *usermachines.TransferTooLargeError
	switch {
	case err == nil:
		return false
	case writeSDKLimitError(w, r, err):
	case errors.Is(err, auth.ErrOutsideTokenScope):
		writeError(w, r, http.StatusForbidden, "outside_token_scope", "The API token does not allow sending files from this machine.")
	case errors.Is(err, auth.ErrOutsideReach):
		writeError(w, r, http.StatusForbidden, "outside_recipe_reach", "This recipe session may send files only from the machine it paired.")
	case errors.As(err, &tooLarge):
		writeErrorDetails(w, r, http.StatusConflict, "transfer_too_large", fmt.Sprintf("This transfer is %d bytes. Automatic sends up to %d bytes. Use --unlimited to send directly or through your own relay.", tooLarge.TotalBytes, tooLarge.MaxBytes), map[string]any{"total_bytes": tooLarge.TotalBytes, "max_bytes": tooLarge.MaxBytes})
	case errors.Is(err, usermachines.ErrInvalidTransferIntent):
		writeError(w, r, http.StatusBadRequest, "invalid_transfer_intent", "source_machine_id, batch_id, a file_count within the policy, transfer_mode (automatic or unlimited) and declared_bytes are required.")
	case errors.Is(err, usermachines.ErrPhoneOffline):
		writeError(w, r, http.StatusConflict, "phone_offline", "The phone is offline. Open Paperboat on it, then send again.")
	case errors.Is(err, usermachines.ErrPhoneDeliveryLimit):
		writeError(w, r, http.StatusTooManyRequests, "phone_delivery_limit", "Too many sends wait for this phone. Open Paperboat on it to collect them first.")
	case errors.Is(err, usermachines.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", "The phone, machine or delivery was not found.")
	case errors.Is(err, usermachines.ErrMachineCapabilityUnavailable):
		writeError(w, r, http.StatusConflict, "machine_capability_unavailable", "This machine does not receive files, so it cannot hold them for the phone. Turn on receiving files on it.")
	case errors.Is(err, usermachines.ErrMachineOffline):
		writeError(w, r, http.StatusConflict, "machine_offline", "The machine holding the files is offline.")
	default:
		writeError(w, r, http.StatusServiceUnavailable, "file_transfer_unavailable", "File transfer credentials are unavailable.", err)
	}
	return true
}
