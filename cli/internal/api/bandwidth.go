package api

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// WorkspaceBandwidth is the fair-use state reported by Billing.
type WorkspaceBandwidth struct {
	Throttled    bool      `json:"throttled"`
	SlowMbit     float64   `json:"throttle_mbit"`
	AllowanceEnd time.Time `json:"allowance_period_end"`
}

func (c *Client) WorkspaceBandwidth(ctx context.Context, teamID string) (WorkspaceBandwidth, error) {
	path := "/v1/billing/workspaces/personal"
	if teamID != "" {
		path = "/v1/billing/workspaces/teams/" + url.PathEscape(teamID)
	}
	var bandwidth WorkspaceBandwidth
	err := c.do(ctx, http.MethodGet, path, nil, &bandwidth)
	return bandwidth, err
}

// WorkspaceLimit is one cap Billing reports. Limit is nil where unlimited; Min is a range's lower bound.
type WorkspaceLimit struct {
	Used  int  `json:"used"`
	Limit *int `json:"limit"`
	Min   *int `json:"min,omitempty"`
}

// WorkspaceLimits is the caps of a Billing overview, by kind (such as "seats").
type WorkspaceLimits struct {
	Limits map[string]WorkspaceLimit `json:"limits"`
}

// PersonalWorkspaceLimits returns the caps in the personal Billing overview.
func (c *Client) PersonalWorkspaceLimits(ctx context.Context) (WorkspaceLimits, error) {
	var limits WorkspaceLimits
	err := c.do(ctx, http.MethodGet, "/v1/billing/workspaces/personal", nil, &limits)
	return limits, err
}
