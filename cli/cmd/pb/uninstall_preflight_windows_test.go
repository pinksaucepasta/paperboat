package main

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
)

// golden G-26 windows 12-17: an elevated pb uninstall in a Task Scheduler job stopped the services and removed the
// installation, then the cleanup helper's launch was denied (no breakaway from the job): the user state stayed and no
// pb was left to retry. A launch that would be refused now stops the uninstall before the service is asked anything.
func TestUninstallRefusesBeforeAnyChangeWhenTheHelperCouldNotStart(t *testing.T) {
	previousPreflight, previousAdmin := platformUninstallPreflight, adminDo
	t.Cleanup(func() { platformUninstallPreflight, adminDo = previousPreflight, previousAdmin })
	platformUninstallPreflight = func() error { return elevation.ErrElevationRestrictedJob }
	asked := false
	adminDo = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		asked = true
		return adminapi.Response{}, errors.New("the service must not be asked")
	}
	command := uninstallCommand()
	command.SetArgs([]string{"--yes", "--json"})
	command.SetContext(context.Background())
	if err := command.Execute(); !errors.Is(err, elevation.ErrElevationRestrictedJob) {
		t.Fatalf("uninstall in a job without breakaway: %v", err)
	}
	if asked {
		t.Fatal("the uninstall asked the service to stop before it knew the cleanup helper could start")
	}
}
