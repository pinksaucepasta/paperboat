package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/recordings"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

const (
	searchDefaultLimit = 5
	searchMaximumLimit = 50
	searchParallel     = 4 // lists one search asks at a time
	searchConnections  = 8 // database connections all searches together may hold, of the pool every request shares
	searchWait         = 5 * time.Second
)

// searchItem is one thing the console can open: enough to name it, tell it from its namesakes and link to it.
type searchItem struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Detail    string     `json:"detail,omitempty"`     // a terminal's machine, a preview's target, a member's email, …
	MachineID string     `json:"machine_id,omitempty"` // the machine a terminal, preview, tunnel or port name is on
	Address   string     `json:"address,omitempty"`    // what a person copies: a machine's IP, a preview's or tunnel's URL, a port name's host
	Online    *bool      `json:"online,omitempty"`     // machines and phones
	At        *time.Time `json:"at,omitempty"`         // when a recording started
}

type searchGroup struct {
	Type  string       `json:"type"`
	Items []searchItem `json:"items"`
	More  bool         `json:"more"` // more match: ask again with this type and a larger limit
}

// searchQuery is one search: find returns up to limit+1 items, so the caller knows whether more match.
type searchQuery struct {
	account, q string
	ws         workspace.Scope
	limit      int
	r          *http.Request
}

type searchSource struct {
	kind string
	find func(context.Context, searchQuery) ([]searchItem, error)
}

