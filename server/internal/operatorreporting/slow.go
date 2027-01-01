package operatorreporting

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/paging"
)

// SlowRequest is one request or page of a program, with the times of the ones that were recorded: a sample, not every one.
type SlowRequest struct {
	Project  string    `json:"project"`
	Name     string    `json:"name"`
	URL      string    `json:"url"`        // its page in the tracker
	Typical  float64   `json:"typical_ms"` // half took less
	Slow     float64   `json:"slow_ms"`    // one in twenty took longer
	Count    int64     `json:"count"`
	LastSeen time.Time `json:"last_seen"`
}

type SlowRequestPage = paging.Page[SlowRequest]

// SlowRequests is one page of what the configured projects recorded, the slowest on average first. Only GlitchTip has this
// list: with another tracker it is empty.
func (s *Service) SlowRequests(ctx context.Context, cursor string, limit int) (SlowRequestPage, error) {
	page := paging.New[SlowRequest](nil)
	var groups []struct {
		ID, Project, Count int64
		Transaction        string
		Method             *string
		P50, P95           float64
		LastSeen           time.Time
	}
	ours, next, err := s.ofProjects(ctx, s.Projects, "transaction-groups", url.Values{"sort": {"-avg_duration"}}, cursor, limit, &groups)
	if errors.Is(err, ErrNotFound) {
		return page, nil
	}
	if err != nil {
		return page, err
	}
	for _, v := range groups[:min(len(groups), limit)] {
		project := ours[strconv.FormatInt(v.Project, 10)]
		if project == "" {
			return SlowRequestPage{}, fmt.Errorf("%w: it answered with another project's request", ErrUnavailable)
		}
		name := text(v.Transaction)
		if v.Method != nil && *v.Method != "" {
			name = text(*v.Method + " " + name)
		}
		page.Items = append(page.Items, SlowRequest{Project: project, Name: name, Typical: v.P50, Slow: v.P95, Count: v.Count, LastSeen: v.LastSeen,
			URL: s.BaseURL + "/" + url.PathEscape(s.Organization) + "/performance/transaction-groups/" + strconv.FormatInt(v.ID, 10)})
	}
	page.NextCursor = next
	return page, nil
}
