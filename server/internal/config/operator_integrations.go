package config

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

var operatorIntegrationID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func (c Config) validateOperatorIntegrations() error {
	r := c.Reporting
	if r.APIBaseURL != "" || r.Organization != "" || len(r.Projects) != 0 || c.Secrets.SentryAPIToken != "" {
		base := r.APIBaseURL
		if base == "" {
			base = "https://sentry.io"
		}
		u, e := url.Parse(base)
		seen := make(map[string]struct{}, len(r.Projects))
		projectsOK := len(r.Projects) >= 1 && len(r.Projects) <= 8
		for _, project := range r.Projects {
			_, duplicate := seen[project]
			if !operatorIntegrationID.MatchString(project) || strings.TrimSpace(project) != project || duplicate {
				projectsOK = false
			}
			seen[project] = struct{}{}
		}
		if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" || !operatorIntegrationID.MatchString(r.Organization) || !projectsOK || len(c.Secrets.SentryAPIToken) < 1 || len(c.Secrets.SentryAPIToken) > 4096 {
			return errors.New("Sentry admin API requires an HTTPS origin, organization slug, 1–8 unique project slugs and API token")
		}
	}
	if err := c.validateAnalytics(); err != nil {
		return err
	}
	for _, token := range []string{c.Secrets.StatusNodesToken, c.Secrets.HealthReportToken} {
		if token != "" && (len(token) < 32 || len(token) > 512 || strings.TrimSpace(token) != token) {
			return errors.New("the status inventory and health report tokens must be 32–512 bytes without leading or trailing whitespace")
		}
	}
	if c.Secrets.StatusNodesToken != "" && c.Secrets.StatusNodesToken == c.Secrets.HealthReportToken {
		return errors.New("the status inventory and health report tokens must be different credentials")
	}
	if token := c.Secrets.TestFixturesToken; token != "" && (len(token) < 32 || len(token) > 512) || (c.TestFixtures.Domain != "" || c.TestFixtures.ZoneID != "") && (c.Secrets.TestFixturesToken == "" || !validEndpointBaseDomain(c.TestFixtures.Domain) || !validConfigMetadata(c.TestFixtures.ZoneID, 128)) {
		return errors.New("test fixtures need a token of 32–512 bytes, and test DNS a valid domain and zone id together with it")
	}
	return nil
}

// validateAnalytics: the PostHog read integration is all or nothing, over HTTPS, with a numeric project id.
func (c Config) validateAnalytics() error {
	a, key := c.Analytics, c.Secrets.PostHogPersonalKey
	if (a.PostHogCaptureHost == "") != (a.PostHogCaptureKey == "") || a.PostHogCaptureHost != "" && !httpsOrigin(a.PostHogCaptureHost) || strings.ContainsAny(a.PostHogCaptureKey, " \t\r\n") {
		return errors.New("PostHog capture needs an HTTPS origin and the project's capture key together")
	}
	if a.PostHogHost == "" && a.PostHogProjectID == "" && key == "" {
		return nil
	}
	if !httpsOrigin(a.PostHogHost) ||
		!analyticsProjectID.MatchString(a.PostHogProjectID) || len(key) < 1 || len(key) > 512 || strings.ContainsAny(key, " \t\r\n") {
		return errors.New("PostHog analytics needs an HTTPS origin, a numeric project id (or @current) and a personal API key together")
	}
	return nil
}

func httpsOrigin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && (u.Path == "" || u.Path == "/")
}

// A numeric project id, or @current: PostHog resolves it to the one project a project-scoped personal key belongs to.
var analyticsProjectID = regexp.MustCompile(`^([0-9]{1,20}|@current)$`)
