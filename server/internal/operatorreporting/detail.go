package operatorreporting

// Only what the Sentry web API and SDK define is used, so any server that speaks it works:
// https://docs.sentry.io/api/events/retrieve-an-event-for-a-project/, .../retrieve-an-issue-event/ and
// .../retrieve-an-issue/. An event has groupID, tags [{key, value}] and entries "exception" and "breadcrumbs"; frames have
// lineNo and inApp and come oldest call first (https://develop.sentry.dev/sdk/data-model/event-payloads/stacktrace/).
// The issue routes are the ones without an organization, which compatible servers of any age have.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

const (
	maxFrames      = 50
	maxBreadcrumbs = 30
	maxText        = 512
)

var (
	eventID = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	issueID = regexp.MustCompile(`^[0-9]{1,19}$`)
)

// ourTags are the tags our reporters set (shared/reporting, cli/internal/errorreport, packages/ui/lib/sentry-mask.ts).
// Every other tag, also the ones the tracker adds itself (user, server name, browser), stays there.
var ourTags = map[string]bool{
	"bugreport_reference": true, "cause": true, "cause_code": true, "code": true, "component": true, "correlation_id": true,
	"digest": true, "errno": true, "error_chain": true, "error_message": true, "error_type": true, "http_status": true,
	"instance": true, "log_level": true, "name": true, "node": true, "node_name": true, "operation": true, "outcome": true,
	"readiness_probe": true, "region": true, "request_id": true, "runtime": true, "service_component": true, "site": true,
	"source_file": true, "source_function": true, "source_line": true, "stage": true, "support_reference": true,
	"suppressed_events": true,
}

