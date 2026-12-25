package api

import (
	"context"
	"net/http"
	"net/url"
)

// Audiences of a viewer policy. ViewerAudienceSpecificEmails is an allow list: exact addresses and "*@domain" entries.
const (
	ViewerAudienceOwner          = "owner"
	ViewerAudiencePublic         = "public"
	ViewerAudienceSpecificEmails = "specific_emails"
	ViewerAudienceEmailDomain    = "email_domain"
)

// ViewerPolicy is who may open one tunnel in a browser.
type ViewerPolicy struct {
	Audience      string   `json:"audience,omitempty"`
	AllowedEmails []string `json:"allowed_emails,omitempty"`
	EmailDomain   string   `json:"email_domain,omitempty"`
	Generation    int64    `json:"generation"`
	Configured    bool     `json:"configured"`
}

// ViewerPolicyInput replaces a tunnel's whole policy; ExpectedGeneration is 0 for the first save.
type ViewerPolicyInput struct {
	Audience           string   `json:"audience"`
	AllowedEmails      []string `json:"allowed_emails,omitempty"`
	ExpectedGeneration int64    `json:"expected_generation"`
}

func viewerPolicyPath(tunnelID string) string {
	return "/v1/browser-access/policies/tunnel/" + url.PathEscape(tunnelID)
}

func (c *Client) GetViewerPolicy(ctx context.Context, tunnelID string) (ViewerPolicy, error) {
	var out ViewerPolicy
	err := c.do(ctx, http.MethodGet, viewerPolicyPath(tunnelID), nil, &out)
	return out, err
}

func (c *Client) SetViewerPolicy(ctx context.Context, tunnelID string, input ViewerPolicyInput) (ViewerPolicy, error) {
	var out ViewerPolicy
	err := c.do(ctx, http.MethodPut, viewerPolicyPath(tunnelID), input, &out)
	return out, err
}
