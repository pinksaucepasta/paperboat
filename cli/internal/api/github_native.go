package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"
)

type GitHubNativeLink struct {
	ID                  string    `json:"id"`
	State               string    `json:"state"`
	BrowserURL          string    `json:"browser_url,omitempty"`
	ExpiresAt           time.Time `json:"expires_at"`
	PollIntervalSeconds int       `json:"poll_interval_seconds,omitempty"`
}

func (c *Client) StartGitHubNativeLink(ctx context.Context) (GitHubNativeLink, error) {
	var out GitHubNativeLink
	err := c.do(ctx, http.MethodPost, "/v1/github/native-links", map[string]any{}, &out)
	if err != nil {
		return out, err
	}
	configuration, err := c.ClientConfiguration(ctx)
	if err != nil {
		return out, err
	}
	// The console's page for this request (server: StartNativeLink); its one-use token is the fragment.
	console, consoleErr := url.Parse(configuration.ConsoleURL)
	browser, parseErr := url.Parse(out.BrowserURL)
	if consoleErr != nil || parseErr != nil || out.ID == "" || out.State != "pending" || out.ExpiresAt.IsZero() || console.Host == "" || browser.Scheme != console.Scheme || browser.Host != console.Host || browser.User != nil || browser.Fragment == "" || browser.Path != "/github/connect" || browser.Query().Get("link") != out.ID {
		return out, errors.New("control plane returned an invalid GitHub connection handoff")
	}
	return out, nil
}

func (c *Client) GitHubNativeLinkStatus(ctx context.Context, id string) (GitHubNativeLink, error) {
	var out GitHubNativeLink
	err := c.do(ctx, http.MethodGet, "/v1/github/native-links/"+url.PathEscape(id), nil, &out)
	return out, err
}

func (c *Client) CancelGitHubNativeLink(ctx context.Context, id string) (GitHubNativeLink, error) {
	var out GitHubNativeLink
	err := c.do(ctx, http.MethodDelete, "/v1/github/native-links/"+url.PathEscape(id), nil, &out)
	return out, err
}
