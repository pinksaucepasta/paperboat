package httpapi

import (
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

// heldFilesGrant answers with the upload of a held send's sealed parts: the sender's to the machine that keeps them, or,
// with holder_machine_id, that machine's to the computer they are for.
func heldFilesGrant(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		limitEnvironmentJSON(w, r, 4096)
		var in struct {
			HolderMachineID string `json:"holder_machine_id"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		var grant usermachines.AppDeliveryGrant
		var err error
		if in.HolderMachineID == "" {
			grant, err = service.UploadHeldFiles(r.Context(), p.User.ID, p.Client.SessionID, r.PathValue("request_id"))
		} else {
			grant, err = service.PushHeldFiles(r.Context(), p.User.ID, p.Client.SessionID, in.HolderMachineID, r.PathValue("request_id"))
		}
		for _, inbox := range []error{teaminbox.ErrNotFound, teaminbox.ErrPending, teaminbox.ErrConflict, teaminbox.ErrInvalid, teams.ErrSSORequired} {
			if errors.Is(err, inbox) {
				teamInboxError(w, r, err)
				return
			}
		}
		if writeAppDeliveryError(w, r, err) {
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: grant})
	}
}
