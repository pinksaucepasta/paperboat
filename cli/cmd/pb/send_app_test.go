package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
)

func TestResolveAppByIDOrUniqueLabel(t *testing.T) {
	apps := []api.App{{ID: "cli_1", Label: "Pixel 9"}, {ID: "cli_2", Label: "Work app"}, {ID: "cli_3", Label: "work app"}}
	if app, err := resolveAppIn(apps, "pixel 9"); err != nil || app.ID != "cli_1" {
		t.Fatalf("label = %+v, %v", app, err)
	}
	if app, err := resolveAppIn(apps, "cli_3"); err != nil || app.ID != "cli_3" {
		t.Fatalf("id = %+v, %v", app, err)
	}
	if _, err := resolveAppIn(apps, "Work App"); err == nil || errors.Is(err, errAppNotFound) {
		t.Fatalf("two apps with one label must ask for an id, got %v", err)
	}
	if _, err := resolveAppIn(apps, "homelab"); !errors.Is(err, errAppNotFound) {
		t.Fatalf("unknown name = %v, want errAppNotFound", err)
	}
}

type fakeReceipts struct {
	delivered map[string]bool
	canceled  []string
}

func (f *fakeReceipts) WaitReceipt(ctx context.Context, id string) (filetransfer.Manifest, error) {
	if f.delivered[id] {
		return filetransfer.Manifest{TransferID: id, State: "delivered"}, nil
	}
	<-ctx.Done()
	return filetransfer.Manifest{}, ctx.Err()
}

func (f *fakeReceipts) Cancel(_ context.Context, id string) error {
	f.canceled = append(f.canceled, id)
	return nil
}

func TestAwaitAppReceiptsLeavesUncollectedFilesHeld(t *testing.T) {
	const wait = 20 * time.Millisecond
	files := func() []filetransfer.Manifest { return []filetransfer.Manifest{{TransferID: "a"}, {TransferID: "b"}} }

	closed := &fakeReceipts{delivered: map[string]bool{"a": true}}
	if held, err := awaitAppReceipts(t.Context(), closed, wait, files()); err != nil || !held || len(closed.canceled) != 0 {
		t.Fatalf("an app closed midway: held=%v err=%v canceled=%v", held, err, closed.canceled)
	}
	all := &fakeReceipts{delivered: map[string]bool{"a": true, "b": true}}
	transfers := files()
	if held, err := awaitAppReceipts(t.Context(), all, wait, transfers); err != nil || held || transfers[1].State != "delivered" {
		t.Fatalf("a full collection: held=%v err=%v %+v", held, err, transfers)
	}
	interrupted, stop := context.WithCancel(t.Context())
	stop()
	user := &fakeReceipts{delivered: map[string]bool{"a": true}}
	if held, err := awaitAppReceipts(interrupted, user, wait, files()); err == nil || held || len(user.canceled) != 1 || user.canceled[0] != "b" {
		t.Fatalf("an interrupted send: held=%v err=%v canceled=%v", held, err, user.canceled)
	}
}
