package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

// ClientConfiguration contains server-owned URLs used by Paperboat clients.
type ClientConfiguration struct {
	LocalAccessBaseDomain string `json:"local_access_base_domain"`
	// SSHEndings are the endings a machine's SSH name works under, the one to show first (sshnames.New checks them).
	SSHEndings       []string `json:"ssh_endings"`
	Version          string   `json:"version"`
	InstallerBaseURL string   `json:"installer_base_url"`
	// InstallerServerURL and InstallerVersion go into an install line as PB_SERVER and PB_VERSION; both empty on the server
	// pb is built for.
	InstallerServerURL string `json:"installer_server_url"`
	InstallerVersion   string `json:"installer_version"`
	CLIVerificationURL string `json:"cli_verification_url"`
	MachinesURL        string `json:"machines_url"`
	ConsoleURL         string `json:"console_url"`
	// Features are the optional things this server has (shared/serverfeature); a name it does not list is missing there.
	Features []string `json:"features"`
	// SharedFileMaxBytes is the most one share link takes, files and folders together.
	SharedFileMaxBytes int64 `json:"shared_file_max_bytes"`
	// PushPublicKey is what the phone app registers with to be woken when files wait for it.
	PushPublicKey string `json:"push_public_key"`
	// SupportEmail is the address people write to; empty when the server sets none.
	SupportEmail string `json:"support_email"`
	// PrivacyURL is the privacy policy page; empty when the server sets none.
	PrivacyURL string `json:"privacy_url"`
	// PurchaseConsent is the no-refund wording a buyer accepts before paying, and its version.
	PurchaseConsent struct {
		Version string `json:"version"`
		Text    string `json:"text"`
	} `json:"purchase_consent"`
}

// TeamSignInURL is a team's own sign-in page in the console, or "" when the server has no console address.
func (c ClientConfiguration) TeamSignInURL(team string) string {
	console, err := url.Parse(c.ConsoleURL)
	if err != nil || console.Scheme != "https" && console.Scheme != "http" || console.Host == "" || console.User != nil || !ValidWorkspaceSelector(team) {
		return ""
	}
	return console.JoinPath("login", "team", team).String()
}

func FetchClientConfiguration(ctx context.Context, do func(context.Context, string, string, any, any) error) (ClientConfiguration, error) {
	var out ClientConfiguration
	if err := do(ctx, http.MethodGet, "/v1/client-configuration", nil, &out); err != nil {
		return ClientConfiguration{}, err
	}
	if out.Version != "1" {
		return ClientConfiguration{}, errors.New("paperboat-server returned an unsupported client configuration version")
	}
	machinesURL, err := url.Parse(out.MachinesURL)
	if err != nil || (machinesURL.Scheme != "http" && machinesURL.Scheme != "https") || machinesURL.Host == "" {
		return ClientConfiguration{}, errors.New("paperboat-server returned an invalid machines URL")
	}
	return out, nil
}
