package httpapi

import (
	"net/http/httptest"
	"net/url"
	"testing"
)

// The app list takes limit (1–200), q and a cursor of its own making; offset, sort, owner, a second cursor or a
// cursor that is not a last-use key and an id are a 400.
func TestAppListQuery(t *testing.T) {
	good := encodeKeyCursor("20261201100000123456", "app_1")
	for _, query := range []string{
		"limit=0", "limit=201", "offset=1", "sort=alias", "owner=me", "state=online", "q=a&q=b",
		"cursor=" + good + "&cursor=" + good, "cursor=" + good + "&offset=1", "cursor=not-a-cursor",
		"cursor=" + url.QueryEscape(encodeKeyCursor("Zebra", "app_1")), "cursor=" + url.QueryEscape(encodeKeyCursor("", "")),
		"cursor=" + url.QueryEscape(encodeKeyCursor("1", "a\x00b")),
	} {
		w := httptest.NewRecorder()
		if _, ok := readAppListQuery(w, httptest.NewRequest("GET", "/v1/apps?"+query, nil)); ok || w.Code != 400 {
			t.Fatalf("%s accepted: status %d", query, w.Code)
		}
	}
	opts, ok := readAppListQuery(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/apps?limit=7&q=tv&cursor="+good, nil))
	if !ok || opts.Limit != 7 || opts.Q != "tv" || opts.After == nil || opts.After.Key != "20261201100000123456" || opts.After.ID != "app_1" {
		t.Fatalf("opts = %+v, %v", opts, ok)
	}
	if opts, ok = readAppListQuery(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/apps", nil)); !ok || opts.Limit != 50 || opts.After != nil {
		t.Fatalf("default = %+v, %v", opts, ok)
	}
	// Never-used apps sort last under an empty key, which is a valid cursor.
	if opts, ok = readAppListQuery(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/apps?cursor="+encodeKeyCursor("", "app_2"), nil)); !ok || opts.After.Key != "" {
		t.Fatalf("empty key = %+v, %v", opts, ok)
	}
}
