package httpapi

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

// Sending files to a phone: the sender finds it in the machine list and mints its upload into its own machine's spool;
// the phone lists what waits for it, mints its collection from that machine and forgets the delivery when done.
// Every route takes a CLI bearer; the app's routes act only for the phone the caller is signed in on.
func registerAppDeliveryRoutes(mux *http.ServeMux, opts Options) {
	read := func(h http.Handler) http.Handler {
		return requireBearerAuth(opts.DeviceAuth, requireScope("machines:read", requireWorkspaceSelection(opts.Workspaces, h)))
	}
	connect := func(h http.Handler) http.Handler {
		return requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", requireWorkspaceSelection(opts.Workspaces, h)))
	}
	// An app says what it runs on; only for itself.
	mux.Handle("PUT /v1/apps/{app_id}/device", connect(appSetDevice(opts.Machines, presenceOf(opts))))
	mux.Handle("POST /v1/apps/{app_id}/file-transfer-descriptor", connect(appSendDescriptor(opts.Machines)))
	// The console sends to an app through its own terminal connection: only a browser sign-in may hold one.
	mux.Handle("POST /v1/apps/{app_id}/deliveries", requireAuth(opts.Auth, requireCSRF(opts.Auth, requireWorkspaceSelection(opts.Workspaces, appBrowserDelivery(opts.Machines)))))
	mux.Handle("GET /v1/app-deliveries", read(appDeliveryList(opts.Machines)))
	mux.Handle("POST /v1/app-deliveries/{delivery_id}/descriptor", connect(appDeliveryCollect(opts.Machines)))
	mux.Handle("DELETE /v1/app-deliveries/{delivery_id}", connect(appDeliveryFinish(opts.Machines)))
	// The sender says the machine has every file of the delivery: pb with its bearer, the console with its cookie.
	mux.Handle("POST /v1/apps/{app_id}/deliveries/{delivery_id}/held", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireCSRF(opts.Auth, requireScope("machines:connect", requireWorkspaceSelection(opts.Workspaces, appDeliveryHeld(opts.Machines))))))
	mux.Handle("DELETE /v1/apps/{app_id}/deliveries/{delivery_id}", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireCSRF(opts.Auth, requireScope("machines:connect", requireWorkspaceSelection(opts.Workspaces, appDeliveryCancel(opts.Machines))))))
	if opts.TeamInbox != nil {
		mux.Handle("POST /v1/team-inbox/requests/{request_id}/held/descriptor", connect(heldFilesGrant(opts.Machines)))
	}
	if opts.Inbox != nil {
		// A file already in a machine's Inbox: console only, like the browser's own sends.
		mux.Handle("POST /v1/machines/{machine_id}/inbox/{file_id}/send", requireAuth(opts.Auth, requireCSRF(opts.Auth, requireWorkspaceSelection(opts.Workspaces, inboxSendToApp(opts.Machines, opts.Inbox)))))
	}
	if inbox, ok := opts.Inbox.(inboxCredentials); ok {
		mux.Handle("POST /v1/machines/{machine_id}/inbox/native", connect(userMachineInboxNative(opts.Machines, inbox)))
	}
}

// presenceOf is nil, not a nil pointer in an interface, on a server without the runtime repository.
func presenceOf(opts Options) accountPresence {
	if opts.MeteringRepo == nil {
		return nil
	}
	return opts.MeteringRepo
}

func appSetDevice(service *usermachines.Service, presence accountPresence) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		limitEnvironmentJSON(w, r, 4096)
		var body usermachines.PhoneDevice
		if !decodeStrictJSON(w, r, &body) {
			return
		}
		if body.Offline && presence != nil {
			presence.ForgetPresence(p.Client.SessionID)
		}
		switch err := service.SetPhoneDevice(r.Context(), p.User.ID, p.Client.SessionID, r.PathValue("app_id"), body); {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, usermachines.ErrNotFound):
			writeError(w, r, http.StatusNotFound, "app_not_found", "That app machine is not signed in to this account.")
		case errors.Is(err, usermachines.ErrInvalidPhoneDevice):
			writeError(w, r, http.StatusBadRequest, "invalid_request", "model, os_version and app_version are short texts without line breaks; push_address is an address of Google's push service.")
		default:
			writeError(w, r, http.StatusInternalServerError, "apps_unavailable", "The app's device and OS could not be saved. Retry.", err)
		}
	}
}

func appSendDescriptor(service *usermachines.Service) http.HandlerFunc {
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
		r = withSSONamed(r, p.User.ID, usermachines.SSOSubject{Machine: body.SourceMachineID})
		grant, err := service.SendToApp(r.Context(), p.User.ID, body.SourceMachineID, r.PathValue("app_id"), p.Client.SessionID, body.BatchID, body.FileCount, usermachines.TransferIntent{Mode: body.TransferMode, DeclaredBytes: body.DeclaredBytes})
		if writeAppDeliveryError(w, r, err) {
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: grant})
	}
}

