package api

import (
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/cli/internal/selfupdate"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

// A newer pb or app works with an older self-hosted server as far as it can. It says once that the server is older, and
// again with a failure that may come from it (as coder's cli/root.go names both versions; Tailscale refuses to go on).

// OlderServerNotice says that the server is older than product ("pb", "This app"), "" when it is not or when either
// version is no release.
func OlderServerNotice(product, running, server string) string {
	if !releaseindex.IsVersion(running) || !releaseindex.IsVersion(server) {
		return ""
	}
	if order, err := selfupdate.CompareVersions(server, running); err != nil || order >= 0 {
		return ""
	}
	return product + " " + running + " is newer than your server (" + server + "). Ask your admin to update it."
}

// OlderServerMayCause reports a failure an older server can be the reason of: a request it has no endpoint for or cannot
// read, an answer this build cannot read, or a failure inside it. Never one whose own sentence names another reason, nor a
// refused sign-in or access, a limit, or a server that is away.
func OlderServerMayCause(err error) bool {
	var refused *APIError
	if !errors.As(err, &refused) {
		var unreadable *ResponseDecodeError
		return errors.As(err, &unreadable) || errors.Is(err, ErrTunnelLeaseInvalid) || errors.Is(err, ErrUnsafeTunnelResponse)
	}
	switch refused.Code {
	case serverfeature.MissingCode:
		return true
	case "internal", "invalid_server_response": // worded, but without a reason
	default:
		if PublicMessage(refused.Code) != "" {
			return false
		}
	}
	switch refused.Status {
	case http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity,
		http.StatusInternalServerError, http.StatusNotImplemented:
		return true
	}
	return false
}
