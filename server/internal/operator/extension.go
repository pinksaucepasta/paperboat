package operator

import (
	"context"
	"github.com/pinksaucepasta/paperboat/shared/paging"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// What the lists an edition adds (Service.Add) share with the core's: the same filters, totals and cursor.
var (
	ParseFilter = parseFilter
	OneOf       = oneOf
)

// RowSet is the rows a list is about: a FROM clause that ends in its WHERE, and the values it names.
type RowSet struct{ rows rowSet }

func NewRowSet(from string) *RowSet { return &RowSet{rowSet{from: from}} }

// And adds a condition; every ? in it is the one value.
func (r *RowSet) And(condition string, value any) { r.rows.and(condition, value) }

// Newest reads one page of a list, newest first (see newest).
func Newest[T any](ctx context.Context, tx *db.Tx, r *RowSet, list paging.List, at, id, columns, after string, limit int, fields func(*T) []any) (paging.Page[T], error) {
	return newest(ctx, tx, r.rows, list, at, id, columns, after, limit, fields)
}
