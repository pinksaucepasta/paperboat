package teamidentity

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
)

// WorkOS is the part of the WorkOS API that team SSO and directory sync use (PLAN F19-02..06):
// organizations, Admin Portal links, the Events API, and SSO connections and directories.
// WorkOS owns IdP configuration; Paperboat reads state and never handles SAML or SCIM itself.
type WorkOS interface {
	CreateOrganization(ctx context.Context, name, externalID, key string) (string, error)
	DeleteOrganization(ctx context.Context, id string) error
	PortalLink(ctx context.Context, organization, intent, returnURL string) (string, error)
	Events(ctx context.Context, after string, limit int) ([]Event, string, error)
	Organization(ctx context.Context, id string) (OrganizationState, error)
}

// Event is one WorkOS event; only what routing needs is kept.
type Event struct {
	ID             string
	Type           string
	OrganizationID string
	DirectoryID    string
}

// OrganizationState is everything Paperboat mirrors about one team's organization.
type OrganizationState struct {
	Domains     []Domain
	Connections []Connection
	Directory   *Directory
	Users       []DirectoryUser
	Groups      []DirectoryGroup
}

type Domain struct {
	Domain string `json:"domain"`
	State  string `json:"state"`
	// Source is dns for a domain this server checks itself, by the TXT record named; empty for one at WorkOS.
	Source      string `json:"source,omitempty"`
	RecordName  string `json:"record_name,omitempty"`
	RecordValue string `json:"record_value,omitempty"`
}

type Connection struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	State string `json:"state"`
}

type Directory struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	State string `json:"state"`
}

type DirectoryUser struct {
	ID     string
	Email  string
	Active bool
	Groups []string
}

type DirectoryGroup struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// EventTypes are the WorkOS events that change a team's SSO or directory state.
var EventTypes = []string{
	"connection.activated", "connection.deactivated", "connection.deleted",
	"organization.updated", "organization_domain.verified", "organization_domain.verification_failed",
	"dsync.activated", "dsync.deleted",
	"dsync.user.created", "dsync.user.updated", "dsync.user.deleted",
	"dsync.group.created", "dsync.group.updated", "dsync.group.deleted",
	"dsync.group.user_added", "dsync.group.user_removed",
}

// MaxDirectoryUsers bounds one organization reconcile.
const MaxDirectoryUsers = 10000

type HTTPWorkOS struct {
	BaseURL, APIKey string
	Client          *http.Client
}

// ErrWorkOS is a failure of the provider call: the endpoint and status, a transport failure (Cause, Status 0) and, for a
// refusal (4xx), the provider's error code and a bounded, printable copy of its message. Nothing else of the provider body is kept: WorkOS names what it rejected (a domain,
// a name, a field), never a credential of ours.
type ErrWorkOS struct {
	Step   string
	Status int
	Code   string // provider error code, [A-Za-z0-9_.-]{1,64}; "" when absent or malformed
	Reason string // provider message, printable, at most maxRefusalReason runes; "" when absent
	Cause  error  // the transport error when the provider never answered
}

func (e ErrWorkOS) Unwrap() error { return e.Cause }

func (e ErrWorkOS) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("workos %s: %v", e.Step, e.Cause)
	}
	text := fmt.Sprintf("workos %s failed (HTTP %d)", e.Step, e.Status)
	if e.Code != "" {
		text += " " + e.Code
	}
	if e.Reason != "" {
		text += ": " + e.Reason
	}
	return text
}