func appDeliveryHeld(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Sign in to send files.")
			return
		}
		if writeAppDeliveryError(w, r, service.KeepAppDelivery(r.Context(), p.User.ID, r.PathValue("app_id"), r.PathValue("delivery_id"))) {
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// appDeliveryCancel is Cancel beside a send that waits for a phone.
func appDeliveryCancel(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Sign in to cancel the files.")
			return
		}
		if writeAppDeliveryError(w, r, service.CancelAppDelivery(r.Context(), p.User.ID, r.PathValue("app_id"), r.PathValue("delivery_id"))) {
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// appBrowserDelivery holds a delivery for the console: the browser's upload over its own terminal session
// (terminal_session_id) goes into that session's machine and the app collects it from there.
func appBrowserDelivery(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Session.ID == "" || p.Client != nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "A browser sign-in is required.")
			return
		}
		limitEnvironmentJSON(w, r, 4096)
		var body struct {
			TerminalSessionID string `json:"terminal_session_id"`
			FileCount         int    `json:"file_count"`
			DeclaredBytes     int64  `json:"declared_bytes"`
		}
		if !decodeStrictJSON(w, r, &body) {
			return
		}
		r = withSSONamed(r, p.User.ID, usermachines.SSOSubject{Session: body.TerminalSessionID})
		held, err := service.HoldBrowserAppDelivery(r.Context(), p.User.ID, r.PathValue("app_id"), body.TerminalSessionID, body.FileCount, usermachines.TransferIntent{Mode: "automatic", DeclaredBytes: body.DeclaredBytes})
		if errors.Is(err, usermachines.ErrInvalidTransferIntent) {
			writeError(w, r, http.StatusBadRequest, "invalid_transfer_intent", "terminal_session_id, a file_count of 1 to 10000 and declared_bytes of at least 1 are required.")
			return
		}
		if writeAppDeliveryError(w, r, err) {
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: held})
	}
}

func appDeliveryList(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		deliveries, err := service.AppDeliveries(r.Context(), p.User.ID, p.Client.SessionID)
		if writeAppDeliveryError(w, r, err) {
			return
		}
		missing, err := service.PushAddressMissing(r.Context(), p.User.ID, p.Client.SessionID)
		if writeAppDeliveryError(w, r, err) {
			return
		}
		terminals, err := service.PhoneTerminals(r.Context(), p.User.ID, p.Client.SessionID)
		if writeAppDeliveryError(w, r, err) {
			return
		}
		data := map[string]any{"deliveries": deliveries, "terminals": terminals}
		if missing {
			data["push_address_missing"] = true
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: data})
	}
}

func appDeliveryCollect(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		grant, err := service.CollectAppDelivery(r.Context(), p.User.ID, p.Client.SessionID, r.PathValue("delivery_id"))
		if writeAppDeliveryError(w, r, err) {
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: grant})
	}
}

func appDeliveryFinish(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		phone, err := service.PhoneOf(r.Context(), p.User.ID, p.Client.SessionID)
		if err == nil {
			err = service.FinishAppDelivery(r.Context(), p.User.ID, phone, r.PathValue("delivery_id"))
		}
		if writeAppDeliveryError(w, r, err) {
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// writeAppDeliveryError answers a failed app delivery call; it reports whether it wrote a response.
func writeAppDeliveryError(w http.ResponseWriter, r *http.Request, err error) bool {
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
	case errors.Is(err, usermachines.ErrAppDeliveryTaken):
		writeError(w, r, http.StatusConflict, "terminal_session_in_use", "This terminal already holds files for another app. Send again.")
	case errors.Is(err, usermachines.ErrAppDeliveryLimit):
		writeError(w, r, http.StatusTooManyRequests, "app_delivery_limit", "Too many sends wait for this app. Open Paperboat on it to collect them first.")
	case errors.Is(err, usermachines.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", "The app, machine or delivery was not found.")
	case errors.Is(err, usermachines.ErrMachineCapabilityUnavailable):
		writeError(w, r, http.StatusConflict, "machine_capability_unavailable", "This machine does not receive files, so it cannot hold them for the app. Turn on receiving files on it.")
	case errors.Is(err, teaminbox.ErrHoldRefused):
		writeError(w, r, http.StatusConflict, "hold_not_allowed", "Your team’s access rules don’t allow this machine to hold files for an app machine. Send from one of your own machines.")
	case errors.Is(err, usermachines.ErrMachineOffline):
		writeError(w, r, http.StatusConflict, "machine_offline", "The machine holding the files is offline.")
	default:
		writeError(w, r, http.StatusServiceUnavailable, "file_transfer_unavailable", "File transfer credentials are unavailable.", err)
	}
	return true
}
