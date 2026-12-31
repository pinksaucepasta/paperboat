package api

import (
	"context"
	"errors"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"time"
)

// HostedEdge is one of Paperboat's regions as the person sees it: the region id and display name with the
// status of its servers folded together. The server never sends a node id, host or heartbeat here.
type HostedEdge struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

type HostedEdgePage struct {
	Items      []HostedEdge `json:"items"`
	NextCursor string       `json:"next_cursor,omitempty"`
	ObservedAt time.Time    `json:"observed_at"`
}

// ListHostedEdges lists the regions Paperboat serves tunnels from.
func (c *Client) ListHostedEdges(ctx context.Context) (HostedEdgePage, error) {
	return c.listHostedRegions(ctx, "/v1/edges", "edge")
}

// ListHostedRelays lists the regions Paperboat runs relays in (same shape as the edge regions).
func (c *Client) ListHostedRelays(ctx context.Context) (HostedEdgePage, error) {
	return c.listHostedRegions(ctx, "/v1/relays", "relay")
}

func (c *Client) listHostedRegions(ctx context.Context, route, what string) (HostedEdgePage, error) {
	invalid := errors.New("paperboat-server returned invalid " + what + " inventory")
	all := HostedEdgePage{Items: []HostedEdge{}}
	last := ""
	err := clientapi.EachCursorPage(ctx, c.inventoryRequest(), route, nil, 200, func(fetch func(any) error) (int, string, error) {
		var page HostedEdgePage
		if err := fetch(&page); err != nil {
			return 0, "", err
		}
		if page.ObservedAt.IsZero() {
			return 0, "", invalid
		}
		if all.ObservedAt.IsZero() {
			all.ObservedAt = page.ObservedAt
		}
		for _, edge := range page.Items {
			if edge.ID == "" || len(edge.ID) > 128 || edge.ID <= last || edge.Name == "" || len(edge.Name) > 128 || (edge.Status != "ready" && edge.Status != "draining" && edge.Status != "unavailable") {
				return 0, "", invalid
			}
			last = edge.ID
			all.Items = append(all.Items, edge)
		}
		return len(page.Items), page.NextCursor, nil
	})
	if err != nil {
		return HostedEdgePage{}, err
	}
	return all, nil
}
