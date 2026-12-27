package operator

import (
	"context"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// totalCap bounds every list total: past it the panel shows "100000+" instead of the query scanning a whole table.
const totalCap = 100000

// countRows counts the rows `from` (a FROM clause with its WHERE) returns, stopping at totalCap.
func countRows(ctx context.Context, tx *db.Tx, from string, args ...any) (total int, capped bool, err error) {
	err = tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM `+from+` LIMIT `+strconv.Itoa(totalCap+1)+`) c`, args...).Scan(&total)
	return min(total, totalCap), total > totalCap, err
}

// rowSet is the rows a list is about: a FROM clause that ends in its WHERE, and the values it names. Only the filters that
// are set become conditions, so each one can use its index.
type rowSet struct {
	from string
	args []any
}

func (r *rowSet) arg(value any) string {
	r.args = append(r.args, value)
	return "$" + strconv.Itoa(len(r.args))
}

// and adds a condition; every ? in it is the one value.
func (r *rowSet) and(condition string, value any) {
	r.from += " AND (" + strings.ReplaceAll(condition, "?", r.arg(value)) + ")"
}

// search keeps the rows where one of the columns contains the word.
func (r *rowSet) search(word string, columns ...string) {
	if word != "" {
		r.and(strings.Join(columns, ` ILIKE ? ESCAPE '\' OR `)+` ILIKE ? ESCAPE '\'`, contains(word))
	}
}

// newest reads one page of a list, newest first: the rows of `rows` by the columns (at, id), after the row the cursor
// of list names. Only the page's own rows are then read in full: `columns` is a select list and its FROM over p (id, at),
// so what is counted or joined for a row costs one page, not the table. fields are the places the row's id and `columns`
// are read into, the id first.
func newest[T any](ctx context.Context, tx *db.Tx, rows rowSet, list paging.List, at, id, columns, after string, limit int, fields func(*T) []any) (page paging.Page[T], err error) {
	total, capped, err := countRows(ctx, tx, rows.from, rows.args...)
	if err != nil {
		return page, err
	}
	position, err := list.Position(after, 2)
	if err != nil {
		return page, ErrInvalid
	}
	if position != nil {
		micros, err := strconv.ParseInt(position[0], 10, 64)
		if err != nil || position[1] == "" {
			return page, ErrInvalid
		}
		rows.from += ` AND (` + at + `,` + id + `)<(` + rows.arg(time.UnixMicro(micros).UTC()) + `,` + rows.arg(position[1]) + `)`
	}
	found, err := tx.Query(ctx, `WITH p AS MATERIALIZED (SELECT `+id+` AS id,`+at+` AS at FROM `+rows.from+
		` ORDER BY `+at+` DESC,`+id+` DESC LIMIT `+strconv.Itoa(limit+1)+`) SELECT p.at,p.id,`+columns+` ORDER BY p.at DESC,p.id DESC`, rows.args...)
	if err != nil {
		return page, err
	}
	defer func() { err = closeRowsError(found, err) }()
	page = paging.New(make([]T, 0, limit))
	page.Total, page.TotalCapped = &total, capped
	var last []string
	for found.Next() {
		var v T
		var rowAt time.Time
		into := fields(&v)
		if err = found.Scan(append([]any{&rowAt}, into...)...); err != nil {
			return page, err
		}
		if len(page.Items) == limit {
			page.NextCursor = list.Cursor(last...)
			return page, nil
		}
		page.Items, last = append(page.Items, v), []string{strconv.FormatInt(rowAt.UnixMicro(), 10), *into[0].(*string)}
	}
	return page, nil
}

// parseFilter reads the url-encoded filter target the handler builds from the query string. Unknown keys and
// oversized or control-character values are refused, so a filter never reaches SQL unchecked.
func parseFilter(target string, keys ...string) (map[string]string, error) {
	values, err := url.ParseQuery(target)
	if err != nil {
		return nil, ErrInvalid
	}
	out := make(map[string]string, len(values))
	for k, v := range values {
		known := false
		for _, key := range keys {
			known = known || k == key
		}
		if !known || len(v) != 1 || len(v[0]) > 128 || strings.ContainsFunc(v[0], func(r rune) bool { return r < ' ' || r == 0x7f }) {
			return nil, ErrInvalid
		}
		out[k] = strings.TrimSpace(v[0])
	}
	return out, nil
}

// contains turns a search word into an ILIKE pattern that treats % and _ literally (use with ESCAPE '\').
func contains(q string) string {
	if q == "" {
		return ""
	}
	return `%` + literal(q) + `%`
}

// literal is the pattern that matches q itself, in any case.
func literal(q string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
}

func oneOf(value string, allowed ...string) bool {
	if value == "" {
		return true
	}
	for _, a := range allowed {
		if value == a {
			return true
		}
	}
	return false
}
