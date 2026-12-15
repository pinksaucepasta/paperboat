package main

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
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
	if err := appOffline("Pixel 9"); err.Error() != "Pixel 9 is offline; open Paperboat on it, then send again" {
		t.Fatalf("offline message = %q", err)
	}
}
