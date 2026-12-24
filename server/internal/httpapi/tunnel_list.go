package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// GET /v1/tunnels: a workspace's tunnels, lasting and temporary, newest first with the paused ones after what runs. The
// ones that ended are listed only when a state asks for them.

type tunnelCounts struct {
	Live   int `json:"live"`
	Paused int `json:"paused"`
	Ended  int `json:"ended"`
}

type tunnelListPage struct {
	Items      []tunnelv1.TunnelView `json:"items"`
	NextCursor string                `json:"next_cursor,omitempty"`
	Total      int                   `json:"total"`
	Counts     tunnelCounts          `json:"counts"`
}

// tunnelListCursor is where the next page starts: a state of the list, and in it the service's own cursor (signed for
// the account, workspace and filters); without that the state starts from its newest.
type tunnelListCursor struct {
	State int    `json:"s"`
	After string `json:"a,omitempty"`
}

// tunnelLister reads the tunnels of one request, one state at a time.
type tunnelLister struct {
	tunnels tunnelv1.API
	request tunnelapi.RequestContext
	filters workspace.InventoryFilters
	totals  map[string]int
}

func (l tunnelLister) read(ctx context.Context, state, cursor string, limit int) (tunnelv1.TunnelPage, error) {
	filters := l.filters
	filters.State = state
	page, err := l.tunnels.ListTunnels(workspace.WithInventoryFilters(ctx, filters), l.request, cursor, limit)
	if err == nil {
		l.totals[state] = page.Total
	}
	return page, err
}

func (l tunnelLister) count(ctx context.Context, state string) (int, error) {
	if _, known := l.totals[state]; !known {
		if _, err := l.read(ctx, state, "", 1); err != nil {
			return 0, err
		}
	}
	return l.totals[state], nil
}

func (l tunnelLister) page(ctx context.Context, state, rawCursor string, limit int) (tunnelListPage, error) {
	states := []string{"live", tunnelv1.DesiredPaused}
	if state != "" {
		states = []string{state}
	}
	from, err := decodeTunnelListCursor(rawCursor, len(states))
	if err != nil {
		return tunnelListPage{}, err
	}
	out := tunnelListPage{Items: []tunnelv1.TunnelView{}}
	var next *tunnelListCursor
	at := from.State
	for ; at < len(states) && len(out.Items) < limit && next == nil; at++ {
		page, err := l.read(ctx, states[at], from.After, limit-len(out.Items))
		if err != nil {
			return tunnelListPage{}, err
		}
		out.Items = append(out.Items, page.Items...)
		if page.NextCursor != "" {
			next = &tunnelListCursor{State: at, After: page.NextCursor}
		}
		from.After = ""
	}
	for i, state := range states {
		total, err := l.count(ctx, state)
		if err != nil {
			return tunnelListPage{}, err
		}
		out.Total += total
		if next == nil && i >= at && total > 0 { // the page ended with its state
			next = &tunnelListCursor{State: i}
		}
	}
	for state, field := range map[string]*int{"live": &out.Counts.Live, tunnelv1.DesiredPaused: &out.Counts.Paused, "ended": &out.Counts.Ended} {
		if *field, err = l.count(ctx, state); err != nil {
			return tunnelListPage{}, err
		}
	}
	if next != nil {
		raw, err := json.Marshal(next)
		if err != nil {
			return tunnelListPage{}, err
		}
		out.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return out, nil
}

func decodeTunnelListCursor(raw string, states int) (tunnelListCursor, error) {
	var from tunnelListCursor
	if raw == "" {
		return from, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(data, &from) != nil || from.State < 0 || from.State >= states {
		return from, tunnelapi.ErrInvalidCursor
	}
	return from, nil
}

func tunnelList(tunnels tunnelv1.API) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := tunnelRequestFromHTTP(w, r)
		if !ok {
			return
		}
		filters, valid := readCursorInventoryQuery(w, r, []string{"live", "paused", "ended", "active", "connecting", "ready", "expired", "stopped", "owner_disconnected", "deleted"}, "machine_id", "lifetime")
		if !valid {
			return
		}
		machineID, valid := readMachineIDFilter(w, r)
		if !valid {
			return
		}
		lifetime := r.URL.Query().Get("lifetime")
		if lifetime != "" && lifetime != "temporary" && lifetime != "lasting" {
			writeError(w, r, http.StatusBadRequest, "invalid_inventory_query", "lifetime must be temporary or lasting.")
			return
		}
		limit, err := tunnelapi.PageLimit(r.URL.Query().Get("limit"))
		if err != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, err))
			return
		}
		lister := tunnelLister{tunnels: tunnels, request: request, totals: map[string]int{},
			filters: workspace.InventoryFilters{Q: filters.Q, Owner: filters.Owner, MachineID: machineID, Lifetime: lifetime}}
		page, err := lister.page(personalWorkspaceContext(r.Context()), filters.State, r.URL.Query().Get("cursor"), limit)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: page})
	}
}
