package selector

import (
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"strings"
	"syscall"
	"testing"
)

func TestLiveChoicesPreserveSelectionAndFilter(t *testing.T) {
	faults := observeReported(t)
	reference := supportref.New()
	ctx := supportref.WithContext(context.Background(), reference)
	input := textinput.New()
	input.SetValue("api")
	m := chooserModel{options: Options{Context: ctx, Subtitle: "Sessions"}, input: input, choices: NewModel([]Item{{ID: "a", Title: "one", Search: "api"}, {ID: "b", Title: "two", Search: "api"}}, 8), width: 80, height: 24}
	m.choices.SetFilter("api")
	m.choices.Move(1)
	updated, _ := m.Update(choicesRefreshed{items: []Item{{ID: "b", Title: "two", Description: "✳ Working", Search: "api"}, {ID: "a", Title: "one", Search: "api"}}})
	m = updated.(chooserModel)
	selected, ok := m.choices.Selected()
	if !ok || selected.ID != "b" || selected.Description != "✳ Working" || m.input.Value() != "api" {
		t.Fatal("refresh lost selection/filter or metadata")
	}
	updated, _ = m.Update(choicesRefreshed{err: errors.Join(errors.New("PRIVATE unavailable"), syscall.EIO)})
	m = updated.(chooserModel)
	if !strings.Contains(m.render(), "showing the last known state") {
		t.Fatal("failed refresh presented stale metadata as current")
	}
	if len(*faults) != 1 || !errors.Is((*faults)[0].err, syscall.EIO) || supportref.FromContext((*faults)[0].ctx) != reference {
		t.Fatalf("refresh failure not correlated: %+v", *faults)
	}
	updated, _ = m.Update(choicesRefreshed{err: syscall.EIO})
	m = updated.(chooserModel)
	if len(*faults) != 1 {
		t.Fatal("refresh episode duplicated observation")
	}
	selected, _ = m.choices.Selected()
	if selected.ID != "b" {
		t.Fatal("failed refresh destroyed selection")
	}
	updated, _ = m.Update(choicesRefreshed{items: []Item{{ID: "b", Title: "two", Description: "\x1b[2Jbad\nvalue", Search: "api"}}})
	m = updated.(chooserModel)
	selected, _ = m.choices.Selected()
	if strings.ContainsAny(selected.Description, "\x1b\n") || strings.Contains(m.render(), "last known state") {
		t.Fatal("refreshed text unsafe or error not cleared")
	}
	panicCause := errors.New("PRIVATE refresh panic")
	m.options.Refresh = func(context.Context) ([]Item, error) { panic(panicCause) }
	_, refresh := m.Update(choicesRefreshTick{})
	msg := refresh()
	refreshed, ok := msg.(choicesRefreshed)
	if !ok || !errors.Is(refreshed.err, tea.ErrProgramPanic) || !errors.Is(refreshed.err, panicCause) || strings.Contains(refreshed.err.Error(), "PRIVATE refresh panic") {
		t.Fatalf("refresh panic was not contained with safe cause retention: %#v", msg)
	}
}

func TestRefreshRecoveryAllowsNextFailureEpisode(t *testing.T) {
	faults := observeReported(t)
	m := chooserModel{options: Options{Context: context.Background()}, choices: NewModel(nil, 8), input: textinput.New()}
	for _, msg := range []choicesRefreshed{{err: syscall.EIO}, {items: []Item{{ID: "one"}}}, {err: syscall.EIO}} {
		updated, _ := m.Update(msg)
		m = updated.(chooserModel)
	}
	if len(*faults) != 2 {
		t.Fatalf("recovery did not reset episode: %d", len(*faults))
	}
}

type reportedFailure struct {
	ctx context.Context
	err error
}

func observeReported(t *testing.T) *[]reportedFailure {
	t.Helper()
	var reported []reportedFailure
	previous := ReportFailure
	ReportFailure = func(ctx context.Context, err error) { reported = append(reported, reportedFailure{ctx, err}) }
	t.Cleanup(func() { ReportFailure = previous })
	return &reported
}
