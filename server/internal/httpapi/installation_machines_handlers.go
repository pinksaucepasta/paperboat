package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	installed "github.com/pinksaucepasta/paperboat/server/internal/installation"
	"github.com/pinksaucepasta/paperboat/shared/dnsrecords/companies"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

// registerInstallationMachines adds the routes of the machines that run this installation: those for pbh, which signs what it sends,
// and those of the admin panel.
func registerInstallationMachines(mux *http.ServeMux, opts Options) {
	machines := opts.InstallationMachines
	mux.Handle("POST /v1/selfhost/installation/join", installationRequest(func(r *http.Request, body []byte) (any, error) {
		var in installed.JoinRequest
		if json.Unmarshal(body, &in) != nil {
			return nil, installed.ErrMachine
		}
		return machines.Join(r.Context(), r, body, in)
	}))
	mux.Handle("POST /v1/selfhost/installation/node", installationRequest(func(r *http.Request, body []byte) (any, error) {
		return map[string]any{}, machines.ClaimNode(r.Context(), r, body)
	}))
	mux.Handle("POST /v1/selfhost/installation/pages", installationRequest(func(r *http.Request, body []byte) (any, error) {
		if err := machines.Pages(r.Context(), r, body); err != nil {
			return nil, err
		}
		out, err := installed.PageSettings(opts.Config.StateDirectory)
		if err != nil {
			return nil, err
		}
		id, err := installation.MachineID(r) // Pages has checked its signature
		if err != nil {
			return nil, err
		}
		out.Tracker, err = installed.TrackerSetup(opts.Config.StateDirectory, id)
		return out, err
	}))
	if certificates := opts.InstallationCertificates; certificates != nil {
		mux.Handle("POST /v1/selfhost/installation/certificate", installationRequest(func(r *http.Request, body []byte) (any, error) {
			return certificates.Certificate(r.Context(), r, body)
		}))
	}
	if opts.OperatorAuth == nil {
		return
	}
	mux.Handle("POST /v1/admin/main-servers/join-codes", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Parts []string `json:"parts"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		p, _ := principalFromContext(r.Context())
		code, expires, err := machines.CreateCode(r.Context(), p.User.ID, in.Parts)
		if errors.Is(err, installed.ErrRunsElsewhere) && !slices.Contains(opts.Features, serverfeature.Pbh) {
			writeError(w, r, http.StatusConflict, "part_runs_elsewhere", "Another machine already runs this part.")
			return
		}
		if err != nil {
			installationError(w, r, err)
			return
		}
		writeJSON(w, http.StatusCreated, SuccessResponse{Data: struct {
			Command   string    `json:"command"`
			ExpiresAt time.Time `json:"expires_at"`
		}{installed.InstallCommand(opts.Config.ReleaseBaseURL, code, machines.Nodes.ControlURL), expires}})
	})))
	mux.Handle("DELETE /v1/admin/main-servers/{machine_id}", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		if err := machines.Remove(r.Context(), p.User.ID, r.PathValue("machine_id")); err != nil {
			installationError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})))
	mux.Handle("GET /v1/admin/settings/file", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := os.ReadFile(filepath.Join(opts.Config.StateDirectory, installation.ShownSettingsFile))
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, r, http.StatusNotFound, "not_found", "This server was not set up with a settings file.")
			return
		}
		out := struct {
			Settings []installation.ShownSetting `json:"settings"`
		}{Settings: []installation.ShownSetting{}}
		if err == nil {
			err = json.Unmarshal(raw, &out.Settings)
		}
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "operator_unavailable", "The settings could not be read. Run pbh apply on the server’s machine.", err)
			return
		}
		out.Settings = slices.DeleteFunc(out.Settings, func(s installation.ShownSetting) bool { // pbh's own, for the pages: nobody wrote them
			return s.Name == installation.ConsoleSentryDSN || s.Name == installation.AdminSentryDSN
		})
		nameDNSProvider(out.Settings)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
	})))
}

// nameDNSProvider shows the DNS company by the name pbh setup offers it under ("Cloudflare"), not by the file's word for it.
func nameDNSProvider(settings []installation.ShownSetting) {
	for i, s := range settings {
		if company, ok := companies.Lookup(s.Value); ok && s.Name == "PAPERBOAT_DNS_PROVIDER" {
			settings[i].Value = company.Label
		}
	}
}

// installationRequest answers a request of pbh. The body is read whole, because its signature covers it.
func installationRequest(run func(*http.Request, []byte) (any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<10))
		if err != nil {
			installationError(w, r, installed.ErrMachine)
			return
		}
		out, err := run(r, body)
		if err != nil {
			installationError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
	})
}

func installationError(w http.ResponseWriter, r *http.Request, err error) {
	if updatesError(w, r, err) {
		return
	}
	switch {
	case errors.Is(err, installed.ErrParts), errors.Is(err, installed.ErrMachine):
		writeError(w, r, http.StatusBadRequest, "validation_failed", sentence(err))
	case errors.Is(err, installed.ErrRunsElsewhere):
		writeError(w, r, http.StatusConflict, "part_runs_elsewhere", "Another machine already runs this part. Take it out of PAPERBOAT_PARTS there and run pbh apply first.")
	case errors.Is(err, installed.ErrOwnTracker):
		writeError(w, r, http.StatusConflict, "part_runs_elsewhere", "Errors go to your own error tracker. Take PAPERBOAT_SENTRY_DSN out of the settings file and run pbh apply first.")
	case errors.Is(err, installed.ErrCertificateNames):
		writeError(w, r, http.StatusConflict, "certificate_names_changed", "The signing request is not for this machine's names. Ask for the names and send a new one.")
	case errors.Is(err, installed.ErrRunsServer):
		writeError(w, r, http.StatusConflict, "machine_runs_server", "This machine runs the server. It cannot be removed.")
	case errors.Is(err, installed.ErrMachineNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", "This machine was not found. It may have been removed.")
	case errors.Is(err, installation.ErrSignature):
		writeError(w, r, http.StatusUnauthorized, "installation_signature_refused", "This machine is not part of the installation. Add it again under Servers.")
	case errors.Is(err, installation.ErrClock):
		writeError(w, r, http.StatusUnauthorized, "installation_clock_wrong", "This machine's clock is more than five minutes off. Set it to the right time.")
	default:
		selfhostError(w, r, err) // the codes and the node's claim
	}
}

func sentence(err error) string {
	text := err.Error()
	return strings.ToUpper(text[:1]) + text[1:] + "."
}
