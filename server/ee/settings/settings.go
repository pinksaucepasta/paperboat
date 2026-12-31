// Package settings holds the configuration only server/ee reads: the WorkOS and Stripe credentials, addresses and
// switches, and the names of several server regions. They are part of the server's one configuration file and environment (config.Extension).
package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// Settings are written under the same names as the core's sections.
type Settings struct {
	// RegionalDomain names each server region's API origin, https://<region>.<regional_domain>; empty publishes no
	// control regions. RegionalHTTPSAddress is where a regional server serves its name (empty: :443).
	RegionalDomain       string `json:"regional_domain"`
	RegionalHTTPSAddress string `json:"regional_https_address"`

	Billing   Billing   `json:"billing"`
	Business  Business  `json:"business"`
	Providers Providers `json:"providers"`
	Secrets   Secrets   `json:"secrets"`
}

type Billing struct {
	PersonalPortalConfigurationID string `json:"personal_portal_configuration_id,omitempty"`
	TeamPortalConfigurationID     string `json:"team_portal_configuration_id,omitempty"`
}

type Business struct {
	// WorkOSEventPoll is how often the WorkOS Events API is read for SSO and directory changes.
	WorkOSEventPoll time.Duration `json:"workos_event_poll"`
	// StripeTax turns on Stripe Tax calculation; the user flips it once tax registrations exist.
	StripeTax bool `json:"stripe_tax"`
}

type Providers struct {
	WorkOS config.ProviderConfig `json:"workos"`
	Stripe config.ProviderConfig `json:"stripe"`
	// Google and Microsoft are the issuer addresses of a team's company sign-in there; Microsoft's is followed by the tenant.
	Google    config.ProviderConfig `json:"google"`
	Microsoft config.ProviderConfig `json:"microsoft"`
	// GoogleDirectory is where the people and groups of a team's Google Workspace are read.
	GoogleDirectory GoogleDirectory `json:"google_directory"`
}

// GoogleDirectory is Google's Directory API and where a service account gets its token for it.
type GoogleDirectory struct {
	BaseURL  string `json:"base_url"`
	TokenURL string `json:"token_url"`
}

type Secrets struct {
	WorkOSAPIKey        string `json:"workos_api_key"`
	WorkOSClientID      string `json:"workos_client_id"`
	WorkOSActionsSecret string `json:"workos_actions_secret"`
	StripeAPIKey        string `json:"stripe_api_key"`
	StripeWebhookSecret string `json:"stripe_webhook_secret"`
}

// New returns the defaults.
func New() *Settings {
	return &Settings{
		Business: Business{WorkOSEventPoll: 5 * time.Second},
		Providers: Providers{
			WorkOS: config.ProviderConfig{BaseURL: "https://api.workos.com"},
			Stripe: config.ProviderConfig{BaseURL: "https://api.stripe.com"},
			Google: config.ProviderConfig{BaseURL: "https://accounts.google.com"}, Microsoft: config.ProviderConfig{BaseURL: "https://login.microsoftonline.com"},
			GoogleDirectory: GoogleDirectory{BaseURL: "https://admin.googleapis.com", TokenURL: "https://oauth2.googleapis.com/token"},
		},
	}
}

// Of returns the settings loaded with cfg, or the defaults.
func Of(cfg config.Config) *Settings {
	if s, ok := cfg.Extension.(*Settings); ok {
		return s
	}
	return New()
}

