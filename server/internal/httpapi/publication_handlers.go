package httpapi

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// GET /v1/publications: a workspace's tunnels and previews as one list, for the console. Every row comes from the two
// collections' own list paths, so it is authorized exactly as GET /v1/tunnels and GET /v1/previews do; this only merges
// their pages. Both page newest first by (created_at, id), so one position continues both.

// publicationGroup is one stretch of the list: the state each collection is asked for, "" leaving that collection out.
type publicationGroup struct{ tunnels, previews string }

var (
	livePublications    = publicationGroup{"live", "active"}
	pausedPublications  = publicationGroup{tunnelv1.DesiredPaused, ""}
	endedPublications   = publicationGroup{"expired", "ended"}
	stoppedPublications = publicationGroup{"stopped", ""} // paused or expired: ended previews are listed only when asked for
)

// publicationGroups is what a list with this state goes through, in order: what runs comes first.
func publicationGroups(state string) []publicationGroup {
	switch state {
	case "live":
		return []publicationGroup{livePublications}
	case "paused":
		return []publicationGroup{pausedPublications}
	case "ended":
		return []publicationGroup{endedPublications}
	default:
		return []publicationGroup{livePublications, stoppedPublications}
	}
}

type publicationCounts struct {
	Live   int `json:"live"`
	Paused int `json:"paused"`
	Ended  int `json:"ended"`
}

type publicationPage struct {
	Items      []any             `json:"items"` // tunnelv1.TunnelView or previewv1.Preview, told apart by kind
	NextCursor string            `json:"next_cursor,omitempty"`
	Total      int               `json:"total"`
	Counts     publicationCounts `json:"counts"`
}

// publicationCursor is where the next page starts: a group, and in it each collection's own cursor (signed for the
// account, workspace and filters); without them the group starts from its newest.
type publicationCursor struct {
	Group    int    `json:"g"`
	Tunnels  string `json:"t,omitempty"`
	Previews string `json:"p,omitempty"`
}

type publicationRow struct {
	createdAt time.Time
	id        string
	view      any
}

// previewListError keeps which collection refused, for its own wording.
type previewListError struct{ error }

// publicationReader reads both collections for one request. kind "tunnel" or "preview" leaves the other out.
type publicationReader struct {
	tunnels  tunnelv1.API
	previews PreviewLeaseAPI
	request  previewtunnelapi.RequestContext
	filters  workspace.InventoryFilters
	kind     string
}

func (p publicationReader) in(ctx context.Context, state string) context.Context {
	filters := p.filters
	filters.State = state
	return workspace.WithInventoryFilters(ctx, filters)
}

func (p publicationReader) wants(kind, state string) bool {
	return state != "" && (p.kind == "" || p.kind == kind)
}

// read returns up to limit rows of the group from the cursor on, whether it has more, and how many it has in all.
func (p publicationReader) read(ctx context.Context, group publicationGroup, from publicationCursor, limit int) (rows []publicationRow, more bool, total int, err error) {
	if p.wants("tunnel", group.tunnels) {
		page, err := p.tunnels.ListTunnels(p.in(ctx, group.tunnels), p.request, from.Tunnels, limit)
		if err != nil {
			return nil, false, 0, err
		}
		for _, tunnel := range page.Items {
			rows = append(rows, publicationRow{tunnel.CreatedAt, tunnel.ID, tunnel})
		}
		more, total = page.NextCursor != "", page.Total
	}
	if p.wants("preview", group.previews) {
		page, err := p.previews.List(p.in(ctx, group.previews), p.request, from.Previews, limit)
		if err != nil {
			return nil, false, 0, previewListError{err}
		}
		for _, preview := range page.Items {
			rows = append(rows, publicationRow{preview.CreatedAt, preview.ID, preview})
		}
		more, total = more || page.NextCursor != "", total+page.Total
	}
	slices.SortStableFunc(rows, func(a, b publicationRow) int {
		return cmp.Or(b.createdAt.Compare(a.createdAt), cmp.Compare(b.id, a.id))
	})
	if len(rows) > limit {
		rows, more = rows[:limit], true
	}
	return rows, more, total, nil
}

