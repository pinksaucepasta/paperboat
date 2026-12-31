package api

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Workspace policy and API token types follow shared/policy/README.md ("HTTP API",
// "API tokens"). {ws} in every path is "personal" or the team slug.

type PolicyError struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type PolicyNames struct {
	Users    []string `json:"users"`
	Machines []string `json:"machines"`
	Tunnels  []string `json:"tunnels"`
	Tags     []string `json:"tags"`
	Groups   []string `json:"groups"`
}

type Policy struct {
	Workspace           string      `json:"workspace"`
	Version             int64       `json:"version"`
	Policy              string      `json:"policy"`
	Digest              string      `json:"digest"`
	UpdatedAt           time.Time   `json:"updated_at"`
	UpdatedBy           string      `json:"updated_by"`
	UpdatedWithAPIToken string      `json:"updated_with_api_token,omitempty"`
	Message             string      `json:"message"`
	CanEdit             string      `json:"can_edit"`
	Names               PolicyNames `json:"names"`
	Warnings            []string    `json:"warnings,omitempty"`
}

type PolicyChange struct {
	Change  string   `json:"change"`
	Subject string   `json:"subject"`
	Target  string   `json:"target"`
	Action  string   `json:"action"`
	Ports   string   `json:"ports,omitempty"` // "5432" or "22,8000-8080": the server's one-string form
	Rules   []string `json:"rules,omitempty"`
}

type PolicyTestCounts struct {
	Passed int `json:"passed"`
	Failed int `json:"failed"`
}

type PolicyValidation struct {
	Valid         bool             `json:"valid"`
	Errors        []PolicyError    `json:"errors"`
	Tests         PolicyTestCounts `json:"tests"`
	AccessChanges []PolicyChange   `json:"access_changes"`
	Confirm       string           `json:"confirm"`
}

type PolicyDecision struct {
	Allowed   bool     `json:"allowed"`
	Reason    string   `json:"reason"`
	Rules     []string `json:"rules"`
	Guardrail string   `json:"guardrail,omitempty"`
	// KeyDelivered is false when the team ENV is allowed but the member has no key yet.
	KeyDelivered *bool `json:"key_delivered,omitempty"`
	// HoldFiles: for files on a team machine, which machines may hold them while it is offline.
	HoldFiles string `json:"hold_files,omitempty"`
}

type PolicyAccess struct {
	Subject string   `json:"subject"`
	Target  string   `json:"target"`
	Action  string   `json:"action"`
	Ports   string   `json:"ports,omitempty"`
	Reason  string   `json:"reason"`
	Rules   []string `json:"rules,omitempty"`
	Except  []string `json:"except,omitempty"` // what denies close inside a published network
}

type PolicyExplanation struct {
	Decision *PolicyDecision `json:"decision,omitempty"`
	WhoCan   []PolicyAccess  `json:"who_can,omitempty"`
	WhatCan  []PolicyAccess  `json:"what_can,omitempty"`
}

type PolicyExplainRequest struct {
	Policy   string `json:"policy,omitempty"`
	Src      string `json:"src,omitempty"`
	Dst      string `json:"dst,omitempty"`
	Action   string `json:"action,omitempty"`
	Port     int    `json:"port,omitempty"`
	APIToken string `json:"api_token,omitempty"`
}

type PolicyVersion struct {
	Version   int64     `json:"version"`
	Digest    string    `json:"digest"`
	CreatedAt time.Time `json:"created_at"`
	Author    string    `json:"author"`
	APIToken  string    `json:"api_token,omitempty"`
	Message   string    `json:"message"`
	Gained    int       `json:"gained"`
	Lost      int       `json:"lost"`
	Kind      string    `json:"kind"`
}

// PolicySave is the PUT body; Restore uses the same fields plus the version to restore.
type PolicySave struct {
	Policy          string `json:"policy,omitempty"`
	Version         int64  `json:"version,omitempty"`
	ExpectedVersion int64  `json:"expected_version"`
	Message         string `json:"message,omitempty"`
	Confirm         string `json:"confirm,omitempty"`
}

type APITokenScope struct {
	Dst   []string `json:"dst"`
	Allow []string `json:"allow"`
	Ports []any    `json:"ports,omitempty"`
}

type APIToken struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Workspace  string          `json:"workspace"`
	CreatedBy  string          `json:"created_by"`
	CreatedAt  time.Time       `json:"created_at"`
	ExpiresAt  time.Time       `json:"expires_at"`
	LastUsedAt *time.Time      `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time      `json:"revoked_at,omitempty"`
	Scope      []APITokenScope `json:"scope,omitempty"`
	// Permissions is "read" or "change" by area of the workspace.
	Permissions map[string]string `json:"permissions,omitempty"`
}

type APITokenCreate struct {
	Name          string            `json:"name"`
	ExpiresInDays int               `json:"expires_in_days"`
	Scope         json.RawMessage   `json:"scope,omitempty"`
	Permissions   map[string]string `json:"permissions,omitempty"`
}

type APITokenCreated struct {
	APIToken APIToken `json:"api_token"`
	Secret   string   `json:"secret"`
}

// PolicyErrorDetails is the typed form of a policy error's details: the validation errors
// (422 invalid_policy, invalid_api_token_scope) and the unconfirmed change list (412).
type PolicyErrorDetails struct {
	Errors        []PolicyError  `json:"errors"`
	AccessChanges []PolicyChange `json:"access_changes"`
	Confirm       string         `json:"confirm"`
}

// PolicyDetails decodes err's details when err is an API error with the given code.
func PolicyDetails(err error, code string) (PolicyErrorDetails, bool) {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != code {
		return PolicyErrorDetails{}, false
	}
	var out PolicyErrorDetails
	encoded, marshalErr := json.Marshal(apiErr.Details)
	if marshalErr != nil || json.Unmarshal(encoded, &out) != nil {
		return PolicyErrorDetails{}, true
	}
	return out, true
}

func workspacePath(ws, rest string) string {
	return "/v1/workspaces/" + url.PathEscape(ws) + rest
}

// GetPolicy reads the saved policy; version 0 means the current one.
func (c *Client) GetPolicy(ctx context.Context, ws string, version int64) (out Policy, err error) {
	path := workspacePath(ws, "/policy")
	if version > 0 {
		path += "?version=" + strconv.FormatInt(version, 10)
	}
	err = c.do(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

func (c *Client) ValidatePolicy(ctx context.Context, ws, text string) (out PolicyValidation, err error) {
	err = c.do(ctx, http.MethodPost, workspacePath(ws, "/policy/validate"), map[string]string{"policy": text}, &out)
	return out, err
}

func (c *Client) SavePolicy(ctx context.Context, ws string, in PolicySave) (out Policy, err error) {
	in.Version = 0
	err = c.do(ctx, http.MethodPut, workspacePath(ws, "/policy"), in, &out)
	return out, err
}

func (c *Client) RestorePolicy(ctx context.Context, ws string, in PolicySave) (out Policy, err error) {
	in.Policy = ""
	err = c.do(ctx, http.MethodPost, workspacePath(ws, "/policy/restore"), in, &out)
	return out, err
}

func (c *Client) ExplainPolicy(ctx context.Context, ws string, in PolicyExplainRequest) (out PolicyExplanation, err error) {
	err = c.do(ctx, http.MethodPost, workspacePath(ws, "/policy/explain"), in, &out)
	return out, err
}

// PolicyVersionPage is one keyset page of a policy's saved versions, newest first; Total counts all of them.
type PolicyVersionPage struct {
	Versions   []PolicyVersion `json:"items"`
	Total      int             `json:"total"`
	NextCursor string          `json:"next_cursor"`
}

// PolicyVersions reads one page of at most limit versions after cursor ("" for the first page).
func (c *Client) PolicyVersions(ctx context.Context, ws string, limit int, cursor string) (PolicyVersionPage, error) {
	var out PolicyVersionPage
	query, err := pageQuery(cursor, limit)
	if err != nil {
		return out, err
	}
	err = c.do(ctx, http.MethodGet, workspacePath(ws, "/policy/versions")+query, nil, &out)
	return out, err
}

// CreateAPIToken sends one Idempotency-Key with every attempt: a create whose response was lost,
// or whose connection failed, is sent again and the server answers with the same token and
// once-shown secret instead of a second token (F21-12).
func (c *Client) CreateAPIToken(ctx context.Context, ws string, in APITokenCreate) (out APITokenCreated, err error) {
	key := make([]byte, 16)
	if _, err = cryptorand.Read(key); err != nil {
		return out, err
	}
	headers := http.Header{"Idempotency-Key": []string{"pbtok_" + hex.EncodeToString(key)}}
	for attempt := 0; attempt < readRetryAttempts; attempt++ {
		if attempt > 0 && !sleepContext(ctx, readRetryDelay(attempt)) {
			return out, errors.Join(err, ctx.Err())
		}
		err = c.doWithHeaders(ctx, http.MethodPost, workspacePath(ws, "/api-tokens"), in, &out, headers)
		var lost *ResponseLostError
		var transport *url.Error
		if err == nil || !(errors.As(err, &lost) || errors.As(err, &transport)) {
			return out, err
		}
	}
	return out, err
}

// APITokenPage is one keyset page of a workspace's tokens, newest first; Total counts all of them.
type APITokenPage struct {
	APITokens  []APIToken `json:"items"`
	Total      int        `json:"total"`
	NextCursor string     `json:"next_cursor"`
}

// APITokens reads one page of at most limit tokens after cursor ("" for the first page).
func (c *Client) APITokens(ctx context.Context, ws string, limit int, cursor string) (APITokenPage, error) {
	var out APITokenPage
	query, err := pageQuery(cursor, limit)
	if err != nil {
		return out, err
	}
	err = c.do(ctx, http.MethodGet, workspacePath(ws, "/api-tokens")+query, nil, &out)
	return out, err
}

func (c *Client) RevokeAPIToken(ctx context.Context, ws, id string) (APIToken, error) {
	var out struct {
		APIToken APIToken `json:"api_token"`
	}
	err := c.do(ctx, http.MethodDelete, workspacePath(ws, "/api-tokens/"+url.PathEscape(id)), nil, &out)
	return out.APIToken, err
}

// MachineTagsView is the answer to a machine tag change: the machine's tags and the new
// policy version.
type MachineTagsView struct {
	Tags          []string `json:"tags"`
	PolicyVersion int64    `json:"policy_version"`
}

type MachineTagsRequest struct {
	Tags            []string `json:"tags"`
	ExpectedVersion int64    `json:"expected_version"`
	Confirm         string   `json:"confirm,omitempty"`
}

// SetMachineTags makes a machine of workspace ws carry exactly in.Tags (a new policy version).
func (c *Client) SetMachineTags(ctx context.Context, ws, machineID string, in MachineTagsRequest) (out MachineTagsView, err error) {
	if in.Tags == nil {
		in.Tags = []string{}
	}
	err = c.do(ctx, http.MethodPut, workspacePath(ws, "/machines/"+url.PathEscape(machineID)+"/tags"), in, &out)
	return out, err
}
