package localapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// TokenScopeCode is the local API code for a peer connection the control plane refused because
// the CLI session's API token scope does not cover the target (F18-06).
const TokenScopeCode = "outside_token_scope"

// RecipeReachCode is the same refusal for a machine paired from a recipe whose [[reach]] does not
// cover the target (F26).
const RecipeReachCode = "outside_recipe_reach"

// UpdateRequiredCode is the control plane's refusal of a client below the minimum supported version (HTTP 426).
const UpdateRequiredCode = "update_required"

// maximumText is the longest text of the local API, in bytes (safeText).
const maximumText = 2200 // the longest maintenance text, 500 characters, and its sentence

// FitText cuts text the server sent to what the local API carries.
func FitText(text string) string {
	return strings.ToValidUTF8(text[:min(len(text), maximumText)], "")
}

// NoEligiblePathCode is the local API code for an Unlimited file transfer stream that was not opened (or was
// closed) because the only path to the machine is a Paperboat-hosted relay or there is none. The sender waits
// and resumes when a direct connection or the account's own relay returns.
const NoEligiblePathCode = "no_eligible_path"

// NoEligiblePathError is the daemon's refusal of an Unlimited stream; Path is the path kind it found.
type NoEligiblePathError struct{ Path string }

func (e *NoEligiblePathError) Error() string {
	if e.Path == "hosted_relay" {
		return "Waiting for a direct connection or your relay: only a Paperboat relay reaches this machine now"
	}
	return "Waiting for a direct connection or your relay: this machine is not reachable now"
}

// RecipeNotKeptCode answers a recipe enrollment the host child ended without keeping the recipe session
// (recipeenv.NotKeptError): 409 when the server refused to add the machine, 503 otherwise. The message is shown as is.
const RecipeNotKeptCode = "recipe_enroll_not_kept"

// AuthenticationRequiredCode answers a request the daemon cannot serve because this machine is signed out.
const AuthenticationRequiredCode = "authentication_required"

// Refusal reports whether a local API code is a refusal whose message is shown as it is: the
// connection was refused before anything was sent or started, and retrying does not help.
func Refusal(code string) bool {
	return code == TokenScopeCode || code == RecipeReachCode || code == api.TeamSSORequiredCode || code == UpdateRequiredCode || code == maintenance.Code
}

// writeServerRefusal answers a failed peer operation with the refusal its error carries (an API token
// scope that does not cover the target, a team's company sign-in that has run out, an update the control plane requires, a path that is not
// eligible), so the caller can name it and the action instead of a generic connectivity failure. It
// reports whether it answered.
func writeServerRefusal(writer http.ResponseWriter, requestID string, err error) bool {
	var refused *api.APIError
	reference := supportref.FromError(err)
	switch {
	case errors.Is(err, api.ErrUnauthenticated):
		writeErrorReference(writer, http.StatusUnauthorized, requestID, AuthenticationRequiredCode, "this machine is signed out of Paperboat", reference)
		return true
	case errors.As(err, &refused) && (refused.Code == TokenScopeCode || refused.Code == RecipeReachCode || refused.Code == api.TeamSSORequiredCode):
		writeErrorReference(writer, http.StatusForbidden, requestID, refused.Code, FitText(refused.Error()), reference)
		return true
	case errors.As(err, &refused) && refused.Code == UpdateRequiredCode && safeText(refused.Message):
		// A below-floor client: the daemon answered exec, ssh and probe with the generic 'peer stream unavailable' while
		// the control plane had said 'update required' (F14-07 on Windows: the 1 s policy fetch of the command lost to the
		// round trip and failed open). The message already names the floor (api.apiErrorMessageFor).
		writeErrorReference(writer, http.StatusUpgradeRequired, requestID, UpdateRequiredCode, refused.Message, reference)
		return true
	case errors.As(err, &refused) && refused.Code == maintenance.Code:
		writeErrorReference(writer, http.StatusServiceUnavailable, requestID, maintenance.Code, FitText(refused.Error()), reference)
		return true
	case errors.As(err, new(*NoEligiblePathError)):
		var waiting *NoEligiblePathError
		errors.As(err, &waiting)
		writeErrorReference(writer, http.StatusServiceUnavailable, requestID, NoEligiblePathCode, waiting.Error(), reference)
		return true
	}
	return false
}
