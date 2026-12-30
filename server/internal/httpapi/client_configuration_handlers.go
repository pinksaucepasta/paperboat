package httpapi

import (
	"context"
	"net/http"
	"slices"

	"github.com/pinksaucepasta/paperboat/server/internal/analytics"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/filestorage"
	"github.com/pinksaucepasta/paperboat/server/internal/links"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

type clientConfigurationResponse struct {
	Issuer           string `json:"issuer"`
	InstallerBaseURL string `json:"installer_base_url"`
	// InstallerServerURL and InstallerVersion go to the installer as PB_SERVER and PB_VERSION (config.InstallerSelection).
	InstallerServerURL    string `json:"installer_server_url,omitempty"`
	InstallerVersion      string `json:"installer_version,omitempty"`
	ConsoleURL            string `json:"console_url"`
	LocalAccessBaseDomain string `json:"local_access_base_domain"`
	// SSHEndings are the endings a machine's SSH name works under, the one to show first (config.PublishedSSHEndings).
	SSHEndings         []string `json:"ssh_endings"`
	TunnelBaseDomain   string   `json:"tunnel_base_domain"`
	RuntimeBaseDomain  string   `json:"runtime_base_domain"`
	Version            string   `json:"version"`
	CLIVerificationURL string   `json:"cli_verification_url"`
	MachinesURL        string   `json:"machines_url"`
	// SupportEmail is the one address people write to; the site and the panels show it.
	SupportEmail string `json:"support_email,omitempty"`
	// PrivacyURL is the privacy policy page; the mobile app's About page links it.
	PrivacyURL string `json:"privacy_url,omitempty"`
	// StatusURL is the status page; the console's menu links it.
	StatusURL string `json:"status_url,omitempty"`
	// Features are the optional things this server has (shared/serverfeature). A client ignores a name it does not know.
	Features []string `json:"features"`
	// SharedFileMaxBytes is the most one share link takes (tunnel.shared_file_max_bytes), so a client refuses before it copies.
	SharedFileMaxBytes int64 `json:"shared_file_max_bytes"`
	// PushPublicKey is the key a phone registers with, so that this server can wake its closed app (phonewake).
	PushPublicKey string `json:"push_public_key,omitempty"`
	// PurchaseConsent is the wording and version a buyer accepts before any purchase (console and CLI show it).
	PurchaseConsent *PurchaseConsent `json:"purchase_consent,omitempty"`
	// UsageStatistics is the PostHog project an admin set: the console sends usage statistics there and nowhere else. A
	// capture key is made to be public.
	UsageStatistics *usageStatistics `json:"usage_statistics,omitempty"`
}

type usageStatistics struct {
	Host string `json:"host"`
	Key  string `json:"key"`
}

type PurchaseConsent struct {
	Version string `json:"version"`
	Text    string `json:"text"`
}

// features are what this server has now: an admin can set or remove its mail server, its analytics and its GitHub App while it runs.
func (o Options) features(ctx context.Context) ([]string, error) {
	out := slices.Clone(o.Features)
	if o.Mail != nil {
		on, err := transactionalmail.On(ctx, o.Mail.DB.Pool())
		if err != nil {
			return nil, err
		}
		if on {
			out = append(out, serverfeature.Mail)
		}
	}
	if o.SettingsStore != nil {
		project, err := analytics.Read(ctx, o.SettingsStore.Pool())
		if err != nil {
			return nil, err
		}
		if project.Host != "" {
			out = append(out, serverfeature.Analytics)
		}
	}
	// Only a server without plans keeps its workspaces' files itself.
	if o.FileStorage != nil && o.Config.Billing.Limits.NoPlans {
		files, err := o.FileStorage.Read(ctx)
		if err != nil {
			return nil, err
		}
		if files.Place != filestorage.None {
			out = append(out, serverfeature.ServerStorage)
		}
	}
	if o.GitHub == nil {
		return out, nil
	}
	app, err := o.GitHub.HasStoredApp(ctx)
	if err != nil || !app {
		return out, err
	}
	if i := slices.Index(out, serverfeature.GitHubToken); i >= 0 {
		out[i] = serverfeature.GitHub
	}
	return out, nil
}

func clientConfiguration(opts Options) http.HandlerFunc {
	cfg := opts.Config
	installerServer, installerVersion := cfg.InstallerSelection()
	response := clientConfigurationResponse{
		Version:               "1",
		Issuer:                config.NormalizeIssuer(cfg.HTTP.PublicBaseURL),
		InstallerBaseURL:      cfg.ReleaseBaseURL,
		InstallerServerURL:    installerServer,
		InstallerVersion:      installerVersion,
		ConsoleURL:            cfg.HTTP.BrowserLoginOrigin,
		LocalAccessBaseDomain: cfg.LocalAccessBaseDomain,
		SSHEndings:            cfg.PublishedSSHEndings(),
		TunnelBaseDomain:      cfg.Tunnel.BaseDomain,
		RuntimeBaseDomain:     cfg.RuntimeBaseDomain,
		CLIVerificationURL:    cfg.CLIAuth.VerificationURL,
		MachinesURL:           cfg.CLIAuth.MachinesURL,
		Features:              opts.Features,
		SharedFileMaxBytes:    cfg.Tunnel.SharedFileMaxBytes,
		PushPublicKey:         opts.PushPublicKey,
		PurchaseConsent:       opts.PurchaseConsent,
	}
	configurationErr := cfg.ValidateClientDiscovery()
	return func(w http.ResponseWriter, r *http.Request) {
		if configurationErr != nil {
			writeError(w, r, http.StatusServiceUnavailable, "client_configuration_unavailable", "Server discovery is not configured; contact the server operator.")
			return
		}
		features, err := opts.features(r.Context())
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "client_configuration_unavailable", "The server's features could not be read. Try again.", err)
			return
		}
		answer := response
		if opts.SettingsStore != nil {
			to, err := links.Read(r.Context(), opts.SettingsStore.Pool())
			if err != nil {
				writeError(w, r, http.StatusServiceUnavailable, "client_configuration_unavailable", "The server's links could not be read. Try again.", err)
				return
			}
			answer.SupportEmail, answer.PrivacyURL, answer.StatusURL = to.SupportEmail, to.PrivacyURL, to.StatusURL
			project, err := analytics.Read(r.Context(), opts.SettingsStore.Pool())
			if err != nil {
				writeError(w, r, http.StatusServiceUnavailable, "client_configuration_unavailable", "The server's analytics could not be read. Try again.", err)
				return
			}
			if project.EventsHost != "" {
				answer.UsageStatistics = &usageStatistics{Host: project.EventsHost, Key: project.EventsKey}
			}
		}
		answer.Features = features
		writeJSON(w, http.StatusOK, SuccessResponse{Data: answer})
	}
}
