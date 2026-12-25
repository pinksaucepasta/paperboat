package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Request injects authenticated requests and the adapter's typed decode errors.
type Request struct {
	Do              func(context.Context, string, string, any, any) error
	InvalidResponse func(error) error
}

// CollectOffsetInventory keeps selectors complete while rejecting a server page
// which repeats its position or claims more results without returning any.
func CollectOffsetInventory[T any](ctx context.Context, request Request, path, field string, filters url.Values) ([]T, error) {
	items, _, err := CollectOffsetInventoryPage[T](ctx, request, path, field, filters, 0)
	return items, err
}

// CollectOffsetInventoryPage reads at most maxItems items (0: every page) and the server's total, so a list
// command shows one bounded page with its total instead of loading everything (PQ-04).
func CollectOffsetInventoryPage[T any](ctx context.Context, request Request, path, field string, filters url.Values, maxItems int) ([]T, int, error) {
	limit := 200
	if maxItems > 0 && maxItems < limit {
		limit = maxItems
	}
	items := []T{}
	for offset := 0; ; {
		batch, total, next, err := FetchOffsetPage[T](ctx, request, path, field, filters, limit, offset)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, batch...)
		if next == nil || maxItems > 0 && len(items) >= maxItems {
			if maxItems > 0 && len(items) > maxItems {
				items = items[:maxItems]
			}
			return items, total, nil
		}
		offset = *next
	}
}

// FetchOffsetPage reads exactly one page at offset and checks the server's pagination against what was asked, so a
// screen can page by the server's total (next is nil on the last page).
func FetchOffsetPage[T any](ctx context.Context, request Request, path, field string, filters url.Values, limit, offset int) (items []T, total int, next *int, err error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, nil, err
	}
	query := url.Values{}
	for key, values := range filters {
		query[key] = append([]string(nil), values...)
	}
	query.Set("limit", strconv.Itoa(limit))
	query.Set("offset", strconv.Itoa(offset))
	var page struct {
		Items      *[]T `json:"items"`
		Requests   *[]T `json:"requests"`
		Sessions   *[]T `json:"sessions"`
		Pagination *struct {
			Limit      *int            `json:"limit"`
			Offset     *int            `json:"offset"`
			Total      *int            `json:"total"`
			NextOffset json.RawMessage `json:"next_offset"`
		} `json:"pagination"`
	}
	if err := request.Do(ctx, http.MethodGet, path+"?"+query.Encode(), nil, &page); err != nil {
		return nil, 0, nil, err
	}
	batch := page.Items
	if field == "requests" {
		batch = page.Requests
	}
	if field == "sessions" {
		batch = page.Sessions
	}
	invalid := func() error { return request.InvalidResponse(errors.New("invalid inventory pagination")) }
	if batch == nil || page.Pagination == nil || page.Pagination.Limit == nil || page.Pagination.Offset == nil || page.Pagination.Total == nil || len(page.Pagination.NextOffset) == 0 {
		return nil, 0, nil, invalid()
	}
	p := page.Pagination
	if json.Unmarshal(p.NextOffset, &next) != nil || *p.Limit != limit || *p.Offset != offset || *p.Total < 0 || int64(*p.Total) > 2147483647 || len(*batch) > limit {
		return nil, 0, nil, invalid()
	}
	end := int64(offset) + int64(len(*batch))
	if end > int64(*p.Total) || next == nil && end != int64(*p.Total) || next != nil && (len(*batch) == 0 || int64(*next) != end || end >= int64(*p.Total)) {
		return nil, 0, nil, invalid()
	}
	return *batch, *p.Total, next, nil
}

func CollectCursorInventory[T, F any](ctx context.Context, request Request, path string) ([]T, []F, error) {
	const limit = 100
	items, failed := []T{}, []F{}
	cursor := ""
	seen := map[string]bool{"": true}
	for {
		query := url.Values{"limit": {strconv.Itoa(limit)}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var page struct {
			Items      []T    `json:"items"`
			Failed     []F    `json:"failed_accounts"`
			NextCursor string `json:"next_cursor"`
		}
		if err := request.Do(ctx, http.MethodGet, path+"?"+query.Encode(), nil, &page); err != nil {
			return nil, nil, err
		}
		if len(page.Items) > limit || len(page.NextCursor) > 4096 || strings.ContainsAny(page.NextCursor, "\x00\r\n") {
			return nil, nil, errors.New("invalid inventory cursor page")
		}
		items, failed = append(items, page.Items...), append(failed, page.Failed...)
		if page.NextCursor == "" {
			return items, failed, nil
		}
		if len(page.Items) == 0 || seen[page.NextCursor] {
			return nil, nil, errors.New("inventory cursor did not advance")
		}
		seen[page.NextCursor] = true
		cursor = page.NextCursor
	}
}

// CollectKeysetPage reads at most maxItems items by the server's keyset cursor and returns the server's total
// (PQ-04): {items, total, next_cursor}. A page that repeats a cursor, overflows its limit or claims more
// results without returning any is refused.
func CollectKeysetPage[T any](ctx context.Context, request Request, path string, filters url.Values, maxItems int) ([]T, int, error) {
	limit := min(200, max(1, maxItems))
	invalid := func() error { return request.InvalidResponse(errors.New("invalid inventory cursor page")) }
	items := []T{}
	seen := map[string]bool{"": true}
	for cursor := ""; ; {
		query := url.Values{}
		for key, values := range filters {
			query[key] = append([]string(nil), values...)
		}
		query.Set("limit", strconv.Itoa(limit))
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var page struct {
			Items      *[]T   `json:"items"`
			Total      *int   `json:"total"`
			NextCursor string `json:"next_cursor"`
		}
		if err := request.Do(ctx, http.MethodGet, path+"?"+query.Encode(), nil, &page); err != nil {
			return nil, 0, err
		}
		if page.Items == nil || page.Total == nil || *page.Total < 0 || len(*page.Items) > limit || len(page.NextCursor) > 4096 || strings.ContainsAny(page.NextCursor, "\x00\r\n") {
			return nil, 0, invalid()
		}
		items = append(items, (*page.Items)...)
		if page.NextCursor == "" || len(items) >= maxItems {
			if len(items) > maxItems {
				items = items[:maxItems]
			}
			return items, *page.Total, nil
		}
		if len(*page.Items) == 0 || seen[page.NextCursor] {
			return nil, 0, invalid()
		}
		seen[page.NextCursor] = true
		cursor = page.NextCursor
	}
}
