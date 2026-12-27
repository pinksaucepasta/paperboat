package paging

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func TestCursorBelongsToItsListAndOwner(t *testing.T) {
	list := List{Name: "machines", Owner: "acct_1"}
	cursor := list.Cursor("laptop", "um_1")
	got, err := list.Position(cursor, 2)
	if err != nil || len(got) != 2 || got[0] != "laptop" || got[1] != "um_1" {
		t.Fatalf("own cursor: %v %v", got, err)
	}
	if got, err := list.Position("", 2); got != nil || err != nil {
		t.Fatalf("no cursor: %v %v", got, err)
	}
	damaged := []string{
		List{Name: "services", Owner: "acct_1"}.Cursor("laptop", "um_1"),
		List{Name: "machines", Owner: "acct_2"}.Cursor("laptop", "um_1"),
		list.Cursor("um_1"), // another number of parts
		cursor[:len(cursor)-2],
		"not base64 !",
		base64.RawURLEncoding.EncodeToString([]byte(`{"a":1}`)),
		strings.Repeat("a", maximumCursor+1),
	}
	for _, c := range damaged {
		if _, err := list.Position(c, 2); err != ErrInvalid {
			t.Errorf("cursor %.40q was accepted: %v", c, err)
		}
	}
}

func TestLimitAndOffset(t *testing.T) {
	for query, want := range map[string]int{"": 50, "limit=1": 1, "limit=200": 200, "limit=0": -1, "limit=201": -1, "limit=x": -1, "limit=1&limit=2": -1} {
		q, _ := url.ParseQuery(query)
		n, err := Limit(q)
		if (want < 0) != (err != nil) || want >= 0 && n != want {
			t.Errorf("%q: %d %v", query, n, err)
		}
	}
	q, _ := url.ParseQuery("offset=-1")
	if _, err := Offset(q); err != ErrInvalid {
		t.Error("negative offset accepted")
	}
}

func TestPageShape(t *testing.T) {
	encode := func(v any) string { raw, _ := json.Marshal(v); return string(raw) }
	if got := encode(New[int](nil)); got != `{"items":[]}` {
		t.Error(got)
	}
	if got := encode(Cut([]int{1, 2, 3}, 2, func(int) string { return "c" })); got != `{"items":[1,2],"next_cursor":"c"}` {
		t.Error(got)
	}
	if got := encode(ByOffset([]int{1, 2}, 2, 0, 3)); got != `{"items":[1,2],"total":3,"pagination":{"limit":2,"offset":0,"total":3,"next_offset":2}}` {
		t.Error(got)
	}
	if got := encode(ByOffset([]int{3}, 2, 2, 3)); got != `{"items":[3],"total":3,"pagination":{"limit":2,"offset":2,"total":3,"next_offset":null}}` {
		t.Error(got)
	}
}
