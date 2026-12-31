package api

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/selfupdate"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

// A newer pb or app works with an older self-hosted server as far as it can. It says once that the server is older, and
// again with a failure that may come from it (as coder's cli/root.go names both versions; Tailscale refuses to go on).

// OlderServerNotice says that the server is older than product ("pb", "This app"), "" when it is not or when either
// version is no release. Paperboat's own server gets none: it is older only while a release goes out, and nobody who uses
// it can update it. It is the one whose discovery names no server for the installer.
func OlderServerNotice(ctx context.Context, issuer string, hc *http.Client, product, running, server string) string {
	if !olderVersion(server, running) {
		return ""
	}
	discovery, err := New(issuer, config.Credential{}, hc).ClientConfiguration(ctx)
	if err != nil || discovery.InstallerServerURL == "" {
		return ""
	}
	return product + " " + running + " is newer than your server (" + server + "). Ask your admin to update it."
}

func olderVersion(server, running string) bool {
	if !releaseindex.IsVersion(running) || !releaseindex.IsVersion(server) {
		return false
	}
	order, err := selfupdate.CompareVersions(server, running)
	return err == nil && order < 0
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
	if refused.Code == serverfeature.MissingCode {
		return true
	}
	switch refused.Status {
	case http.StatusMethodNotAllowed, http.StatusUnsupportedMediaType, http.StatusInternalServerError, http.StatusNotImplemented:
		return true
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		// Only "could not read this request": every other code names what is wrong with a value.
		return slices.Contains([]string{"", "server_error", "invalid_server_response", "validation_failed", "invalid_request", "invalid_scope"}, refused.Code)
	}
	return false
}
