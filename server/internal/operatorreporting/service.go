// Package operatorreporting reads the issues and events of our error tracker, through the Sentry web API, for the
// admin panel. It never changes anything there, reads only the configured projects and passes on a bounded,
// named set of fields: never requests, headers, cookies, users, addresses or contexts. What an error said is shown: our
// reporters remove private data before they send it (shared/reporting, server/internal/supportreport).
package operatorreporting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxResponseBytes = 1 << 20
const requestTimeout = 5 * time.Second

var (
	ErrInvalid     = errors.New("invalid error tracker request")
	ErrUnavailable = errors.New("the error tracker is unavailable")
	ErrNotFound    = errors.New("the error tracker does not have it")
)

var safeToken = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// Config names the tracker; config.Validate checked it.
type Config struct {
	BaseURL      string
	Organization string
	Projects     []string
	Token        string
	Transport    http.RoundTripper // nil: the usual one
}

// Inside has requests to host go to address on this machine, over plain HTTP. Any other request goes out as before.
func Inside(host, address string) http.RoundTripper {
	//paperboat:allow-source-policy default-http owner=operatorreporting reason=callers_bound_each_request
	base := http.DefaultTransport
	if host == "" || address == "" {
		return base
	}
	return inside{host, address, base}
}

type inside struct {
	host, address string
	base          http.RoundTripper
}

func (i inside) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != i.host {
		return i.base.RoundTrip(r)
	}
	r = r.Clone(r.Context())
	r.Host, r.URL.Scheme, r.URL.Host = i.host, "http", i.address
	r.Header.Set("X-Forwarded-Proto", "https")
	return i.base.RoundTrip(r)
}

type Service struct {
	Config
	client *http.Client
	known  sync.Map // the projects by slug: their IDs never change
}

// New returns nil for a server without a tracker.
func New(cfg Config) *Service {
	if cfg.BaseURL == "" {
		return nil
	}
	cfg.BaseURL = strings.TrimSuffix(cfg.BaseURL, "/")
	return &Service{Config: cfg, client: &http.Client{
		Timeout:       3 * time.Second,
		Transport:     cfg.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type Issue struct {
	Project   string    `json:"project"`
	ID        string    `json:"id"`
	ShortID   string    `json:"short_id,omitempty"`
	Title     string    `json:"title,omitempty"` // the error's own words
	URL       string    `json:"url"`             // the issue in the tracker
	Level     string    `json:"level,omitempty"`
	Status    string    `json:"status"`
	Count     int64     `json:"count"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

type IssuePage = paging.Page[Issue]

type trackerProject struct{ ID, Slug string }

type trackerIssue struct {
	ID, ShortID, Title, Level, Status, Count, Permalink string
	FirstSeen, LastSeen                                 time.Time
	Project                                             trackerProject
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
	for _, v := range page.Items {
		if v.Count < 1 || v.FirstSeen.IsZero() || v.LastSeen.IsZero() {
			return nil, fmt.Errorf("%w: its issues have no count or times", ErrUnavailable)
		}
	}
	return page.Items, nil
}

func (s *Service) list(ctx context.Context, query url.Values, cursor string, limit int) (IssuePage, error) {
	page := paging.New[Issue](nil)
	var issues []trackerIssue
	ours, next, err := s.ofProjects(ctx, s.Projects, "issues", query, cursor, limit, &issues)
	if err != nil {
		return page, err
	}
	for _, v := range issues[:min(len(issues), limit)] {
		if ours[v.Project.ID] != v.Project.Slug || v.Project.Slug == "" {
			return IssuePage{}, fmt.Errorf("%w: it answered with another project's issue", ErrUnavailable)
		}
		if token(v.ID) != "" {
			page.Items = append(page.Items, s.issue(v))
		}
	}
	page.NextCursor = next
	return page, nil
}

// ofProjects reads one page of the organization's list into into, asked for the configured projects only: their slugs by id,
// and the next page's cursor.
func (s *Service) ofProjects(ctx context.Context, projects []string, list string, query url.Values, cursor string, limit int, into any) (ours map[string]string, next string, err error) {
	if !validCursor(cursor) || limit < 1 || limit > paging.MaximumLimit {
		return nil, "", ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	query.Set("limit", strconv.Itoa(min(limit, 100))) // the tracker answers at most 100 a page
	ours = map[string]string{}
	for _, slug := range projects {
		p, err := s.project(ctx, slug)
		if err != nil {
			return nil, "", err
		}
		ours[p.ID] = p.Slug
		query.Add("project", p.ID)
	}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	header, err := s.get(ctx, "/api/0/organizations/"+url.PathEscape(s.Organization)+"/"+list+"/", query, into)
	if err != nil {
		return nil, "", err
	}
	return ours, nextCursor(header.Get("Link")), nil
}

// project is the tracker's own id for one of the configured projects.
func (s *Service) project(ctx context.Context, slug string) (trackerProject, error) {
	if known, ok := s.known.Load(slug); ok {
		return known.(trackerProject), nil
	}
	var p trackerProject
	_, err := s.get(ctx, "/api/0/projects/"+url.PathEscape(s.Organization)+"/"+url.PathEscape(slug)+"/", nil, &p)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return p, err
	}
	if _, numberErr := strconv.ParseUint(p.ID, 10, 64); err != nil || numberErr != nil || p.Slug != slug {
		return p, fmt.Errorf("%w: it does not know the project %s", ErrUnavailable, slug)
	}
	s.known.Store(slug, p)
	return p, nil
}

func (s *Service) issue(v trackerIssue) Issue {
	id := token(v.ID)
	count, _ := strconv.ParseInt(v.Count, 10, 64)
	return Issue{Project: v.Project.Slug, ID: id, ShortID: token(v.ShortID), Title: text(v.Title),
		URL: s.page(v.Permalink, id), Level: token(v.Level), Status: token(v.Status),
		Count: count, FirstSeen: v.FirstSeen, LastSeen: v.LastSeen}
}

// page is the issue's page in the tracker: the address the tracker names, when it is one of the configured tracker's
// (a subdomain of it too, as Sentry names an organization's), else one made from the configured address.
func (s *Service) page(permalink, id string) string {
	base, baseErr := url.Parse(s.BaseURL)
	u, err := url.Parse(permalink)
	if baseErr == nil && err == nil && len(permalink) <= maxText && u.Scheme == base.Scheme && u.User == nil &&
		(u.Host == base.Host || strings.HasSuffix(u.Host, "."+base.Host)) {
		return u.String()
	}
	return s.BaseURL + "/" + url.PathEscape(s.Organization) + "/issues/" + id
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
	if response.StatusCode == http.StatusNotFound {
		return nil, errors.Join(ErrUnavailable, ErrNotFound)
	}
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

// token drops what does not look like an id or a word.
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