func (s *Settings) Load(file []byte, env config.Env) error {
	if file != nil {
		if err := json.Unmarshal(file, s); err != nil {
			return fmt.Errorf("parse config file: %w", err)
		}
	}
	setString, setSecret := env.String, env.Secret
	if value, ok := env.Lookup("PAPERBOAT_BILLING_STRIPE_TAX"); ok {
		on, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("PAPERBOAT_BILLING_STRIPE_TAX must be true or false")
		}
		s.Business.StripeTax = on
	}
	setString("PAPERBOAT_REGIONAL_DOMAIN", &s.RegionalDomain)
	setString("PAPERBOAT_REGIONAL_HTTPS_ADDRESS", &s.RegionalHTTPSAddress)
	setString("PAPERBOAT_STRIPE_PERSONAL_PORTAL_CONFIGURATION_ID", &s.Billing.PersonalPortalConfigurationID)
	setString("PAPERBOAT_STRIPE_TEAM_PORTAL_CONFIGURATION_ID", &s.Billing.TeamPortalConfigurationID)
	if err := setSecret("PAPERBOAT_WORKOS_API_KEY", &s.Secrets.WorkOSAPIKey); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_WORKOS_CLIENT_ID", &s.Secrets.WorkOSClientID); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_WORKOS_ACTIONS_SECRET", &s.Secrets.WorkOSActionsSecret); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_STRIPE_API_KEY", &s.Secrets.StripeAPIKey); err != nil {
		return err
	}
	return setSecret("PAPERBOAT_STRIPE_WEBHOOK_SECRET", &s.Secrets.StripeWebhookSecret)
}

func (s *Settings) Validate(c config.Config) error {
	var errs []error
	if d := s.RegionalDomain; d != "" && (!config.ValidBaseDomain(d) || net.ParseIP(d) != nil) {
		errs = append(errs, errors.New("regional_domain must be a domain name"))
	}
	if s.Business.WorkOSEventPoll < time.Second {
		errs = append(errs, errors.New("business WorkOS event poll must be at least one second"))
	}
	clientID, apiKey := strings.TrimSpace(s.Secrets.WorkOSClientID), strings.TrimSpace(s.Secrets.WorkOSAPIKey)
	if (clientID == "") != (apiKey == "") {
		errs = append(errs, errors.New("WorkOS client ID and API key must be configured together"))
	}
	if strings.TrimSpace(c.MCP.AuthorizationServer) != "" && apiKey == "" {
		errs = append(errs, errors.New("the hosted MCP endpoint needs the WorkOS API key, to revoke expired authorizations"))
	}
	if clientID != "" && apiKey != "" {
		providerURL, err := url.Parse(s.Providers.WorkOS.BaseURL)
		if err != nil || providerURL.Scheme != "https" || !strings.EqualFold(providerURL.Host, "api.workos.com") || providerURL.Path != "" && providerURL.Path != "/" || providerURL.RawQuery != "" || providerURL.Fragment != "" || providerURL.User != nil {
			errs = append(errs, errors.New("WorkOS base URL must be https://api.workos.com"))
		}
	}
	if c.Environment == config.EnvironmentProduction { // without one of them people cannot sign in, sign up or pay, and nobody notices at the start
		for _, secret := range [][2]string{
			{"PAPERBOAT_WORKOS_CLIENT_ID", clientID}, {"PAPERBOAT_WORKOS_API_KEY", apiKey},
			{"PAPERBOAT_WORKOS_ACTIONS_SECRET", s.Secrets.WorkOSActionsSecret},
			{"PAPERBOAT_STRIPE_API_KEY", s.Secrets.StripeAPIKey}, {"PAPERBOAT_STRIPE_WEBHOOK_SECRET", s.Secrets.StripeWebhookSecret},
		} {
			if strings.TrimSpace(secret[1]) == "" {
				errs = append(errs, errors.New(secret[0]+" is required in production"))
			}
		}
	}
	return errors.Join(errs...)
}

func (s *Settings) Redacted() config.Extension {
	r := *s
	r.Secrets = Secrets{
		WorkOSAPIKey:        config.Redact(s.Secrets.WorkOSAPIKey),
		WorkOSClientID:      config.Redact(s.Secrets.WorkOSClientID),
		WorkOSActionsSecret: config.Redact(s.Secrets.WorkOSActionsSecret),
		StripeAPIKey:        config.Redact(s.Secrets.StripeAPIKey),
		StripeWebhookSecret: config.Redact(s.Secrets.StripeWebhookSecret),
	}
	return &r
}
