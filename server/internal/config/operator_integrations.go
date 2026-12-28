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
		u, e := url.Parse(r.APIBaseURL) // the tracker's address is configuration; there is no default host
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
			return errors.New("the error tracker needs all four: PAPERBOAT_SENTRY_API_BASE_URL (its https address), PAPERBOAT_SENTRY_ORGANIZATION, PAPERBOAT_SENTRY_PROJECTS (1 to 8 names) and PAPERBOAT_SENTRY_API_TOKEN_FILE")
		}
	}
	if err := c.validateAnalytics(); err != nil {
		return err
	}
	if token := c.Secrets.StatusNodesToken; token != "" && (len(token) < 32 || len(token) > 512 || strings.TrimSpace(token) != token) {
		return errors.New("the status inventory token must be 32–512 bytes without leading or trailing whitespace")
	}
	if token := c.Secrets.TestFixturesToken; token != "" && (len(token) < 32 || len(token) > 512) || c.TestFixtures.Domain != "" && (c.Secrets.TestFixturesToken == "" || !validEndpointBaseDomain(c.TestFixtures.Domain)) {
		return errors.New("test fixtures need a token of 32–512 bytes, and test DNS a valid domain together with it")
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
