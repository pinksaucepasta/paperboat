package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/inboxdispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// InboxAPI is what the server may ask a machine about its Inbox: the size of one file or folder, and to hold a file for an app. Names
// and contents pass only between the machine and the person's own client (shared/machinechannel, inbox/native).
type InboxAPI interface {
	Size(context.Context, inboxdispatch.Request) (int64, error)
	Hold(context.Context, inboxdispatch.Request) (int64, error)
}

// inboxAuthority says whether an actor may manage a machine's Inbox (*usermachines.Service).
type inboxAuthority interface {
	CanManageInbox(context.Context, string, string) error
}

var inboxFileID = regexp.MustCompile(`^[0-9a-f]{16}$`)

func inboxRequest(r *http.Request, principalID string) inboxdispatch.Request {
	request := inboxdispatch.Request{
		ActorID: principalID, MachineID: r.PathValue("machine_id"), FileID: r.PathValue("file_id"),
		OperationID: "inbox-" + uuid.NewString(), RequestID: requestIDFromContext(r.Context()), CorrelationID: supportReference(r.Context()),
	}
	if scope, ok := workspace.FromContext(r.Context()); ok && scope.TeamID != "" {
		request.TeamID = sql.NullString{String: scope.TeamID, Valid: true}
	}
	return request
}

// authorizeInbox answers 404 for machines the actor may not manage, as the listing does: file names
// and machines are private.
func authorizeInbox(w http.ResponseWriter, r *http.Request, machines inboxAuthority, userID string, file bool) bool {
	if file && !inboxFileID.MatchString(r.PathValue("file_id")) {
		writeError(w, r, http.StatusNotFound, "inbox_file_not_found", "That file or folder is not in the machine's Inbox.")
		return false
	}
	if err := machines.CanManageInbox(r.Context(), userID, r.PathValue("machine_id")); err != nil {
		if errors.Is(err, usermachines.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
		} else {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Unable to read the machine inbox.", err)
		}
		return false
	}
	return true
}

func writeInboxDispatchError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, inboxdispatch.ErrFileNotFound):
		writeError(w, r, http.StatusNotFound, "inbox_file_not_found", "That file or folder is no longer in the machine's Inbox.")
	case errors.Is(err, inboxdispatch.ErrMachineOffline):
		writeError(w, r, http.StatusConflict, "machine_offline", "The machine is offline or is not receiving files. Its Inbox can be read again when it is back.")
	case errors.Is(err, inboxdispatch.ErrCapabilityDisabled):
		writeError(w, r, http.StatusConflict, "inbox_unavailable", "The machine has turned off receiving files.")
	case errors.Is(err, inboxdispatch.ErrFileTooLarge):
		writeError(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "This file is too large to send from here. Send it from the machine with pb send.")
	case errors.Is(err, inboxdispatch.ErrNoRoom):
		writeError(w, r, http.StatusConflict, "machine_storage_full", "The machine cannot hold more files for now. Open Paperboat on that machine to receive what waits, or free some space there.")
	case errors.Is(err, inboxdispatch.ErrRouteUnavailable):
		writeError(w, r, http.StatusServiceUnavailable, "machine_unavailable", "The machine is connected, but Paperboat has no route to it right now. Try again in a minute.", err)
	case errors.Is(err, inboxdispatch.ErrMachineUnreachable):
		writeError(w, r, http.StatusServiceUnavailable, "machine_unreachable", "The machine did not answer. Try again in a moment.", err)
	case errors.Is(err, inboxdispatch.ErrInvalidConfiguration):
		writeError(w, r, http.StatusBadRequest, "invalid_request", "The request does not name one Inbox file.")
	default:
		writeError(w, r, http.StatusInternalServerError, "internal_error", "The Inbox request failed.", err)
	}
}

// inboxAppSender holds an Inbox file for one of the actor's apps (*usermachines.Service).
type inboxAppSender interface {
	inboxAuthority
	PrepareInboxAppDelivery(ctx context.Context, userID, appID, machineID, again string) (deliveryID string, maxBytes int64, err error)
	RecordInboxAppDelivery(ctx context.Context, userID, appID, deliveryID string, size int64) error
	FinishAppDelivery(ctx context.Context, userID, appID, deliveryID string) error
}