// searchSources asks each list's own service, with the reader's account and workspace, so search shows exactly what
// that list would.
func searchSources(opts Options) []searchSource {
	var out []searchSource
	add := func(available bool, kind string, find func(context.Context, searchQuery) ([]searchItem, error)) {
		if available {
			out = append(out, searchSource{kind, find})
		}
	}
	add(opts.Machines != nil, "machine", func(ctx context.Context, s searchQuery) ([]searchItem, error) {
		list, _, _, err := opts.Machines.ListInventory(ctx, s.account, usermachines.InventoryOptions{Limit: s.limit + 1, Q: s.q})
		return searchItems(list, func(m usermachines.UserMachine) searchItem {
			return searchItem{ID: m.ID, Name: m.Alias, Address: m.AssignedIP, Online: &m.Online}
		}), err
	})
	add(opts.Machines != nil, "phone", func(ctx context.Context, s searchQuery) ([]searchItem, error) {
		list, _, _, err := opts.Machines.Apps(ctx, s.account, usermachines.AppListOptions{Limit: s.limit + 1, Q: s.q})
		return searchItems(list, func(a usermachines.App) searchItem {
			return searchItem{ID: a.ID, Name: a.Label, Online: &a.Online}
		}), err
	})
	add(opts.Machines != nil, "terminal", func(ctx context.Context, s searchQuery) ([]searchItem, error) {
		closed := false
		list, _, err := opts.Machines.TerminalSessionInventory(ctx, s.account, usermachines.InventoryOptions{Limit: s.limit + 1, Q: s.q, Closed: &closed, WithoutLiveMetadata: true})
		return searchItems(list, func(t usermachines.SharedTerminalSession) searchItem {
			return searchItem{ID: t.ID, Name: t.Name, Detail: t.Target.Name, MachineID: t.Target.MachineID}
		}), err
	})
	add(opts.PreviewLeases != nil, "preview", func(ctx context.Context, s searchQuery) ([]searchItem, error) {
		p, _ := principalFromContext(ctx)
		ctx = workspace.WithInventoryFilters(ctx, workspace.InventoryFilters{Q: s.q, State: "active"})
		page, err := opts.PreviewLeases.List(ctx, tunnelRequestContext(p, s.r), "", s.limit+1)
		out := []searchItem{}
		for _, v := range page.Items {
			out = append(out, searchItem{ID: v.ID, Name: hostOf(v.Endpoint), Detail: v.Target.Address, MachineID: v.OwnerMachineID, Address: v.Endpoint})
		}
		return out, err
	})
	add(opts.Tunnels != nil, "tunnel", func(ctx context.Context, s searchQuery) ([]searchItem, error) {
		p, _ := principalFromContext(ctx)
		ctx = workspace.WithInventoryFilters(ctx, workspace.InventoryFilters{Q: s.q})
		page, err := opts.Tunnels.ListTunnels(ctx, tunnelRequestContext(p, s.r), "", s.limit+1)
		out := []searchItem{}
		for _, t := range page.Items {
			out = append(out, searchItem{ID: t.ID, Name: t.Name, Detail: hostOf(t.StableEndpoint), MachineID: t.CreatedByHostID, Address: t.StableEndpoint})
		}
		return out, err
	})
	add(opts.Domains != nil, "domain", func(ctx context.Context, s searchQuery) ([]searchItem, error) {
		list, err := opts.Domains.Search(ctx, s.account, s.q, s.limit+1)
		out := []searchItem{}
		for _, d := range list {
			out = append(out, searchItem{ID: d.ID, Name: d.Hostname})
		}
		return out, err
	})
	add(opts.MachineServices != nil, "port_name", func(ctx context.Context, s searchQuery) ([]searchItem, error) {
		page, err := opts.MachineServices.ListServices(ctx, s.account, s.ws, machineservices.ServiceQuery{Q: s.q, Limit: s.limit + 1})
		out := []searchItem{}
		for _, v := range page.Items {
			item := searchItem{ID: v.ID, Name: v.Name, Detail: "Port " + strconv.Itoa(v.Port), MachineID: v.MachineID}
			switch {
			case v.Kind == wire.KindHost: // the address opens in every app
				item.Detail, item.Address = v.Target, v.Address
			case v.Kind == wire.KindSubnet:
				item.Detail = "Subnet " + v.Target
			case v.Scope != wire.ScopeAllMachines && opts.Config.LocalAccessBaseDomain != "": // a name of every machine has an address per machine
				item.Address = v.FQDN
			}
			if v.MachineAlias != "" {
				item.Detail += " on " + v.MachineAlias
			}
			out = append(out, item)
		}
		return out, err
	})
	add(opts.Recordings != nil, "recording", func(ctx context.Context, s searchQuery) ([]searchItem, error) {
		list, err := opts.Recordings.List(ctx, s.account, s.ws.ID, recordings.Filter{Q: s.q, Limit: s.limit + 1, WithoutCommands: true})
		out := []searchItem{}
		for _, v := range list.Recordings {
			out = append(out, searchItem{ID: v.ID, Name: v.MachineName, Detail: v.Kind, MachineID: v.MachineID, At: &v.StartedAt})
		}
		return out, err
	})
	add(opts.Recipes != nil, "recipe", func(ctx context.Context, s searchQuery) ([]searchItem, error) {
		list, err := opts.Recipes.List(workspace.WithInventoryFilters(ctx, workspace.InventoryFilters{Q: s.q}), s.account, s.ws)
		out := []searchItem{}
		for _, v := range list {
			out = append(out, searchItem{ID: v.ID, Name: v.Name})
		}
		return out, err
	})
	add(opts.APITokens != nil, "api_token", func(ctx context.Context, s searchQuery) ([]searchItem, error) {
		page, err := opts.APITokens.List(workspace.WithInventoryFilters(ctx, workspace.InventoryFilters{Q: s.q}), s.account, s.ws, "active", s.limit+1, "")
		out := []searchItem{}
		for _, t := range page.Items {
			out = append(out, searchItem{ID: t.ID, Name: t.Name})
		}
		return out, err
	})
	add(opts.Teams != nil, "member", func(ctx context.Context, s searchQuery) ([]searchItem, error) {
		if s.ws.TeamID == "" {
			return nil, nil
		}
		page, err := opts.Teams.Members(ctx, s.account, s.ws.TeamID, s.q, "", s.limit+1)
		return searchItems(page.Items, func(m teams.Member) searchItem {
			if m.DisplayName == "" {
				return searchItem{ID: m.AccountID, Name: m.Email}
			}
			return searchItem{ID: m.AccountID, Name: m.DisplayName, Detail: m.Email}
		}), err
	})
	return out
}

