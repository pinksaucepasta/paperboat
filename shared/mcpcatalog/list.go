package mcpcatalog

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// List is the paging every list tool takes.
type List struct {
	Limit  int `json:"limit,omitempty" jsonschema:"most items to return: 1 to 200, default 50"`
	Offset int `json:"offset,omitempty" jsonschema:"skip this many items: next_offset of the last answer"`
}

const (
	maxOffset = 10000
	// maxQueries bounds the API requests one list call fans out to.
	maxQueries = 24
)

func (l List) bounds() (limit, offset int, err error) {
	limit = l.Limit
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 200 {
		return 0, 0, errors.New("limit must be between 1 and 200")
	}
	if l.Offset < 0 || l.Offset > maxOffset {
		return 0, 0, errors.New("offset must be between 0 and 10000; use filters instead")
	}
	return limit, l.Offset, nil
}

// combine is every combination of filters that take several values: the API takes one value per filter, so one call here
// asks it once per combination and joins the answers. Empty filters are left out.
func combine(filters map[string][]string) ([]url.Values, error) {
	queries := []url.Values{{}}
	for name, values := range filters {
		values = slices.DeleteFunc(slices.Clone(values), func(v string) bool { return v == "" })
		slices.Sort(values)
		if values = slices.Compact(values); len(values) == 0 {
			continue
		}
		var next []url.Values
		for _, query := range queries {
			for _, value := range values {
				one := url.Values{name: {value}}
				for key, set := range query {
					one[key] = set
				}
				next = append(next, one)
			}
		}
		if queries = next; len(queries) > maxQueries {
			return nil, errors.New("too many filter values at once; ask in smaller groups")
		}
	}
	return queries, nil
}

// collect reads a cursor list for every query, drops duplicates, sorts when it joined several answers, and returns the
// asked page.
func (c *Caller) collect(ctx context.Context, list List, filters map[string][]string, compare func(a, b row) int, keep func(row) bool, segments ...string) (Page, error) {
	limit, offset, err := list.bounds()
	if err != nil {
		return Page{}, err
	}
	queries, err := combine(filters)
	if err != nil {
		return Page{}, err
	}
	want := offset + limit + 1
	var all []row
	seen := map[string]bool{}
	for _, query := range queries {
		found, cursor := 0, ""
		for found < want {
			query.Set("limit", strconv.Itoa(min(200, want-found)))
			if keep != nil {
				query.Set("limit", "200")
			}
			if cursor != "" {
				query.Set("cursor", cursor)
			}
			var page struct {
				Items      []row  `json:"items"`
				NextCursor string `json:"next_cursor"`
			}
			if err := c.get(ctx, &page, query, segments...); err != nil {
				return Page{}, err
			}
			for _, item := range page.Items {
				id := text(item, "id")
				if id != "" && seen[id] || keep != nil && !keep(item) {
					continue
				}
				seen[id] = true
				all = append(all, item)
				found++
			}
			if page.NextCursor == "" || page.NextCursor == cursor || len(page.Items) == 0 {
				break
			}
			cursor = page.NextCursor
		}
	}
	if len(queries) > 1 {
		slices.SortStableFunc(all, compare)
	}
	return paged(all, limit, offset), nil
}

// all reads every page of an offset list: an answer never silently stops at the first page.
func (c *Caller) all(ctx context.Context, query url.Values, segments ...string) ([]row, error) {
	if query == nil {
		query = url.Values{}
	}
	query.Set("limit", "200")
	items := []row{}
	for offset := 0; ; {
		var page struct {
			Items      []row `json:"items"`
			Pagination struct {
				NextOffset *int `json:"next_offset"`
			} `json:"pagination"`
		}
		query.Set("offset", strconv.Itoa(offset))
		if err := c.get(ctx, &page, query, segments...); err != nil {
			return nil, err
		}
		items = append(items, page.Items...)
		next := page.Pagination.NextOffset
		if next == nil {
			return items, nil
		}
		if *next <= offset {
			return nil, errors.New("the list's pages did not advance")
		}
		offset = *next
	}
}

func paged(all []row, limit, offset int) Page {
	page := Page{offset: offset}
	if offset < len(all) {
		page.Items = all[offset:min(len(all), offset+limit)]
	}
	if offset+limit < len(all) {
		page.NextOffset = offset + limit
	}
	return page
}

func (p Page) each(change func(row) row) Page {
	for i := range p.Items {
		p.Items[i] = change(p.Items[i])
	}
	return p
}

func byField(name string) func(a, b row) int {
	return func(a, b row) int { return strings.Compare(text(a, name), text(b, name)) }
}

func newestFirst(name string) func(a, b row) int {
	return func(a, b row) int { return strings.Compare(text(b, name), text(a, name)) }
}

// resolveMachines turns names or IDs into machines, in order: an exact ID wins, else the one machine of that name.
func (c *Caller) machines(ctx context.Context, refs []string) ([]row, error) {
	out := make([]row, 0, len(refs))
	for _, ref := range refs {
		machine, err := c.machine(ctx, ref)
		if err != nil {
			return nil, err
		}
		out = append(out, machine)
	}
	return out, nil
}

func ids(from []row) []string {
	out := make([]string, len(from))
	for i := range from {
		out[i] = text(from[i], "id")
	}
	return out
}
