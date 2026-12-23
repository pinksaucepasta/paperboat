package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/pinksaucepasta/paperboat/shared/wirejson"
)

// Publication is one row of the one tunnel list: a tunnel, or a temporary one (a preview). Exactly one is set.
type Publication struct {
	Tunnel  *Tunnel
	Preview *PreviewLease
}

type PublicationPage struct {
	Items      []Publication
	Total      int
	NextCursor string
}

// ListPublications is one page of every tunnel of the workspace, what is live first. Without a state in filters it leaves
// the ended ones out.
func (c *Client) ListPublications(ctx context.Context, cursor string, limit int, filters url.Values) (PublicationPage, error) {
	query, err := pageQuery(cursor, limit)
	if err != nil {
		return PublicationPage{}, err
	}
	values, err := url.ParseQuery(query[1:])
	if err != nil {
		return PublicationPage{}, err
	}
	for _, key := range []string{"q", "state", "machine_id"} {
		if value := filters.Get(key); value != "" {
			values.Set(key, value)
		}
	}
	var page struct {
		Items      []json.RawMessage `json:"items"`
		Total      int               `json:"total"`
		NextCursor string            `json:"next_cursor"`
	}
	if err := c.doTunnelRequest(ctx, http.MethodGet, "/v1/publications?"+values.Encode(), nil, &page, nil, nil); err != nil {
		return PublicationPage{}, err
	}
	if len(page.Items) > limit || page.Total < 0 || !validNextCursor(page.NextCursor) {
		return PublicationPage{}, ErrUnsafeTunnelResponse
	}
	out := PublicationPage{Items: make([]Publication, len(page.Items)), Total: page.Total, NextCursor: page.NextCursor}
	for i, raw := range page.Items {
		if out.Items[i], err = publication(raw); err != nil {
			return PublicationPage{}, err
		}
	}
	return out, nil
}

func publication(raw json.RawMessage) (Publication, error) {
	var row struct {
		Kind string `json:"kind"`
	}
	if err := wirejson.Decode(raw, &row); err != nil {
		return Publication{}, err
	}
	if row.Kind == "tunnel" {
		tunnel := new(Tunnel)
		if err := wirejson.Decode(raw, tunnel); err != nil {
			return Publication{}, err
		}
		return Publication{Tunnel: tunnel}, validateTunnel(*tunnel)
	}
	lease := new(PreviewLease)
	if err := wirejson.Decode(raw, lease); err != nil {
		return Publication{}, err
	}
	return Publication{Preview: lease}, validatePreviewLease(*lease)
}