// after is the cursor of the group's rows behind this one.
func (p publicationReader) after(ctx context.Context, at int, group publicationGroup, last publicationRow) (next publicationCursor, err error) {
	next.Group = at
	if p.wants("tunnel", group.tunnels) {
		if next.Tunnels, err = p.tunnels.CursorAfter(p.in(ctx, group.tunnels), p.request, last.createdAt, last.id); err != nil {
			return next, err
		}
	}
	if p.wants("preview", group.previews) {
		if next.Previews, err = p.previews.CursorAfter(p.in(ctx, group.previews), p.request, last.createdAt, last.id); err != nil {
			return next, previewListError{err}
		}
	}
	return next, nil
}

func (p publicationReader) page(ctx context.Context, state, rawCursor string, limit int) (publicationPage, error) {
	groups := publicationGroups(state)
	from, err := decodePublicationCursor(rawCursor, len(groups))
	if err != nil {
		return publicationPage{}, err
	}
	out := publicationPage{Items: []any{}}
	totals := map[publicationGroup]int{}
	var next *publicationCursor
	at := from.Group
	for ; at < len(groups) && len(out.Items) < limit && next == nil; at++ {
		rows, more, total, err := p.read(ctx, groups[at], from, limit-len(out.Items))
		if err != nil {
			return publicationPage{}, err
		}
		totals[groups[at]] = total
		for _, row := range rows {
			out.Items = append(out.Items, row.view)
		}
		if more && len(rows) > 0 {
			cursor, err := p.after(ctx, at, groups[at], rows[len(rows)-1])
			if err != nil {
				return publicationPage{}, err
			}
			next = &cursor
		}
		from = publicationCursor{}
	}
	count := func(group publicationGroup) (int, error) {
		if total, known := totals[group]; known {
			return total, nil
		}
		_, _, total, err := p.read(ctx, group, publicationCursor{}, 1)
		totals[group] = total
		return total, err
	}
	for i, group := range groups {
		total, err := count(group)
		if err != nil {
			return publicationPage{}, err
		}
		out.Total += total
		if next == nil && i >= at && total > 0 { // the page ended with its group
			next = &publicationCursor{Group: i}
		}
	}
	for group, field := range map[publicationGroup]*int{livePublications: &out.Counts.Live, pausedPublications: &out.Counts.Paused, endedPublications: &out.Counts.Ended} {
		if *field, err = count(group); err != nil {
			return publicationPage{}, err
		}
	}
	if next != nil {
		raw, err := json.Marshal(next)
		if err != nil {
			return publicationPage{}, err
		}
		out.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return out, nil
}

func decodePublicationCursor(raw string, groups int) (publicationCursor, error) {
	var from publicationCursor
	if raw == "" {
		return from, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(data, &from) != nil || from.Group < 0 || from.Group >= groups {
		return from, previewtunnelapi.ErrInvalidCursor
	}
	return from, nil
}

func publicationList(tunnels tunnelv1.API, previews PreviewLeaseAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := previewTunnelRequestContext(w, r)
		if !ok {
			return
		}
		filters, valid := readCursorInventoryQuery(w, r, []string{"live", "paused", "ended"}, "machine_id", "kind")
		if !valid {
			return
		}
		machineID, valid := readMachineIDFilter(w, r)
		if !valid {
			return
		}
		kind := r.URL.Query().Get("kind")
		if kind != "" && kind != "tunnel" && kind != "preview" {
			writeError(w, r, http.StatusBadRequest, "invalid_inventory_query", "kind is tunnel or preview.")
			return
		}
		limit, err := previewtunnelapi.PageLimit(r.URL.Query().Get("limit"))
		if err != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, err))
			return
		}
		reader := publicationReader{tunnels: tunnels, previews: previews, request: request, kind: kind,
			filters: workspace.InventoryFilters{Q: filters.Q, Owner: filters.Owner, MachineID: machineID}}
		page, err := reader.page(personalWorkspaceContext(r.Context()), filters.State, r.URL.Query().Get("cursor"), limit)
		var preview previewListError
		switch {
		case errors.As(err, &preview):
			writePreviewLeaseError(w, r, preview.error)
		case err != nil:
			writeTunnelError(w, r, err)
		default:
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, SuccessResponse{Data: page})
		}
	}
}
