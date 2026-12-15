package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"testing"
)

type row struct {
	ID string `json:"id"`
}

// fakeServer answers a path like the server's offset lists: items, then pagination for the limit and offset asked.
func fakeServer(total int, tamper func(map[string]any)) Request {
	return Request{
		InvalidResponse: func(err error) error { return err },
		Do: func(_ context.Context, _, path string, _, out any) error {
			u, _ := url.Parse(path)
			limit, offset := atoi(u.Query().Get("limit")), atoi(u.Query().Get("offset"))
			items := []row{}
			for i := offset; i < total && len(items) < limit; i++ {
				items = append(items, row{ID: string(rune('a' + i))})
			}
			pagination := map[string]any{"limit": limit, "offset": offset, "total": total, "next_offset": nil}
			if offset+len(items) < total {
				pagination["next_offset"] = offset + len(items)
			}
			body := map[string]any{"items": items, "pagination": pagination}
			if tamper != nil {
				tamper(pagination)
			}
			raw, _ := json.Marshal(body)
			return json.Unmarshal(raw, out)
		},
	}
}

func atoi(s string) int {
	n := 0
	for _, r := range s {
		n = n*10 + int(r-'0')
	}
	return n
}

// One page comes back with the server's total and where the next one starts, so a screen can page without loading all.
func TestFetchOffsetPageReturnsOnePageWithTotal(t *testing.T) {
	request := fakeServer(5, nil)
	items, total, next, err := FetchOffsetPage[row](context.Background(), request, "/v1/x", "items", nil, 2, 2)
	if err != nil || total != 5 || len(items) != 2 || items[0].ID != "c" || next == nil || *next != 4 {
		t.Fatalf("page = %v, %d, %v, %v", items, total, next, err)
	}
	items, _, next, err = FetchOffsetPage[row](context.Background(), request, "/v1/x", "items", nil, 2, 4)
	if err != nil || len(items) != 1 || next != nil {
		t.Fatalf("last page = %v, %v, %v", items, next, err)
	}
}

// A server that answers another position than the one asked is refused, never shown as a page.
func TestFetchOffsetPageRefusesAnotherPosition(t *testing.T) {
	request := fakeServer(5, func(p map[string]any) { p["offset"] = 0 })
	if _, _, _, err := FetchOffsetPage[row](context.Background(), request, "/v1/x", "items", nil, 2, 2); err == nil {
		t.Fatal("a page at the wrong offset was accepted")
	}
	failing := Request{InvalidResponse: func(err error) error { return err }, Do: func(context.Context, string, string, any, any) error { return errors.New("boom") }}
	if _, _, _, err := FetchOffsetPage[row](context.Background(), failing, "/v1/x", "items", nil, 2, 0); err == nil {
		t.Fatal("a request error was swallowed")
	}
}

// Collecting every page still joins them and stops at the total.
func TestCollectOffsetInventoryStillWalksEveryPage(t *testing.T) {
	items, err := CollectOffsetInventory[row](context.Background(), fakeServer(5, nil), "/v1/x", "items", nil)
	if err != nil || len(items) != 5 {
		t.Fatalf("collected %d items, %v", len(items), err)
	}
}
