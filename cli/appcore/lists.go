//go:build linux

package appcore

import (
	"context"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// The lists below page the way the console's Terminals and Tunnels pages do (console/lib/terminal/queries.ts,
// console/lib/tunnels.ts): terminals by offset, tunnels by the server's cursor, 50 a page, each answer with
// the server's total. machineId limits a list to one machine (the machine page's tabs); without it a list is global.
const (
	defaultListLimit = 50
	maxListLimit     = 200 // the server's page maximum
	maxSearchBytes   = 160 // the server refuses a longer q, counted in bytes
)

// listFilters reads the arguments every list shares. It refuses what the server would refuse, so the person sees one
// sentence instead of a server error.
func (a arguments) listFilters() (url.Values, int, error) {
	n := a.integer("limit")
	if n < 0 || n > maxListLimit {
		return nil, 0, failure("invalid_request", "That page size is not allowed. Update the app.", nil)
	}
	limit := int(n)
	if limit == 0 {
		limit = defaultListLimit
	}
	filters := url.Values{}
	if q := a.str("q"); q != "" {
		if len(q) > maxSearchBytes || strings.ContainsRune(q, 0) {
			return nil, 0, failure("invalid_request", "That search is too long. Shorten it.", nil)
		}
		filters.Set("q", q)
	}
	if id := a.str("machineId"); id != "" {
		filters.Set("machine_id", id)
	}
	return filters, limit, nil
}

// listClient is the scoped client a list page is read with, and done checks the reply is still the signed-in
// selection's before it goes out (stillCurrent); the page also carries client.Workspace().
func (c *Core) listClient() (client *api.Client, ctx context.Context, cancel context.CancelFunc, done func() error, err error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	client, scope, err := c.scopedClient(s)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	ctx, cancel = context.WithTimeout(c.lifetime, 30*time.Second)
	return client, ctx, cancel, func() error { return c.stillCurrent(s, scope) }, nil
}

// terminalsList is one page of terminal sessions: open ones, or closed ones with closed=true.
func (c *Core) terminalsList(a arguments) (any, error) {
	filters, limit, err := a.listFilters()
	if err != nil {
		return nil, err
	}
	n := a.integer("offset")
	if n < 0 || n > math.MaxInt32 { // the server's offset maximum; checked before narrowing to int on 32-bit Android
		return nil, failure("invalid_request", "That page is not allowed. Update the app.", nil)
	}
	offset := int(n)
	closed, _ := a["closed"].(bool)
	filters.Set("closed", boolWord(closed))
	client, ctx, cancel, done, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	sessions, total, next, err := client.SharedTerminalSessionsOffsetPage(ctx, filters, limit, offset)
	if err != nil {
		return nil, apiFailure("Paperboat could not list your terminals", err)
	}
	if err := done(); err != nil {
		return nil, err
	}
	return map[string]any{"sessions": terminalRows(sessions), "total": total, "nextOffset": next, "workspace": client.Workspace()}, nil
}

func terminalRows(sessions []api.SharedTerminalSession) []map[string]any {
	rows := make([]map[string]any, 0, len(sessions))
	for _, s := range sessions {
		state := s.State
		if s.InUse && state == "running" {
			state = "attached" // as after the machine's details
		}
		row := map[string]any{"id": s.ID, "name": s.Name, "named": s.Named, "machineId": s.Target.MachineID, "machine": s.Machine, "state": state,
			"createdAt": s.CreatedAt.UTC().Format(time.RFC3339), "shared": !s.CanManage}
		if s.LastActiveAt != nil {
			row["lastActiveAt"] = s.LastActiveAt.UTC().Format(time.RFC3339)
		}
		rows = append(rows, row)
	}
	return rows
}

// idList is the rows of one list an app asks more about.
func idList(a arguments) ([]string, error) {
	raw, _ := a["ids"].([]any)
	ids := make([]string, 0, len(raw))
	for _, value := range raw {
		if id, ok := value.(string); ok && id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 || len(ids) != len(raw) || len(ids) > maxListLimit {
		return nil, failure("invalid_request", "That list is not allowed. Update the app.", nil)
	}
	return ids, nil
}

// terminalsDetails is what the machines of listed terminals say about them, read from each over the app's encrypted
// stream; Paperboat's servers only sign the question. The list shows its rows first and asks this for the rest.
func (c *Core) terminalsDetails(a arguments) (any, error) {
	ids, err := idList(a)
	if err != nil {
		return nil, err
	}
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	client, ctx, cancel, done, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	grants, err := client.TerminalDetailGrants(ctx, ids)
	if err != nil {
		return nil, apiFailure("Paperboat could not ask your machines what their terminals show", err)
	}
	details := tunnel.ReadTerminalDetails(ctx, s.tunnel, grants)
	if err := done(); err != nil {
		return nil, err
	}
	return map[string]any{"sessions": terminalDetailRows(details)}, nil
}

func terminalDetailRows(details map[string]terminaldetails.Session) map[string]any {
	rows := map[string]any{}
	for id, d := range details {
		row := map[string]any{"title": d.Title, "folder": firstNonEmpty(d.CurrentDirectory, d.StartedIn), "running": d.ForegroundProcess, "status": d.Status}
		if d.Participants != nil {
			row["attached"] = len(*d.Participants)
		}
		rows[id] = row
	}
	return rows
}

// tunnelsList is one page of the workspace's tunnels, or with "ended" of those that ended: the console's one list.
func (c *Core) tunnelsList(a arguments) (any, error) {
	filters, limit, err := a.listFilters()
	if err != nil {
		return nil, err
	}
	ended, _ := a["ended"].(bool)
	if ended {
		filters.Set("state", "ended")
	}
	if id := a.str("serviceId"); id != "" {
		filters.Set("service_id", id)
	}
	client, ctx, cancel, done, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	page, err := client.ListTunnelsV1(ctx, a.str("cursor"), limit, filters)
	if err != nil {
		return nil, apiFailure("Paperboat could not list your tunnels", err)
	}
	if err := done(); err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(page.Items))
	for _, t := range page.Items {
		items = append(items, tunnelRow(t, ended, s.profile.Account.ID))
	}
	return map[string]any{"items": items, "total": page.Total, "nextCursor": page.NextCursor, "workspace": client.Workspace()}, nil
}

// tunnelRow is one tunnel as the app shows it to the account me.
func tunnelRow(t api.Tunnel, ended bool, me string) map[string]any {
	address, target, name, status := t.StableEndpoint, "", t.Name, t.SummaryCode // host:port when it serves only TCP or UDP ports, which no browser opens
	if strings.Contains(address, "://") {
		address = publicURL(address)
	}
	port, files := false, false
	if t.Target != nil {
		target, port = t.Target.Address, t.Target.Scheme == "tcp" || t.Target.Scheme == "udp"
		if t.Target.Scheme == "file" { // files of the machine: the app says so, their ids say nothing
			files, target = true, ""
		}
	}
	if t.Lease != nil {
		name, status, port = "", leaseStatus(t.Lease.State), false
		if t.SummaryCode == "connector_offline" {
			status = t.SummaryCode
		}
	}
	access, maker := whoOpens(t.AccessMode, t.EffectiveAccess, t.AllowedViewers, t.OpenToAccessRules, port), t.AccountID
	if t.OwnerTeamID != "" {
		maker = t.CreatedByActorID
	}
	if access == "me" && !port && maker != me { // console free-browser-gate.tsx, madeBy and audienceWords
		access = "owner"
	}
	row := map[string]any{"id": t.ID, "name": name, "url": address, "target": target, "state": t.DesiredState, "status": status, "machineId": t.CreatedByHostID,
		"access": access}
	if files {
		row["files"] = true
	}
	ended = ended || t.DesiredState == "deleted" || t.ExpiresAt != nil && !t.ExpiresAt.After(serverclock.Now()) ||
		t.Lease == nil && (t.SummaryCode == "expired" || t.SummaryCode == "stopped" || t.SummaryCode == "tunnel_expired") ||
		t.Lease != nil && (t.Lease.EndpointState == "ended" || t.Lease.State == "expired" || t.Lease.State == "stopped" || t.Lease.State == "owner_disconnected")
	if t.PausedByPlan && !ended {
		row["pausedByPlan"] = true
	}
	if ended {
		row["state"] = "ended"
	}
	if t.ExpiresAt != nil {
		row["endsAt"] = t.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return row
}

// leaseStatus is a temporary tunnel's state as the console tells them apart (tunnel-status.tsx, tunnelState).
func leaseStatus(state string) string {
	switch state {
	case "ready", "owner_disconnected", "origin_unavailable", "expired":
		return state
	}
	return "starting"
}

// whoOpens is who can open it, as the console tells them apart (console free-browser-gate.tsx, linkAudience).
func whoOpens(mode, effective string, allowed *int, rules, port bool) string {
	people := allowed != nil && *allowed > 0
	switch {
	case mode == "team":
		return "team"
	case mode == "public" && port:
		return "anyoneAddress"
	case mode == "public" && allowed == nil && effective != tunnelv1.EffectiveAccessSignInFree:
		return "anyone"
	case people:
		return "people"
	case rules:
		return "rules"
	}
	return "me"
}

func boolWord(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// consoleURL is the web console's address from the server's discovery answer (never a built-in domain), for the menu
// entries the app does not show itself: they open in the browser, where the console already has them.
func (c *Core) consoleURL(arguments) (any, error) {
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	configuration, err := client.ClientConfiguration(ctx)
	if err != nil {
		return nil, apiFailure("Paperboat could not ask the server for its web console", err)
	}
	link := publicURL(configuration.ConsoleURL)
	if link == "" {
		return nil, failure("not_found", "This server has no web console address. Ask whoever runs it.", nil)
	}
	return map[string]any{"url": link}, nil
}

// serverFeatures is what this account's server has beyond what every server has (shared/serverfeature): the app shows
// an entry for such a thing only when its name is here.
func (c *Core) serverFeatures(arguments) (any, error) {
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	configuration, err := client.ClientConfiguration(ctx)
	if err != nil {
		return nil, apiFailure("Paperboat could not ask the server what it has", err)
	}
	return map[string]any{"features": configuration.Features, "notice": c.olderServerOnce()}, nil
}

// olderServer says that the account's server is older than this app, else "". An answer without a notice is kept for 10
// minutes; one with a notice is asked again, because the admin may have updated the server since.
func (c *Core) olderServer() string {
	if !releaseindex.IsVersion(buildinfo.Version) {
		return ""
	}
	c.mu.Lock()
	kept, asked := c.olderNotice, c.olderAsked
	c.mu.Unlock()
	if kept == "" && time.Since(asked) < 10*time.Minute {
		return ""
	}
	ctx, cancel := context.WithTimeout(c.lifetime, 5*time.Second)
	defer cancel()
	policy, err := api.FetchUpdatePolicy(ctx, c.issuer, c.http)
	if err != nil {
		return kept
	}
	notice := api.OlderServerNotice(ctx, c.issuer, c.http, "This app", buildinfo.Version, policy.ServerVersion)
	c.mu.Lock()
	c.olderNotice, c.olderAsked = notice, time.Now()
	c.mu.Unlock()
	return notice
}

// olderServerOnce is olderServer the first time for this account and these two versions, else "".
func (c *Core) olderServerOnce() string {
	notice := c.olderServer()
	path := filepath.Join(slotDir(c.dataDir, c.slot), "older-server")
	if told, _ := os.ReadFile(path); notice == "" || string(told) == notice {
		return ""
	}
	_ = os.WriteFile(path, []byte(notice), 0o600) // not kept: said again at the next start
	return notice
}
