package main

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
)

// covR2HomeAPreviewClient serves one ready lease and the next cursor named
// for the requested cursor; any other request fails the test.
func covR2HomeAPreviewClient(t *testing.T, rec *covR2HomeARecorder, nextByCursor map[string]string) *api.Client {
	t.Helper()
	server := newPreviewCommandServer(t, func(r *http.Request, _ map[string]any) (any, string, int) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/previews" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			return nil, "", http.StatusNotFound
		}
		cursor := r.URL.Query().Get("cursor")
		rec.recordCursor(cursor)
		next, ok := nextByCursor[cursor]
		if !ok {
			t.Errorf("unexpected list cursor %q", cursor)
			return nil, "", http.StatusNotFound
		}
		lease := previewCommandLease(covR2HomeALeaseID, "machine_cli", "session_cli", "foreground", "http", "127.0.0.1:3000", "ready")
		return map[string]any{"items": []any{lease}, "next_cursor": next}, "", http.StatusOK
	})
	t.Cleanup(server.Close)
	return api.New(server.URL, config.Credential{AccessToken: "test-token"}, server.Client())
}

func covR2HomeAPreviewFixture(t *testing.T, nextByCursor map[string]string) *covR2HomeAFixture {
	t.Helper()
	f := covR2HomeANewFixture(t)
	client := covR2HomeAPreviewClient(t, f.rec, nextByCursor)
	f.previewClient = func(*cobra.Command) (*api.Client, error) { return client, nil }
	return f
}

func TestCovR2HomeAPreviewListPaginationGuard(t *testing.T) {
	f := covR2HomeAPreviewFixture(t, map[string]string{"": "cursor_2", "cursor_2": "cursor_2"})
	f.chooser.steps = []covR2HomeAStep{{pick: "next"}, {pick: "next"}}
	err := actionHomePreviewList(f.command())
	if err == nil || err.Error() != "inventory pagination did not advance" {
		t.Fatalf("err = %v, want %q", err, "inventory pagination did not advance")
	}
	if got := f.rec.requestedCursors(); !slices.Equal(got, []string{"", "cursor_2"}) {
		t.Errorf("requested cursors = %q, want the first page then the repeated cursor", got)
	}
	if got := f.rec.executions(); len(got) != 0 {
		t.Errorf("executions = %v, want nothing executed on the guard refusal", got)
	}
	if got := f.rec.shownResults(); len(got) != 0 {
		t.Errorf("shown = %+v, want nothing displayed", got)
	}
	if len(f.confirmer.titles) != 0 {
		t.Errorf("confirmations = %v, want none", f.confirmer.titles)
	}
	if len(f.chooser.offers) != 2 {
		t.Fatalf("choose calls = %d, want 2", len(f.chooser.offers))
	}
	covR2HomeAAssertIDs(t, "first page", f.chooser.offers[0], []string{covR2HomeALeaseID, "refresh", "filter", "next"})
	covR2HomeAAssertIDs(t, "second page", f.chooser.offers[1], []string{covR2HomeALeaseID, "refresh", "filter", "previous", "next"})
}

func TestCovR2HomeAPreviewListStopRequiresConfirm(t *testing.T) {
	tests := []struct {
		name      string
		answer    bool
		wantExecs [][]string
		wantShown []covR2HomeAShown
	}{
		{
			name:   "confirm no stops nothing",
			answer: false,
		},
		{
			name:      "confirm yes stops the lease",
			answer:    true,
			wantExecs: [][]string{{"preview", "stop", covR2HomeALeaseID}},
			wantShown: []covR2HomeAShown{{title: "pb preview stop", content: "first line\nsecond line"}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := covR2HomeAPreviewFixture(t, map[string]string{"": ""})
			f.confirmer.answers = []bool{test.answer}
			f.chooser.steps = []covR2HomeAStep{
				{pick: covR2HomeALeaseID},
				{pick: "stop"},
				{err: selector.ErrCanceled},
			}
			err := actionHomePreviewList(f.command())
			if !errors.Is(err, selector.ErrCanceled) {
				t.Fatalf("err = %v, want selector.ErrCanceled (menu exit)", err)
			}
			if !slices.Equal(f.confirmer.titles, []string{"Stop this preview?"}) {
				t.Errorf("confirm titles = %v, want exactly the stop confirmation", f.confirmer.titles)
			}
			if !slices.Equal(f.confirmer.descs, []string{covR2HomeALeaseEndpoint}) {
				t.Errorf("confirm descriptions = %v, want the lease endpoint", f.confirmer.descs)
			}
			if got := f.rec.executions(); !covR2HomeAExecsEqual(got, test.wantExecs) {
				t.Errorf("executions = %v, want %v", got, test.wantExecs)
			}
			if got := f.rec.shownResults(); !slices.Equal(got, test.wantShown) {
				t.Errorf("shown = %+v, want %+v", got, test.wantShown)
			}
			if got := f.rec.requestedCursors(); !slices.Equal(got, []string{"", ""}) {
				t.Errorf("requested cursors = %q, want two first-page loads", got)
			}
			wantTitles := []string{"Running previews", "Preview " + covR2HomeALeaseEndpoint, "Running previews"}
			if !slices.Equal(f.chooser.titles, wantTitles) {
				t.Errorf("choose titles = %v, want %v", f.chooser.titles, wantTitles)
			}
			if len(f.chooser.offers) != 3 {
				t.Fatalf("choose calls = %d, want 3", len(f.chooser.offers))
			}
			covR2HomeAAssertIDs(t, "lease list", f.chooser.offers[0], []string{covR2HomeALeaseID, "refresh", "filter"})
			covR2HomeAAssertIDs(t, "lease actions", f.chooser.offers[1], []string{"status", "stop"})
			if f.confirmer.pos != 1 {
				t.Errorf("confirmations consumed = %d, want 1", f.confirmer.pos)
			}
		})
	}
}
