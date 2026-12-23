package httpapi

import (
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/legalconsent"
)

type clientConfigurationResponse struct {
	Issuer                string `json:"issuer"`
	InstallerBaseURL      string `json:"installer_base_url"`
	ConsoleURL            string `json:"console_url"`
	LocalAccessBaseDomain string `json:"local_access_base_domain"`
	// SSHEndings are the endings a machine's SSH name works under, the one to show first (config.PublishedSSHEndings).
	SSHEndings         []string `json:"ssh_endings"`
	PreviewBaseDomain  string   `json:"preview_base_domain"`
	TunnelBaseDomain   string   `json:"tunnel_base_domain"`
	RuntimeBaseDomain  string   `json:"runtime_base_domain"`
	Version            string   `json:"version"`
	CLIVerificationURL string   `json:"cli_verification_url"`
	MachinesURL        string   `json:"machines_url"`
	// MailEnabled is false when this server has no mail server: nothing it would mail goes out, so clients offer another way.
	MailEnabled bool `json:"mail_enabled"`
	// AbuseMailbox is where abuse is reported by email (the marketing abuse page shows it).
	AbuseMailbox string `json:"abuse_mailbox,omitempty"`
	// PrivacyURL is the privacy policy page of the marketing site (mail.site_url); the mobile app's About page links it.
	PrivacyURL string `json:"privacy_url,omitempty"`
	// Features are the optional things this server has (shared/serverfeature). A client ignores a name it does not know.
	Features []string `json:"features"`
	// PurchaseConsent is the wording and version a buyer accepts before any purchase (console and CLI show it).
	PurchaseConsent purchaseConsent `json:"purchase_consent"`
}

type purchaseConsent struct {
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

func clientConfiguration(cfg config.Config, features []string) http.HandlerFunc {
	response := clientConfigurationResponse{
		Version:               "1",
		Issuer:                config.NormalizeIssuer(cfg.HTTP.PublicBaseURL),
		InstallerBaseURL:      cfg.ReleaseBaseURL,
		ConsoleURL:            cfg.HTTP.BrowserLoginOrigin,
		LocalAccessBaseDomain: cfg.LocalAccessBaseDomain,
		SSHEndings:            cfg.PublishedSSHEndings(),
		PreviewBaseDomain:     cfg.Preview.BaseDomain,
		TunnelBaseDomain:      cfg.Tunnel.BaseDomain,
		RuntimeBaseDomain:     cfg.RuntimeBaseDomain,
		CLIVerificationURL:    cfg.CLIAuth.VerificationURL,
		MachinesURL:           cfg.CLIAuth.MachinesURL,
		MailEnabled:           cfg.Mail.Enabled(),
		AbuseMailbox:          cfg.Mail.AbuseMailbox,
		PrivacyURL:            privacyURL(cfg.Mail.SiteURL),
		Features:              features,
		PurchaseConsent:       purchaseConsent{Version: legalconsent.Version, Text: legalconsent.Text},
	}
	configurationErr := cfg.ValidateClientDiscovery()
	return func(w http.ResponseWriter, r *http.Request) {
		if configurationErr != nil {
			writeError(w, r, http.StatusServiceUnavailable, "client_configuration_unavailable", "Server discovery is not configured; contact the server operator.")
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: response})
	}
}
