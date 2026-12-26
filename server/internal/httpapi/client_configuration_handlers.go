package httpapi

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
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
	// PrivacyURL is the privacy policy page of the marketing site (mail.site_url); the mobile app's About page links it.
	PrivacyURL string `json:"privacy_url,omitempty"`
	// Features are the optional things this server has (shared/serverfeature). A client ignores a name it does not know.
	Features []string `json:"features"`
	// SharedFileMaxBytes is the most one share link takes (tunnel.shared_file_max_bytes), so a client refuses before it copies.
	SharedFileMaxBytes int64 `json:"shared_file_max_bytes"`
	// PushPublicKey is the key a phone registers with, so that this server can wake its closed app (phonewake).
	PushPublicKey string `json:"push_public_key,omitempty"`
	// PurchaseConsent is the wording and version a buyer accepts before any purchase (console and CLI show it).
	PurchaseConsent *PurchaseConsent `json:"purchase_consent,omitempty"`
	// UsageStatistics is the operator's own PostHog project (paperboat.env), published only by a server with its own
	// accounts: its console sends usage statistics there and nowhere else. A capture key is made to be public.
	UsageStatistics *usageStatistics `json:"usage_statistics,omitempty"`
}

type usageStatistics struct {
	Host string `json:"host"`
	Key  string `json:"key"`
}

func ownUsageStatistics(features []string, a config.Analytics) *usageStatistics {
	if a.PostHogCaptureKey == "" || !slices.Contains(features, serverfeature.OwnAccounts) {
		return nil
	}
	return &usageStatistics{Host: a.PostHogCaptureHost, Key: a.PostHogCaptureKey}
}

type PurchaseConsent struct {
	Version string `json:"version"`
	Text    string `json:"text"`
}

// privacyURL is the policy's page on the marketing site (marketing/src/pages/legal/privacy.astro), "" without a site.
func privacyURL(siteURL string) string {
	if siteURL == "" {
		return ""
	}
	return strings.TrimRight(siteURL, "/") + "/legal/privacy/"
}

// features are what this server has now: an admin can make or remove its GitHub App while it runs.
func (o Options) features(ctx context.Context) ([]string, error) {
	if o.GitHub == nil {
		return o.Features, nil
	}
	app, err := o.GitHub.HasStoredApp(ctx)
	if err != nil || !app {
		return o.Features, err
	}
	out := slices.Clone(o.Features)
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
		SupportEmail:          cfg.Mail.SupportEmail,
		PrivacyURL:            privacyURL(cfg.Mail.SiteURL),
		Features:              opts.Features,
		SharedFileMaxBytes:    cfg.Tunnel.SharedFileMaxBytes,
		PushPublicKey:         opts.PushPublicKey,
		PurchaseConsent:       opts.PurchaseConsent,
		UsageStatistics:       ownUsageStatistics(opts.Features, cfg.Analytics),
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
		answer.Features = features
		writeJSON(w, http.StatusOK, SuccessResponse{Data: answer})
	}
}
