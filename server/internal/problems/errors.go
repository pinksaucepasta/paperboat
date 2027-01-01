package problems

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorreporting"
)

// The error tracker's rules: an issue that is new, came back, or happens often. Only ids, counts and times come from the
// tracker (operatorreporting), so a problem says where to look, never what the error said.

const (
	errorsEvery  = 5 * time.Minute  // how often the tracker is asked
	silentErrors = 20 * time.Minute // and how long it may not answer
	errorsOften  = 10               // times within the last half to whole hour
	errorWindow  = 30 * time.Minute
	errorQuiet   = 24 * time.Hour // an error nobody saw for this long is over
	manyNew      = 3              // more new errors than this are one problem
	newErrors    = "errors:new"   // its key
)

// ErrorLook is what the tracker answered so far; a check keeps it for the next one.
type ErrorLook struct {
	Since    time.Time             `json:"since"` // the first answer: only what comes after it is new
	Seen     time.Time             `json:"seen"`  // the last answer, or the first question while there is none
	Issues   map[string]errorIssue `json:"issues"`
	Resolved []string              `json:"resolved"`
}

type errorCount struct {
	N  int64     `json:"n"`
	At time.Time `json:"at"`
}

type errorIssue struct {
	Name, Project string
	Last          time.Time
	Older, Newer  errorCount // the rate is what lies between them
	Opened        time.Time  // zero: it was there at the first answer and has not stood out since
	Back, Often   bool
}

// nextErrors is the look after the tracker answered again.
func nextErrors(old ErrorLook, open, solved []operatorreporting.Issue, now time.Time) ErrorLook {
	next := ErrorLook{Since: old.Since, Seen: now, Issues: map[string]errorIssue{}}
	if next.Since.IsZero() {
		next.Since = now
	}
	wasSolved := map[string]bool{}
	for _, id := range old.Resolved {
		wasSolved[id] = true
	}
	for _, i := range solved {
		next.Resolved = append(next.Resolved, i.ID)
	}
	for _, i := range open {
		if now.Sub(i.LastSeen) > errorQuiet {
			continue
		}
		issue, known := old.Issues[i.ID]
		if !known {
			if i.FirstSeen.Before(next.Since) {
				issue.Older.N = i.Count
			}
			issue.Older.At, issue.Newer = now, errorCount{i.Count, now}
		}
		if now.Sub(issue.Newer.At) >= errorWindow {
			issue.Older, issue.Newer = issue.Newer, errorCount{i.Count, now}
		} else {
			issue.Newer.N = max(issue.Newer.N, i.Count)
		}
		issue.Name, issue.Project, issue.Last = i.ShortID, i.Project, i.LastSeen
		if issue.Name == "" {
			issue.Name = i.Project + " " + i.ID
		}
		issue.Back = issue.Back || wasSolved[i.ID]
		rate := issue.Newer.N - issue.Older.N
		issue.Often = rate >= errorsOften || issue.Often && rate > 0
		if issue.Opened.IsZero() && (!i.FirstSeen.Before(next.Since) || issue.Back || issue.Often) {
			issue.Opened = now
		}
		next.Issues[i.ID] = issue
	}
	return next
}

func errorFindings(w World) []Finding {
	if w.Errors == nil {
		return nil
	}
	var out []Finding
	var newest time.Time
	var seen int64
	fresh, parts := map[string]bool{}, map[string]bool{}
	for _, id := range slices.Sorted(maps.Keys(w.Errors.Issues)) {
		i := w.Errors.Issues[id]
		if i.Opened.IsZero() || w.Now.Sub(i.Last) > errorQuiet {
			continue
		}
		// The key names the error's page in the admin panel (Problem.link).
		key := "error:" + i.Project + "/" + id
		rule, title, what := "error_new", "New error "+i.Name, fmt.Sprintf("New in %s, seen %s.", i.Project, plural(int(i.Newer.N), "time"))
		switch {
		case i.Often:
			rule, title, what = "error_often", "Error "+i.Name+" happens often", fmt.Sprintf("In %s, %d times in the last hour.", i.Project, i.Newer.N-i.Older.N)
		case i.Back:
			rule, title, what = "error_back", "Error "+i.Name+" came back", fmt.Sprintf("In %s, solved before and seen again.", i.Project)
		default:
			fresh[key], parts[i.Project], seen = true, true, seen+i.Newer.N
			if i.Opened.After(newest) {
				newest = i.Opened
			}
		}
		out = append(out, finding(rule, key, "errors", title, what, i.Opened))
	}
	if len(fresh) > manyNew {
		all := finding("error_new", newErrors, "errors", fmt.Sprintf("%d new errors", len(fresh)),
			fmt.Sprintf("New in %s, seen %s in all.", strings.Join(slices.Sorted(maps.Keys(parts)), ", "), plural(int(seen), "time")), newest)
		all.Renews = true
		out = append(slices.DeleteFunc(out, func(f Finding) bool { return fresh[f.Key] }), all)
	}
	if w.Now.Sub(w.Errors.Seen) > silentErrors {
		out = append(out, finding("report_stopped", "silent:errors", "errors", "The error tracker stopped answering", "New errors are not noticed.", w.Errors.Seen))
	}
	return out
}

// lookAtErrors is the kept look, asked again when it is time. A tracker that does not answer changes nothing: its silence
// becomes a problem of its own.
func (s *Service) lookAtErrors(ctx context.Context, now time.Time) (ErrorLook, error) {
	var look ErrorLook
	var stored []byte
	err := s.Store.Pool().QueryRow(ctx, `SELECT errors FROM paperboat.installation_health`).Scan(&stored)
	if err == nil {
		err = json.Unmarshal(stored, &look)
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return look, fmt.Errorf("read what the error tracker said: %w", err)
	}
	if !look.Since.IsZero() && now.Sub(look.Seen) < errorsEvery {
		return look, nil
	}
	open, err := s.Tracker(ctx, "is:unresolved")
	var solved []operatorreporting.Issue
	if err == nil {
		solved, err = s.Tracker(ctx, "is:resolved")
	}
	if err != nil {
		slog.WarnContext(ctx, "the error tracker did not answer", "error", err)
		if look.Seen.IsZero() {
			look.Seen = now
		}
		return look, nil
	}
	return nextErrors(look, open, solved, now), nil
}