// inboxSendToApp sends one Inbox file to an app of the account: the machine that has the file holds a copy for the app,
// which collects it from there. A send that fails gives its delivery back, and the machine drops a copy that has none.
func inboxSendToApp(machines inboxAppSender, inbox InboxAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client != nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "A browser sign-in is required.")
			return
		}
		limitEnvironmentJSON(w, r, 4096)
		var body struct {
			AppID string `json:"app_id"`
			// DeliveryID of an answer that said copying: whether the machine has the file now.
			DeliveryID string `json:"delivery_id"`
		}
		if !decodeStrictJSON(w, r, &body) || !authorizeInbox(w, r, machines, p.User.ID, true) {
			return
		}
		request := inboxRequest(r, p.User.ID)
		request.AppID = body.AppID
		var err error
		if request.DeliveryID, request.MaxBytes, err = machines.PrepareInboxAppDelivery(r.Context(), p.User.ID, body.AppID, request.MachineID, body.DeliveryID); writeAppDeliveryError(w, r, err) {
			return
		}
		giveBack := func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
			defer cancel()
			if err := machines.FinishAppDelivery(ctx, p.User.ID, body.AppID, request.DeliveryID); err != nil && !errors.Is(err, usermachines.ErrNotFound) {
				slog.WarnContext(ctx, "an unused app delivery stays until it expires", "delivery_id", request.DeliveryID, "error", err.Error())
			}
		}
		size, err := inbox.Hold(r.Context(), request)
		if errors.Is(err, inboxdispatch.ErrCopying) {
			writeJSON(w, http.StatusOK, SuccessResponse{Data: usermachines.BrowserAppDelivery{DeliveryID: request.DeliveryID, MachineID: request.MachineID, Copying: true}})
			return
		}
		if err != nil {
			giveBack()
			if errors.Is(err, inboxdispatch.ErrFileTooLarge) {
				writeErrorDetails(w, r, http.StatusRequestEntityTooLarge, "file_too_large", fmt.Sprintf("This file is over the %d bytes this sends. Send it from the machine with pb send --unlimited.", request.MaxBytes), map[string]any{"max_bytes": request.MaxBytes})
				return
			}
			writeInboxDispatchError(w, r, err)
			return
		}
		if err := machines.RecordInboxAppDelivery(r.Context(), p.User.ID, body.AppID, request.DeliveryID, size); err != nil {
			giveBack()
			writeAppDeliveryError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: usermachines.BrowserAppDelivery{DeliveryID: request.DeliveryID, MachineID: request.MachineID}})
	}
}

// inboxCredentials signs Inbox operations for a client that reaches the machine itself (*inboxdispatch.Dispatcher).
type inboxCredentials interface {
	Credentials(context.Context, string, inboxdispatch.Request, []string) ([]inboxdispatch.Credential, error)
}

// userMachineInboxNative gives the app what it needs to list ("list"), read, delete or send on ("read", "delete", "send" with file_ids)
// a machine's Inbox over its own native stream, direct or relayed and never through an edge: a stream grant on that
// machine and one single-use Inbox credential per operation, the same the edge route signs.
func userMachineInboxNative(machines *usermachines.Service, inbox inboxCredentials) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		var body struct {
			Operation string   `json:"operation"`
			FileIDs   []string `json:"file_ids"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil || body.Operation == "list" && len(body.FileIDs) != 0 {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Name list, or read, delete or send with file_ids.")
			return
		}
		stream, err := machines.InboxStream(r.Context(), p.User.ID, p.Client.SessionID, r.PathValue("machine_id"))
		if errors.Is(err, usermachines.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
			return
		}
		if writeAppDeliveryError(w, r, err) {
			return
		}
		credentials, err := inbox.Credentials(r.Context(), body.Operation, inboxRequest(r, p.User.ID), body.FileIDs)
		if err != nil {
			writeInboxDispatchError(w, r, err)
			return
		}
		noStore(w)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"stream": stream, "credentials": credentials}})
	}
}
