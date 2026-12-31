package httpapi

import (
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/shared/paging"
)

type inventoryQuery struct {
	Limit, Offset   int
	Q, State, Owner string
	Closed          *bool
}

func readInventoryQuery(w http.ResponseWriter, r *http.Request, states []string, allowClosed bool, extraKeys ...string) (inventoryQuery, bool) {
	out := inventoryQuery{}
	values := r.URL.Query()
	bad := func() (inventoryQuery, bool) {
		writeError(w, r, 400, "invalid_inventory_query", "Use one valid limit (1–200), nonnegative offset, and supported inventory filters.")
		return inventoryQuery{}, false
	}
	for _, key := range append([]string{"limit", "offset", "q", "state", "owner", "closed", "cursor", "sort"}, extraKeys...) {
		if len(values[key]) > 1 {
			return bad()
		}
	}
	for key := range values {
		switch key {
		case "limit", "offset", "q", "state", "owner", "closed", "cursor", "sort", "workspace":
		default:
			if !slices.Contains(extraKeys, key) {
				return bad()
			}
		}
	}
	if values.Has("cursor") {
		return bad()
	}
	var err error
	if out.Limit, err = paging.Limit(values); err != nil {
		return bad()
	}
	if out.Offset, err = paging.Offset(values); err != nil {
		return bad()
	}
	out.Q = values.Get("q")
	if !utf8.ValidString(out.Q) || len(out.Q) > 160 || strings.ContainsRune(out.Q, '\x00') {
		return bad()
	}
	out.State = values.Get("state")
	if out.State != "" {
		valid := false
		for _, s := range states {
			if out.State == s {
				valid = true
			}
		}
		if !valid {
			return bad()
		}
	}
	out.Owner = values.Get("owner")
	if !utf8.ValidString(out.Owner) || len(out.Owner) > 128 || strings.ContainsAny(out.Owner, " \t\r\n\x00") {
		return bad()
	}
	if raw, ok := values["closed"]; ok {
		if !allowClosed {
			return bad()
		}
		if raw[0] != "true" && raw[0] != "false" {
			return bad()
		}
		b := raw[0] == "true"
		out.Closed = &b
	}
	if sort := values.Get("sort"); sort != "" && sort != "alias" {
		return bad()
	}
	return out, true
}

// Cursor collections use the same filter validation but reject offset semantics.
func readCursorInventoryQuery(w http.ResponseWriter, r *http.Request, states []string, extraKeys ...string) (inventoryQuery, bool) {
	values := r.URL.Query()
	if len(values["cursor"]) > 1 || values.Has("offset") {
		writeError(w, r, 400, "invalid_inventory_query", "Use one cursor and no offset.")
		return inventoryQuery{}, false
	}
	cloned := r.Clone(r.Context())
	urlCopy := *r.URL
	cloned.URL = &urlCopy
	values.Del("cursor")
	cloned.URL.RawQuery = values.Encode()
	return readInventoryQuery(w, cloned, states, false, extraKeys...)
}

// readMachineIDFilter reads the optional machine_id filter of a list (one machine's terminals, temporary tunnels or
// tunnels): an exact machine id, at most 128 bytes, no whitespace or NUL.
func readMachineIDFilter(w http.ResponseWriter, r *http.Request) (string, bool) {
	return readIDFilter(w, r, "machine_id")
}

func readIDFilter(w http.ResponseWriter, r *http.Request, key string) (string, bool) {
	id := r.URL.Query().Get(key)
	if !utf8.ValidString(id) || len(id) > 128 || strings.ContainsAny(id, " \t\r\n\x00") {
		writeError(w, r, 400, "invalid_inventory_query", "Use one valid limit (1–200), nonnegative offset, and supported inventory filters.")
		return "", false
	}
	return id, true
}

// cursorList names one list of this request's account in its workspace: its cursor pages no other list.
func cursorList(r *http.Request, name, account string) paging.List {
	return paging.List{Name: name, Owner: account + "/" + serviceWorkspace(r).ID}
}

// readKeysetInventoryQuery is readInventoryQuery for a list that also pages by cursor (next_cursor from the
// previous page, never with offset): the cursor's sort key and id, or nil without one.
func readKeysetInventoryQuery(w http.ResponseWriter, r *http.Request, list paging.List, states []string, extraKeys ...string) (inventoryQuery, []string, bool) {
	values := r.URL.Query()
	bad := func() (inventoryQuery, []string, bool) {
		writeError(w, r, 400, "invalid_inventory_query", "Use one valid limit (1–200), an offset or a cursor, and supported inventory filters.")
		return inventoryQuery{}, nil, false
	}
	cursor := values.Get("cursor")
	if len(values["cursor"]) > 1 || (cursor != "" && values.Has("offset")) {
		return bad()
	}
	after, err := list.Position(cursor, 2)
	if err != nil {
		return bad()
	}
	cloned := r.Clone(r.Context())
	urlCopy := *r.URL
	cloned.URL = &urlCopy
	values.Del("cursor")
	cloned.URL.RawQuery = values.Encode()
	query, ok := readInventoryQuery(w, cloned, states, false, extraKeys...)
	return query, after, ok
}

// readOffsetPage reads ?limit and ?offset of a list with page numbers and answers a bad one.
func readOffsetPage(w http.ResponseWriter, r *http.Request) (limit, offset int, ok bool) {
	limit, limitErr := paging.Limit(r.URL.Query())
	offset, offsetErr := paging.Offset(r.URL.Query())
	if limitErr != nil || offsetErr != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Use a limit from 1 to 200 and a nonnegative offset.")
		return 0, 0, false
	}
	return limit, offset, true
}