func searchItems[T any](list []T, item func(T) searchItem) []searchItem {
	out := make([]searchItem, 0, len(list))
	for _, v := range list {
		out = append(out, item(v))
	}
	return out
}

// hostOf is an endpoint as people read it: without its scheme.
func hostOf(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		if host, port, err := net.SplitHostPort(u.Host); err == nil && port == "443" {
			return host
		}
		return u.Host
	}
	return endpoint
}

// search serves GET /v1/search?q=…: what the reader may open in the selected workspace, a few of each type; type (one
// or more, comma-separated, which may then go without q) and limit narrow and widen it. A type the reader has no part
// in is absent; one that failed or took too long is in failed, and the others still answer.
func search(opts Options) http.HandlerFunc {
	sources := searchSources(opts)
	limiter := ratelimit.New(opts.Config.RateLimits.SearchPerMinute, opts.Config.RateLimits.SearchBurst, opts.Config.RateLimits.MaxClients)
	connections := make(chan struct{}, searchConnections)
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		if ok, wait := limiter.Allow("search:" + p.User.ID); !ok {
			writeRateLimited(w, r, wait)
			return
		}
		values, wanted := r.URL.Query(), sources
		q, limit := strings.TrimSpace(values.Get("q")), searchDefaultLimit
		valid := (q != "" || values.Get("type") != "") && len(q) <= 160 && utf8.ValidString(q) && !strings.ContainsRune(q, 0)
		if raw := values.Get("limit"); raw != "" {
			n, err := strconv.Atoi(raw)
			limit, valid = n, valid && err == nil && n >= 1 && n <= searchMaximumLimit
		}
		if raw := values.Get("type"); raw != "" {
			kinds := strings.Split(raw, ",")
			wanted = slices.DeleteFunc(slices.Clone(sources), func(s searchSource) bool { return !slices.Contains(kinds, s.kind) })
			valid = valid && len(wanted) == len(kinds)
		}
		if !valid {
			writeError(w, r, http.StatusBadRequest, "invalid_search", "Search with q (1–160 bytes), optional known types (with them q may be empty) and a limit of 1–50.")
			return
		}
		ctx, cancel := context.WithTimeout(personalWorkspaceContext(r.Context()), searchWait)
		defer cancel()
		ws, _ := workspace.FromContext(ctx)
		query := searchQuery{account: p.User.ID, q: q, ws: ws, limit: limit, r: r}
		found, errs := make([][]searchItem, len(wanted)), make([]error, len(wanted))
		slots := make(chan struct{}, searchParallel)
		var wg sync.WaitGroup
		for i, source := range wanted {
			wg.Go(func() {
				slots <- struct{}{}
				defer func() {
					if cause := recover(); cause != nil { // outside the request's goroutine a panic would end the server
						errs[i] = fmt.Errorf("search %s panicked: %v", source.kind, cause)
					}
					<-slots
				}()
				select {
				case connections <- struct{}{}:
					defer func() { <-connections }()
				case <-ctx.Done():
				}
				if errs[i] = ctx.Err(); errs[i] == nil {
					found[i], errs[i] = source.find(ctx, query)
				}
			})
		}
		wg.Wait()
		groups, failed := []searchGroup{}, []string{}
		for i, source := range wanted {
			switch err := errs[i]; {
			case searchRefused(err):
			case err != nil:
				failed = append(failed, source.kind)
				if r.Context().Err() == nil {
					serverdiagnostics.LoggerWithRequest(r.Context(), slog.Default()).ErrorContext(r.Context(), "search failed", "type", source.kind, "error", err)
				}
			case len(found[i]) > 0:
				items := found[i]
				groups = append(groups, searchGroup{Type: source.kind, Items: items[:min(len(items), limit)], More: len(items) > limit})
			}
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"groups": groups, "failed": failed}})
	}
}

// searchRefused is a list the reader has no part in (role, plan or membership): search leaves it out, as its page does.
func searchRefused(err error) bool {
	for _, refusal := range []error{workspace.ErrForbidden, teams.ErrForbidden, teams.ErrNotFound, teams.ErrSuspended, recordings.ErrForbidden, recordings.ErrNotFound, recordings.ErrNeedsTeam} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}
