package config

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

func (c Config) validateOperatorIntegrations() error {
	if err := c.validateAnalytics(); err != nil {
		return err
	}
	if token := c.Secrets.StatusNodesToken; token != "" && (len(token) < 32 || len(token) > 512 || strings.TrimSpace(token) != token) {
		return errors.New("the status inventory token must be 32–512 bytes without leading or trailing whitespace")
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
