//go:build linux

package mobile

import (
	"context"
	"math"
	"net/url"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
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
		row := map[string]any{"id": s.ID, "name": s.Name, "named": s.Named, "machineId": s.Target.MachineID, "machine": s.Machine, "state": s.State,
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
		row := map[string]any{"title": d.Title, "folder": firstNonEmpty(d.CurrentDirectory, d.StartedIn), "running": d.ForegroundProcess}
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
	client, ctx, cancel, done, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	page, err := client.ListPublications(ctx, a.str("cursor"), limit, filters)
	if err != nil {
		return nil, apiFailure("Paperboat could not list your tunnels", err)
	}
	if err := done(); err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(page.Items))
	for _, p := range page.Items {
		items = append(items, tunnelRow(p, ended))
	}
	return map[string]any{"items": items, "total": page.Total, "nextCursor": page.NextCursor, "workspace": client.Workspace()}, nil
}

func tunnelRow(p api.Publication, ended bool) map[string]any {
	var row map[string]any
	var endsAt *time.Time
	if t := p.Tunnel; t != nil {
		address, target := t.StableEndpoint, "" // host:port when it serves only TCP or UDP ports, which no browser opens
		if strings.Contains(address, "://") {
			address = publicURL(address)
		}
		if t.Target != nil {
			target = t.Target.Address
		}
		port := t.Target != nil && (t.Target.Scheme == "tcp" || t.Target.Scheme == "udp")
		row = map[string]any{"id": t.ID, "name": t.Name, "url": address, "target": target, "state": t.DesiredState, "status": t.SummaryCode, "machineId": t.CreatedByHostID,
			"access": whoOpens(t.AccessMode, t.EffectiveAccess, t.AllowedViewers, port)}
		endsAt = t.ExpiresAt
	} else {
		l := p.Preview
		row = map[string]any{"id": l.ID, "name": "", "url": publicURL(l.Endpoint), "target": l.Target.Address, "state": "active", "status": previewStatus(l.State, l.EdgeState), "machineId": l.OwnerMachineID,
			"access": whoOpens(l.AccessMode, l.EffectiveAccess, l.AllowedViewers, false)}
		endsAt = l.UserDeadline
	}
	if ended {
		row["state"], row["url"] = "ended", ""
	}
	if endsAt != nil {
		row["endsAt"] = endsAt.UTC().Format(time.RFC3339)
	}
	return row
}

// previewStatus is a temporary tunnel's state as the console tells them apart (tunnel-status.tsx, previewState).
func previewStatus(state, edge string) string {
	switch state {
	case "ready":
		if edge == "down" || edge == "degraded" {
			return "edge_trouble"
		}
		return state
	case "owner_disconnected", "origin_unavailable", "expired":
		return state
	}
	return "starting"
}

// whoOpens is who can open it, as the console tells them apart (console free-browser-gate.tsx, linkAudience).
func whoOpens(mode, effective string, allowed *int, port bool) string {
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
	return map[string]any{"features": configuration.Features}, nil
}