// Frame is one call of a stack.
type Frame struct {
	Function string `json:"function,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	InApp    bool   `json:"in_app"`
}

type Breadcrumb struct {
	Time     *time.Time `json:"time,omitempty"`
	Category string     `json:"category,omitempty"`
	Message  string     `json:"message,omitempty"`
}

// Detail is one issue and what one of its events said.
type Detail struct {
	Issue
	Type        string            `json:"type,omitempty"`
	Value       string            `json:"value,omitempty"`
	Release     string            `json:"release,omitempty"`
	Environment string            `json:"environment,omitempty"`
	Frames      []Frame           `json:"frames"` // the newest call first
	Tags        map[string]string `json:"tags"`
	Breadcrumbs []Breadcrumb      `json:"breadcrumbs"` // the oldest first
}

type trackerEvent struct {
	GroupID string
	Tags    []struct{ Key, Value string }
	Entries []struct {
		Type string
		Data json.RawMessage
	}
}

type trackerException struct {
	Type, Value string
	Stacktrace  struct {
		Frames []struct {
			Function, Filename, AbsPath, Module string
			LineNo                              int
			InApp                               bool
		}
	}
}

// Event is what the tracker has of the event with this id, in whichever of the configured projects it is.
func (s *Service) Event(ctx context.Context, id string) (Detail, error) {
	if !eventID.MatchString(id) {
		return Detail{}, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	for _, slug := range s.Projects {
		var event trackerEvent
		path := "/api/0/projects/" + url.PathEscape(s.Organization) + "/" + url.PathEscape(slug) + "/events/" + id + "/"
		_, err := s.get(ctx, path, nil, &event)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return Detail{}, err
		}
		issue, err := s.readIssue(ctx, event.GroupID)
		if err != nil {
			return Detail{}, err
		}
		if issue.Project.Slug != slug {
			return Detail{}, fmt.Errorf("%w: it answered with another project's issue", ErrUnavailable)
		}
		return s.detail(issue, event)
	}
	return Detail{}, ErrNotFound
}

// IssueDetail is one issue of a configured project and its latest event.
func (s *Service) IssueDetail(ctx context.Context, slug, id string) (Detail, error) {
	if !issueID.MatchString(id) {
		return Detail{}, ErrInvalid
	}
	if !slices.Contains(s.Projects, slug) {
		return Detail{}, ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	project, err := s.project(ctx, slug)
	if err != nil {
		return Detail{}, err
	}
	issue, err := s.readIssue(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	if issue.Project != project {
		return Detail{}, ErrNotFound
	}
	var event trackerEvent
	// An issue whose events the tracker no longer keeps still has its counts.
	if _, err := s.get(ctx, "/api/0/issues/"+id+"/events/latest/", nil, &event); err != nil && !errors.Is(err, ErrNotFound) {
		return Detail{}, err
	}
	return s.detail(issue, event)
}

func (s *Service) readIssue(ctx context.Context, id string) (trackerIssue, error) {
	var issue trackerIssue
	if !issueID.MatchString(id) {
		return issue, fmt.Errorf("%w: its issue has no id", ErrUnavailable)
	}
	_, err := s.get(ctx, "/api/0/issues/"+id+"/", nil, &issue)
	if err == nil && issue.ID != id {
		err = fmt.Errorf("%w: it answered with another issue", ErrUnavailable)
	}
	return issue, err
}

func (s *Service) detail(issue trackerIssue, event trackerEvent) (Detail, error) {
	d := Detail{Issue: s.issue(issue), Frames: []Frame{}, Tags: map[string]string{}, Breadcrumbs: []Breadcrumb{}}
	for _, tag := range event.Tags {
		switch {
		case tag.Key == "release":
			d.Release = text(tag.Value)
		case tag.Key == "environment":
			d.Environment = text(tag.Value)
		case ourTags[tag.Key]:
			d.Tags[tag.Key] = text(tag.Value)
		}
	}
	for _, entry := range event.Entries {
		var err error
		switch entry.Type {
		case "exception":
			err = d.exception(entry.Data)
		case "breadcrumbs":
			err = d.breadcrumbs(entry.Data)
		}
		if err != nil {
			return Detail{}, errors.Join(ErrUnavailable, err)
		}
	}
	return d, nil
}

// exception takes the error that was thrown, the last of a chain.
func (d *Detail) exception(data json.RawMessage) error {
	var chain struct{ Values []trackerException }
	if err := json.Unmarshal(data, &chain); err != nil || len(chain.Values) == 0 {
		return err
	}
	thrown := chain.Values[len(chain.Values)-1]
	d.Type, d.Value = text(thrown.Type), text(thrown.Value)
	frames := thrown.Stacktrace.Frames
	for i := len(frames) - 1; i >= 0 && len(d.Frames) < maxFrames; i-- {
		file := frames[i].Filename
		if frames[i].AbsPath != "" && (file == "" || !strings.ContainsAny(file, `/\`) && strings.ContainsAny(frames[i].AbsPath, `/\`)) {
			file = frames[i].AbsPath
		}
		if file == "" {
			file = frames[i].Module
		} else if !strings.Contains(file, "://") {
			file = reporting.SafeSourceFile(file)
		}
		d.Frames = append(d.Frames, Frame{Function: text(frames[i].Function), File: text(file), Line: max(frames[i].LineNo, 0), InApp: frames[i].InApp})
	}
	return nil
}

func (d *Detail) breadcrumbs(data json.RawMessage) error {
	var list struct {
		Values []struct {
			Timestamp         *time.Time
			Category, Message string
		}
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	for _, v := range list.Values[max(len(list.Values)-maxBreadcrumbs, 0):] {
		d.Breadcrumbs = append(d.Breadcrumbs, Breadcrumb{Time: v.Timestamp, Category: text(v.Category), Message: text(v.Message)})
	}
	return nil
}

// text makes a string of the tracker safe to show: no control or direction characters, at most maxText characters.
func text(v string) string {
	v = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, v))
	if runes := []rune(v); len(runes) > maxText {
		return string(runes[:maxText])
	}
	return v
}
