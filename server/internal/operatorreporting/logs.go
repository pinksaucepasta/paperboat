package operatorreporting

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/paging"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// LogLine is one line of a program's log, as the tracker has it.
type LogLine struct {
	ID        string            `json:"id"`
	Project   string            `json:"project"`
	At        time.Time         `json:"at"`
	Level     string            `json:"level"`
	Text      string            `json:"text"`
	Fields    map[string]string `json:"fields"`
	Reference string            `json:"support_reference,omitempty"` // of the error of the same request
	URL       string            `json:"url"`                         // the logs in the tracker, searched for this text
}

type LogPage = paging.Page[LogLine]

// LogFilter is which lines are asked for; an empty field asks for all.
type LogFilter struct {
	Text  string
	Part  string // one of the configured projects
	Level string // this level and above
	Hours int    // of the last hours
}

var levelsFrom = map[string][]string{"": nil, "info": nil, "warn": {"warn", "error", "fatal"}, "error": {"error", "fatal"}}

// Logs is one page of the log lines of the configured projects, the newest first. Only GlitchTip has this list: with another
// tracker it is empty.
func (s *Service) Logs(ctx context.Context, filter LogFilter, cursor string, limit int) (LogPage, error) {
	page := paging.New[LogLine](nil)
	levels, known := levelsFrom[filter.Level]
	if !known || len(filter.Text) > 200 || filter.Hours < 0 || filter.Hours > 24*31 || filter.Part != "" && !slices.Contains(s.Projects, filter.Part) {
		return page, ErrInvalid
	}
	of := *s
	if filter.Part != "" {
		of.Projects = []string{filter.Part}
	}
	query := url.Values{"level": levels}
	if filter.Text != "" {
		query.Set("query", filter.Text)
	}
	if filter.Hours > 0 {
		query.Set("start", time.Now().UTC().Add(-time.Duration(filter.Hours)*time.Hour).Format(time.RFC3339))
	}
	var lines []struct {
		ID, Level, Body string
		Timestamp       time.Time
		ProjectID       int64
		Data            map[string]any
	}
	ours, next, err := of.ofProjects(ctx, "logs", query, cursor, limit, &lines)
	if errors.Is(err, ErrNotFound) {
		return page, nil
	}
	if err != nil {
		return page, err
	}
	for _, v := range lines[:min(len(lines), limit)] {
		project := ours[strconv.FormatInt(v.ProjectID, 10)]
		if project == "" {
			return LogPage{}, fmt.Errorf("%w: it answered with another project's log", ErrUnavailable)
		}
		line := LogLine{ID: token(v.ID), Project: project, At: v.Timestamp, Level: token(v.Level), Text: text(v.Body), Fields: map[string]string{}}
		if before, last, ok := cutLast(line.Text, " "); ok && reporting.ValidReference(last) {
			line.Text, line.Reference = before, last
		}
		for name, value := range v.Data {
			if said, ok := value.(string); ok && reporting.IsLineField(name) && name != "component" {
				line.Fields[name] = text(said)
			}
		}
		line.URL = s.BaseURL + "/" + url.PathEscape(s.Organization) + "/logs?" + url.Values{"query": {line.Text}}.Encode()
		page.Items = append(page.Items, line)
	}
	page.NextCursor = next
	return page, nil
}

func cutLast(value, separator string) (before, after string, found bool) {
	if i := strings.LastIndex(value, separator); i >= 0 {
		return value[:i], value[i+len(separator):], true
	}
	return value, "", false
}
