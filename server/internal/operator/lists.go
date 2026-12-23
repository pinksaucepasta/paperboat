package operator

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// totalCap bounds every list total: past it the panel shows "100000+" instead of the query scanning a whole table.
const totalCap = 100000

// Counted is embedded in every list page so the panel can show "a–b of N" and real page controls.
type Counted struct {
	Total       int64 `json:"total"`
	TotalCapped bool  `json:"total_capped,omitempty"`
}

// countRows counts the rows `from` (a FROM clause with its WHERE) returns, stopping at totalCap.
func countRows(ctx context.Context, tx *db.Tx, from string, args ...any) (Counted, error) {
	var n int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM `+from+` LIMIT `+strconv.Itoa(totalCap+1)+`) c`, args...).Scan(&n); err != nil {
		return Counted{}, err
	}
	return counted(n), nil
}

func counted(n int64) Counted { return Counted{Total: min(n, totalCap), TotalCapped: n > totalCap} }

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
// names. Only the page's own rows are then read in full: `columns` is a select list and its FROM over p (id, at), so what
// is counted or joined for a row costs one page, not the table. fields are the places the row's id and `columns`
// are read into, the id first.
func newest[T any](ctx context.Context, tx *db.Tx, rows rowSet, at, id, columns, after string, limit int, fields func(*T) []any) (_ Counted, items []T, next string, err error) {
	total, err := countRows(ctx, tx, rows.from, rows.args...)
	if err != nil {
		return total, nil, "", err
	}
	if after != "" {
		before, beforeID, ok := parseCursor(after)
		if !ok {
			return total, nil, "", ErrInvalid
		}
		rows.from += ` AND (` + at + `,` + id + `)<(` + rows.arg(before) + `,` + rows.arg(beforeID) + `)`
	}
	found, err := tx.Query(ctx, `WITH p AS MATERIALIZED (SELECT `+id+` AS id,`+at+` AS at FROM `+rows.from+
		` ORDER BY `+at+` DESC,`+id+` DESC LIMIT `+strconv.Itoa(limit+1)+`) SELECT p.at,p.id,`+columns+` ORDER BY p.at DESC,p.id DESC`, rows.args...)
	if err != nil {
		return total, nil, "", err
	}
	defer func() { err = closeRowsError(found, err) }()
	items = make([]T, 0, limit)
	var last string
	for found.Next() {
		var v T
		var rowAt time.Time
		into := fields(&v)
		if err = found.Scan(append([]any{&rowAt}, into...)...); err != nil {
			return total, nil, "", err
		}
		if len(items) == limit {
			return total, items, last, nil
		}
		items, last = append(items, v), strconv.FormatInt(rowAt.UnixMicro(), 10)+"."+*into[0].(*string)
	}
	return total, items, "", nil
}

// parseCursor reads "<microseconds>.<id>", the last row of the page before.
func parseCursor(cursor string) (time.Time, string, bool) {
	at, id, ok := strings.Cut(cursor, ".")
	micros, err := strconv.ParseInt(at, 10, 64)
	return time.UnixMicro(micros).UTC(), id, ok && err == nil && id != ""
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
