// Package paging is the one way a list is asked for and answered: ?limit with ?cursor (keyset lists) or ?offset
// (lists with page numbers), answered {items, total?, next_cursor?, pagination?}. Every list endpoint uses it.
package paging

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"strconv"
)

const (
	DefaultLimit = 50
	MaximumLimit = 200
	// maximumCursor bounds a cursor read from a request.
	maximumCursor = 2048
)

// ErrInvalid is a limit, offset or cursor the list cannot take.
var ErrInvalid = errors.New("invalid page: use a limit from 1 to 200 and the cursor or offset of the previous page")

// Limit reads ?limit.
func Limit(q url.Values) (int, error) { return number(q, "limit", DefaultLimit, 1, MaximumLimit) }

// Offset reads ?offset.
func Offset(q url.Values) (int, error) { return number(q, "offset", 0, 0, math.MaxInt32) }

func number(q url.Values, key string, absent, lowest, highest int) (int, error) {
	values, ok := q[key]
	if !ok {
		return absent, nil
	}
	if len(values) != 1 {
		return 0, ErrInvalid
	}
	n, err := strconv.Atoi(values[0])
	if err != nil || n < lowest || n > highest {
		return 0, ErrInvalid
	}
	return n, nil
}

// List names a list and whose it is. A cursor carries both, so one list's cursor cannot page another.
type List struct{ Name, Owner string }

// Cursor is the next_cursor that continues the list after the row at position.
func (l List) Cursor(position ...string) string {
	raw, _ := json.Marshal(append([]string{l.Name, l.Owner}, position...)) // strings always marshal
	return base64.RawURLEncoding.EncodeToString(raw)
}

// Position reads a cursor of this list: its parts, or nil without one (the first page).
func (l List) Position(cursor string, parts int) ([]string, error) {
	if cursor == "" {
		return nil, nil
	}
	if len(cursor) > maximumCursor {
		return nil, ErrInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	var fields []string
	if err != nil || json.Unmarshal(raw, &fields) != nil || len(fields) != parts+2 || fields[0] != l.Name || fields[1] != l.Owner {
		return nil, ErrInvalid
	}
	return fields[2:], nil
}

// Key reads a cursor whose position is one string: the empty string without one.
func (l List) Key(cursor string) (string, error) {
	position, err := l.Position(cursor, 1)
	if position == nil {
		return "", err
	}
	if position[0] == "" {
		return "", ErrInvalid
	}
	return position[0], nil
}

// Page is the answer of every list. Total is every row the list pages through, absent where it is not counted.
type Page[T any] struct {
	Items []T  `json:"items"`
	Total *int `json:"total,omitempty"`
	// TotalCapped says the count stopped at Total.
	TotalCapped bool   `json:"total_capped,omitempty"`
	NextCursor  string `json:"next_cursor,omitempty"`
	// Pagination is where a list with page numbers stands.
	Pagination *Pagination `json:"pagination,omitempty"`
}

// Pagination is a list read by offset.
type Pagination struct {
	Limit      int  `json:"limit"`
	Offset     int  `json:"offset"`
	Total      int  `json:"total"`
	NextOffset *int `json:"next_offset"`
}

// New is a page of items; it answers [] rather than null.
func New[T any](items []T) Page[T] {
	if items == nil {
		items = []T{}
	}
	return Page[T]{Items: items}
}

// ByOffset is a page read at offset of a list of total rows.
func ByOffset[T any](items []T, limit, offset, total int) Page[T] {
	page := New(items)
	page.Total, page.Pagination = &total, Offsets(limit, offset, len(items), total)
	return page
}

// Offsets is where a page of count rows read at offset stands in total rows.
func Offsets(limit, offset, count, total int) *Pagination {
	p := &Pagination{Limit: limit, Offset: offset, Total: total}
	if next := offset + count; count > 0 && next < total {
		p.NextOffset = &next
	}
	return p
}

// Cut makes a page from a read of up to limit+1 rows: a row past the limit means more follow, and next_cursor
// continues after the last row sent.
func Cut[T any](rows []T, limit int, cursor func(last T) string) Page[T] {
	if len(rows) <= limit {
		return New(rows)
	}
	page := New(rows[:limit])
	page.NextCursor = cursor(rows[limit-1])
	return page
}

// Count is Total, or 0 where the list is not counted.
func (p Page[T]) Count() int {
	if p.Total == nil {
		return 0
	}
	return *p.Total
}
