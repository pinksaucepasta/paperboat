// Package operatorreporting reads the issues of our error tracker (GlitchTip, through its Sentry-compatible API) for the
// admin panel. It never changes anything there and passes on only ids, counts and times: what an error said stays in the
// tracker.
package operatorreporting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxResponseBytes = 1 << 20
const requestTimeout = 5 * time.Second

var (
	ErrInvalid     = errors.New("invalid error tracker request")
	ErrUnavailable = errors.New("the error tracker is unavailable")
)

var safeToken = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// Config names the tracker; config.Validate checked it.
type Config struct {
	BaseURL      string
	Organization string
	Projects     []string
	Token        string
}

type Service struct {
	Config
	client *http.Client
}

// New returns nil for a server without a tracker.
func New(cfg Config) *Service {
	if cfg.BaseURL == "" {
		return nil
	}
	cfg.BaseURL = strings.TrimSuffix(cfg.BaseURL, "/")
	return &Service{Config: cfg, client: &http.Client{
		Timeout:       3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type Issue struct {
	Project   string    `json:"project"`
	ID        string    `json:"id"`
	ShortID   string    `json:"short_id,omitempty"`
	URL       string    `json:"url"` // the issue in the tracker
	Level     string    `json:"level,omitempty"`
	Status    string    `json:"status"`
	Count     int64     `json:"count"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

type IssuePage struct {
	Issues     []Issue `json:"issues"`
	NextCursor string  `json:"next_cursor,omitempty"`
}

type trackerProject struct{ ID, Slug string }

type trackerIssue struct {
	ID, ShortID, Level, Status, Count string
	FirstSeen, LastSeen               time.Time
	Project                           trackerProject
}

// ListIssues is one page of the configured projects' issues, the newest first.
func (s *Service) ListIssues(ctx context.Context, cursor string, limit int) (IssuePage, error) {
	return s.list(ctx, url.Values{}, cursor, limit)
}

// Latest is the configured projects' issues that match search ("is:unresolved"), the last seen first. An answer without
// counts or times is no answer: everything in it would look new.
func (s *Service) Latest(ctx context.Context, search string) ([]Issue, error) {
	page, err := s.list(ctx, url.Values{"query": {search}, "sort": {"-last_seen"}}, "", 100)
	if err != nil {
		return nil, err
	}
	for _, v := range page.Issues {
		if v.Count < 1 || v.FirstSeen.IsZero() || v.LastSeen.IsZero() {
			return nil, fmt.Errorf("%w: its issues have no count or times", ErrUnavailable)
		}
	}
	return page.Issues, nil
}

func (s *Service) list(ctx context.Context, query url.Values, cursor string, limit int) (IssuePage, error) {
	page := IssuePage{Issues: []Issue{}}
	if !validCursor(cursor) || limit < 1 || limit > 100 {
		return page, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	query.Set("limit", strconv.Itoa(limit))
	ours := map[trackerProject]bool{}
	for _, slug := range s.Projects {
		var p trackerProject
		if _, err := s.get(ctx, "/api/0/projects/"+url.PathEscape(s.Organization)+"/"+url.PathEscape(slug)+"/", nil, &p); err != nil {
			return page, err
		}
		if _, err := strconv.ParseUint(p.ID, 10, 64); err != nil || p.Slug != slug {
			return page, fmt.Errorf("%w: it does not know the project %s", ErrUnavailable, slug)
		}
		ours[p] = true
		query.Add("project", p.ID)
	}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	var issues []trackerIssue
	header, err := s.get(ctx, "/api/0/organizations/"+url.PathEscape(s.Organization)+"/issues/", query, &issues)
	if err != nil {
		return page, err
	}
	for _, v := range issues[:min(len(issues), limit)] {
		if !ours[v.Project] {
			return IssuePage{}, fmt.Errorf("%w: it answered with another project's issue", ErrUnavailable)
		}
		id := token(v.ID)
		if id == "" {
			continue
		}
		count, _ := strconv.ParseInt(v.Count, 10, 64)
		page.Issues = append(page.Issues, Issue{Project: v.Project.Slug, ID: id, ShortID: token(v.ShortID), URL: s.BaseURL + "/" + url.PathEscape(s.Organization) + "/issues/" + id,
			Level: token(v.Level), Status: token(v.Status), Count: count, FirstSeen: v.FirstSeen, LastSeen: v.LastSeen})
	}
	page.NextCursor = nextCursor(header.Get("Link"))
	return page, nil
}

func (s *Service) get(ctx context.Context, path string, query url.Values, into any) (http.Header, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.BaseURL+path+"?"+query.Encode(), nil)
	if err != nil {
		return nil, errors.Join(ErrUnavailable, err)
	}
	request.Header.Set("Authorization", "Bearer "+s.Token)
	request.Header.Set("Accept", "application/json")
	response, err := s.client.Do(request)
	if err != nil {
		return nil, errors.Join(ErrUnavailable, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: it answered %d", ErrUnavailable, response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return nil, errors.Join(ErrUnavailable, err)
	}
	if len(body) > maxResponseBytes {
		return nil, fmt.Errorf("%w: its answer is too large", ErrUnavailable)
	}
	if err := json.Unmarshal(body, into); err != nil {
		return nil, errors.Join(ErrUnavailable, err)
	}
	return response.Header, nil
}

// token drops what does not look like an id or a word: nothing an error said may pass.
func token(v string) string {
	if !safeToken.MatchString(v) {
		return ""
	}
	return v
}

func validCursor(v string) bool { return len(v) <= 256 && !strings.ContainsAny(v, "\r\n") }

// nextCursor reads the next page's cursor from the Link header, empty on the last page.
func nextCursor(link string) string {
	for part := range strings.SplitSeq(link, ",") {
		if !strings.Contains(part, `rel="next"`) || !strings.Contains(part, `results="true"`) {
			continue
		}
		_, address, _ := strings.Cut(part, "<")
		address, _, _ = strings.Cut(address, ">")
		if u, err := url.Parse(address); err == nil && validCursor(u.Query().Get("cursor")) {
			return u.Query().Get("cursor")
		}
	}
	return ""
}
