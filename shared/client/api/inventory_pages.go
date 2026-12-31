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
func CollectOffsetInventory[T any](ctx context.Context, request Request, path string, filters url.Values) ([]T, error) {
	items, _, err := CollectOffsetInventoryPage[T](ctx, request, path, filters, 0)
	return items, err
}

// CollectOffsetInventoryPage reads at most maxItems items (0: every page) and the server's total, so a list
// command shows one bounded page with its total instead of loading everything (PQ-04).
func CollectOffsetInventoryPage[T any](ctx context.Context, request Request, path string, filters url.Values, maxItems int) ([]T, int, error) {
	limit := 200
	if maxItems > 0 && maxItems < limit {
		limit = maxItems
	}
	items := []T{}
	for offset := 0; ; {
		batch, total, next, err := FetchOffsetPage[T](ctx, request, path, filters, limit, offset)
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
func FetchOffsetPage[T any](ctx context.Context, request Request, path string, filters url.Values, limit, offset int) (items []T, total int, next *int, err error) {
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

// cursorPageLimit bounds one walk (100,000 rows): a list that long fails with a sentence instead of being cut.
const cursorPageLimit = 500

// EachCursorPage is the one walk over a server cursor list, every page. page fetches one page into its own shape,
// keeps the rows and answers how many there were and the next cursor ("" stops). A page over its limit, a cursor
// that repeats and a page that claims more without returning any are refused.
func EachCursorPage(ctx context.Context, request Request, path string, filters url.Values, limit int, page func(fetch func(out any) error) (rows int, next string, err error)) error {
	invalid := func() error { return request.InvalidResponse(errors.New("invalid inventory cursor page")) }
	seen := map[string]bool{"": true}
	cursor := ""
	for range cursorPageLimit {
		if err := ctx.Err(); err != nil {
			return err
		}
		query := url.Values{}
		for key, values := range filters {
			query[key] = append([]string(nil), values...)
		}
		query.Set("limit", strconv.Itoa(limit))
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		rows, next, err := page(func(out any) error { return request.Do(ctx, http.MethodGet, path+"?"+query.Encode(), nil, out) })
		if err != nil {
			return err
		}
		if rows > limit || len(next) > 4096 || strings.ContainsAny(next, "\x00\r\n") {
			return invalid()
		}
		if next == "" {
			return nil
		}
		if rows == 0 || seen[next] {
			return invalid()
		}
		seen[next], cursor = true, next
	}
	return errors.New("the list is too long to read")
}

// CollectCursor reads every page of a cursor list.
func CollectCursor[T any](ctx context.Context, request Request, path string, filters url.Values) ([]T, error) {
	items := []T{}
	err := EachCursorPage(ctx, request, path, filters, 200, func(fetch func(any) error) (int, string, error) {
		var page struct {
			Items      []T    `json:"items"`
			NextCursor string `json:"next_cursor"`
		}
		if err := fetch(&page); err != nil {
			return 0, "", err
		}
		items = append(items, page.Items...)
		return len(page.Items), page.NextCursor, nil
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

// CollectCursorInventory reads every page of a cursor list that also names the accounts it could not read.
func CollectCursorInventory[T, F any](ctx context.Context, request Request, path string) ([]T, []F, error) {
	items, failed := []T{}, []F{}
	err := EachCursorPage(ctx, request, path, nil, 100, func(fetch func(any) error) (int, string, error) {
		var page struct {
			Items      []T    `json:"items"`
			Failed     []F    `json:"failed_accounts"`
			NextCursor string `json:"next_cursor"`
		}
		if err := fetch(&page); err != nil {
			return 0, "", err
		}
		items, failed = append(items, page.Items...), append(failed, page.Failed...)
		return len(page.Items), page.NextCursor, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return items, failed, nil
}

// CollectKeysetPage reads at most maxItems items by the server's keyset cursor and returns the server's total
// (PQ-04): {items, total, next_cursor}.
func CollectKeysetPage[T any](ctx context.Context, request Request, path string, filters url.Values, maxItems int) ([]T, int, error) {
	items, total := []T{}, 0
	err := EachCursorPage(ctx, request, path, filters, min(200, max(1, maxItems)), func(fetch func(any) error) (int, string, error) {
		var page struct {
			Items      *[]T   `json:"items"`
			Total      *int   `json:"total"`
			NextCursor string `json:"next_cursor"`
		}
		if err := fetch(&page); err != nil {
			return 0, "", err
		}
		if page.Items == nil || page.Total == nil || *page.Total < 0 {
			return 0, "", request.InvalidResponse(errors.New("invalid inventory cursor page"))
		}
		items, total = append(items, *page.Items...), *page.Total
		if len(items) >= maxItems {
			return len(*page.Items), "", nil
		}
		return len(*page.Items), page.NextCursor, nil
	})
	if err != nil {
		return nil, 0, err
	}
	if len(items) > maxItems {
		items = items[:maxItems]
	}
	return items, total, nil
}