// Rejected reports a refusal of the request itself (400, 409, 422): retrying it unchanged cannot succeed, so it is
// not provider unavailability (P-27). 401 and 403 mean this server's key, 404 a wrong endpoint or an organization
// gone on the provider's side, and 408/429 load: those stay server-side failures, like 5xx and transport errors,
// which support sees.
func (e ErrWorkOS) Rejected() bool {
	switch e.Status {
	case http.StatusBadRequest, http.StatusConflict, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

const maxRefusalReason = 200

var providerErrorCode = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// workOSRefusal reads the code and message of a WorkOS error body ({"code","message"}, {"error",
// "error_description"} or {"errors":[{"code","message"}]}); anything else yields nothing.
func workOSRefusal(raw []byte) (code, reason string) {
	var body struct {
		Code             string `json:"code"`
		Message          string `json:"message"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
		Errors           []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if len(raw) > maxResponse || json.Unmarshal(raw, &body) != nil {
		return "", ""
	}
	code, reason = cmp.Or(body.Code, body.Error), cmp.Or(body.Message, body.ErrorDescription)
	if len(body.Errors) > 0 {
		code, reason = cmp.Or(code, body.Errors[0].Code), cmp.Or(reason, body.Errors[0].Message)
	}
	if !providerErrorCode.MatchString(code) {
		code = ""
	}
	return code, printableReason(reason)
}

// printableReason keeps letters, marks, numbers, punctuation, symbols and single spaces, cut at maxRefusalReason
// runes: no control, format or bidirectional characters reach a log line, a terminal or the console.
func printableReason(text string) string {
	var out strings.Builder
	runes, space := 0, false
	for _, r := range text {
		if unicode.IsSpace(r) {
			space = out.Len() > 0
			continue
		}
		if !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S) {
			continue
		}
		if runes+1+boolInt(space) > maxRefusalReason {
			return strings.TrimSpace(out.String()) + "…"
		}
		if space {
			out.WriteByte(' ')
			runes, space = runes+1, false
		}
		out.WriteRune(r)
		runes++
	}
	return out.String()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

const maxResponse = 4 << 20

func (c HTTPWorkOS) do(ctx context.Context, step, method, path, key string, body, out any) error {
	if strings.TrimSpace(c.BaseURL) == "" || strings.TrimSpace(c.APIKey) == "" {
		return ErrNotConfigured
	}
	client := c.Client
	if client == nil {
		client = serverdiagnostics.DefaultProviderClient("workos")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	res, err := client.Do(req)
	if err != nil {
		return ErrWorkOS{Step: step, Cause: err}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil {
		return ErrWorkOS{Step: step, Cause: err}
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		failure := ErrWorkOS{Step: step, Status: res.StatusCode}
		if failure.Rejected() {
			failure.Code, failure.Reason = workOSRefusal(raw)
		}
		return failure
	}
	if len(raw) > maxResponse {
		return ErrWorkOS{Step: step + " (response too large)", Status: res.StatusCode}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return ErrWorkOS{Step: step + " (invalid response)", Status: res.StatusCode}
	}
	return nil
}

// CreateOrganization creates the team's organization with external_id = the team id. When WorkOS
// already has an organization with exactly that external_id (an earlier creation whose id was never
// stored, for example after a lost write or a restored database), that organization is returned
// instead: only this server sets external ids, and team ids are never reused.
func (c HTTPWorkOS) CreateOrganization(ctx context.Context, name, externalID, key string) (string, error) {
	var out struct{ ID string }
	err := c.do(ctx, "create organization", http.MethodPost, "/organizations", key, map[string]any{"name": name, "external_id": externalID}, &out)
	var werr ErrWorkOS
	if errors.As(err, &werr) && (werr.Status == http.StatusBadRequest || werr.Status == http.StatusConflict) && werr.Code == "external_id_already_used" &&
		externalID != "" && externalID != "." && externalID != ".." {
		var existing struct {
			ID         string `json:"id"`
			ExternalID string `json:"external_id"`
		}
		if lerr := c.do(ctx, "read organization by external id", http.MethodGet, "/organizations/external_id/"+url.PathEscape(externalID), "", nil, &existing); lerr != nil {
			return "", lerr
		}
		if existing.ExternalID != externalID || !strings.HasPrefix(existing.ID, "org_") {
			return "", err
		}
		return existing.ID, nil
	}
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(out.ID, "org_") {
		return "", ErrWorkOS{Step: "create organization (invalid id)", Status: 200}
	}
	return out.ID, nil
}

func (c HTTPWorkOS) DeleteOrganization(ctx context.Context, id string) error {
	err := c.do(ctx, "delete organization", http.MethodDelete, "/organizations/"+url.PathEscape(id), "", nil, nil)
	var e ErrWorkOS
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// PortalLink returns a short-lived Admin Portal link for one setup intent.
func (c HTTPWorkOS) PortalLink(ctx context.Context, organization, intent, returnURL string) (string, error) {
	var out struct{ Link string }
	body := map[string]any{"organization": organization, "intent": intent, "return_url": returnURL}
	if err := c.do(ctx, "generate portal link", http.MethodPost, "/portal/generate_link", "", body, &out); err != nil {
		return "", err
	}
	if u, err := url.Parse(out.Link); err != nil || u.Scheme != "https" || u.Host == "" {
		return "", ErrWorkOS{Step: "generate portal link (invalid link)", Status: 200}
	}
	return out.Link, nil
}

// Events reads events after the cursor, oldest first, and returns the next cursor.
func (c HTTPWorkOS) Events(ctx context.Context, after string, limit int) ([]Event, string, error) {
	q := url.Values{"limit": {fmt.Sprint(limit)}}
	for _, t := range EventTypes {
		q.Add("events[]", t)
	}
	if after != "" {
		q.Set("after", after)
	}
	var out struct {
		Data []struct {
			ID    string          `json:"id"`
			Event string          `json:"event"`
			Data  json.RawMessage `json:"data"`
		} `json:"data"`
		ListMetadata struct {
			After string `json:"after"`
		} `json:"list_metadata"`
	}
	if err := c.do(ctx, "list events", http.MethodGet, "/events?"+q.Encode(), "", nil, &out); err != nil {
		return nil, "", err
	}
	events := make([]Event, 0, len(out.Data))
	next := after
	for _, e := range out.Data {
		var data struct {
			OrganizationID string `json:"organization_id"`
			DirectoryID    string `json:"directory_id"`
			ID             string `json:"id"`
			User           struct {
				OrganizationID string `json:"organization_id"`
				DirectoryID    string `json:"directory_id"`
			} `json:"user"`
		}
		_ = json.Unmarshal(e.Data, &data)
		ev := Event{ID: e.ID, Type: e.Event, OrganizationID: data.OrganizationID, DirectoryID: data.DirectoryID}
		if ev.OrganizationID == "" {
			ev.OrganizationID = data.User.OrganizationID
		}
		if ev.DirectoryID == "" {
			ev.DirectoryID = data.User.DirectoryID
		}
		if strings.HasPrefix(e.Event, "organization.") && ev.OrganizationID == "" {
			ev.OrganizationID = data.ID
		}
		if strings.HasPrefix(e.Event, "dsync.") && !strings.HasPrefix(e.Event, "dsync.user") && !strings.HasPrefix(e.Event, "dsync.group") && ev.DirectoryID == "" {
			ev.DirectoryID = data.ID
		}
		events = append(events, ev)
		next = e.ID
	}
	return events, next, nil
}

// Organization reads the current SSO and directory state of one organization.
func (c HTTPWorkOS) Organization(ctx context.Context, id string) (OrganizationState, error) {
	var out OrganizationState
	var org struct {
		ID      string   `json:"id"`
		Domains []Domain `json:"domains"`
	}
	if err := c.do(ctx, "read organization", http.MethodGet, "/organizations/"+url.PathEscape(id), "", nil, &org); err != nil {
		return out, err
	}
	out.Domains = org.Domains
	var connections struct {
		Data []struct {
			ID    string `json:"id"`
			Type  string `json:"connection_type"`
			State string `json:"state"`
		} `json:"data"`
	}
	if err := c.do(ctx, "list connections", http.MethodGet, "/connections?limit=100&organization_id="+url.QueryEscape(id), "", nil, &connections); err != nil {
		return out, err
	}
	for _, conn := range connections.Data {
		out.Connections = append(out.Connections, Connection{ID: conn.ID, Type: conn.Type, State: conn.State})
	}
	var directories struct {
		Data []Directory `json:"data"`
	}
	if err := c.do(ctx, "list directories", http.MethodGet, "/directories?limit=10&organization_id="+url.QueryEscape(id), "", nil, &directories); err != nil {
		return out, err
	}
	for _, d := range directories.Data {
		if d.State == "linked" || d.State == "active" {
			dir := d
			out.Directory = &dir
			break
		}
	}
	if out.Directory == nil {
		return out, nil
	}
	if err := c.directoryGroups(ctx, out.Directory.ID, &out); err != nil {
		return out, err
	}
	return out, c.directoryUsers(ctx, out.Directory.ID, &out)
}

func (c HTTPWorkOS) directoryGroups(ctx context.Context, directory string, out *OrganizationState) error {
	after := ""
	for {
		var page struct {
			Data         []DirectoryGroup `json:"data"`
			ListMetadata struct {
				After string `json:"after"`
			} `json:"list_metadata"`
		}
		q := url.Values{"directory": {directory}, "limit": {"100"}}
		if after != "" {
			q.Set("after", after)
		}
		if err := c.do(ctx, "list directory groups", http.MethodGet, "/directory_groups?"+q.Encode(), "", nil, &page); err != nil {
			return err
		}
		out.Groups = append(out.Groups, page.Data...)
		if page.ListMetadata.After == "" || len(out.Groups) > MaxDirectoryUsers {
			return nil
		}
		after = page.ListMetadata.After
	}
}

// directoryUsers lists the directory's users, then each group's members: WorkOS no longer fills a
// directory user's groups, so membership comes only from listing users by group.
func (c HTTPWorkOS) directoryUsers(ctx context.Context, directory string, out *OrganizationState) error {
	index := map[string]int{}
	if err := c.eachDirectoryUser(ctx, url.Values{"directory": {directory}}, func(user DirectoryUser) error {
		index[user.ID] = len(out.Users)
		out.Users = append(out.Users, user)
		if len(out.Users) > MaxDirectoryUsers {
			return ErrDirectoryTooLarge
		}
		return nil
	}); err != nil {
		return err
	}
	for _, g := range out.Groups {
		if err := c.eachDirectoryUser(ctx, url.Values{"group": {g.ID}}, func(user DirectoryUser) error {
			if i, ok := index[user.ID]; ok {
				out.Users[i].Groups = append(out.Users[i].Groups, g.ID)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// eachDirectoryUser pages through GET /directory_users with filter (directory or group).
func (c HTTPWorkOS) eachDirectoryUser(ctx context.Context, filter url.Values, visit func(DirectoryUser) error) error {
	after := ""
	for {
		var page struct {
			Data []struct {
				ID     string `json:"id"`
				Email  string `json:"email"`
				State  string `json:"state"`
				Emails []struct {
					Primary bool   `json:"primary"`
					Value   string `json:"value"`
				} `json:"emails"`
			} `json:"data"`
			ListMetadata struct {
				After string `json:"after"`
			} `json:"list_metadata"`
		}
		q := url.Values{"limit": {"100"}}
		for k, v := range filter {
			q[k] = v
		}
		if after != "" {
			q.Set("after", after)
		}
		if err := c.do(ctx, "list directory users", http.MethodGet, "/directory_users?"+q.Encode(), "", nil, &page); err != nil {
			return err
		}
		for _, u := range page.Data {
			user := DirectoryUser{ID: u.ID, Email: strings.ToLower(strings.TrimSpace(u.Email)), Active: u.State == "active"}
			for _, e := range u.Emails {
				if user.Email == "" && e.Primary {
					user.Email = strings.ToLower(strings.TrimSpace(e.Value))
				}
			}
			if err := visit(user); err != nil {
				return err
			}
		}
		if page.ListMetadata.After == "" {
			return nil
		}
		after = page.ListMetadata.After
	}
}
