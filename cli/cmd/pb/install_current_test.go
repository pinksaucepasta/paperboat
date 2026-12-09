package main

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// B4 (L6 e2e plan): on Linux and macOS "already current" is paperboatd's own status plus the installed bytes.
func TestServiceRunsBuild(t *testing.T) {
	source := installsource.Source{Version: "2026.12.9", SHA256: "ab"}
	status := func(s adminapi.Status, err error) func(context.Context) (adminapi.Status, error) {
		return func(context.Context) (adminapi.Status, error) { return s, err }
	}
	yes := func(installsource.Source) bool { return true }
	no := func(installsource.Source) bool { return false }
	ctx := context.Background()
	if !serviceRunsBuild(ctx, source, status(adminapi.Status{Version: "2026.12.9", Online: true, HostReady: true}, nil), yes) {
		t.Fatal("the running, ready build is not current")
	}
	if !serviceRunsBuild(ctx, source, status(adminapi.Status{Version: "2026.12.9"}, nil), yes) {
		t.Fatal("the same build on a switched-off machine is not current")
	}
	for name, current := range map[string]bool{
		"other version":   serviceRunsBuild(ctx, source, status(adminapi.Status{Version: "1", Online: true, HostReady: true}, nil), yes),
		"host not ready":  serviceRunsBuild(ctx, source, status(adminapi.Status{Version: "2026.12.9", Online: true}, nil), yes),
		"other bytes":     serviceRunsBuild(ctx, source, status(adminapi.Status{Version: "2026.12.9", Online: true, HostReady: true}, nil), no),
		"service down":    serviceRunsBuild(ctx, source, status(adminapi.Status{}, errors.New("no socket")), yes),
		"no source bytes": serviceRunsBuild(ctx, installsource.Source{Version: "2026.12.9"}, status(adminapi.Status{Version: "2026.12.9"}, nil), yes),
	} {
		if current {
			t.Errorf("%s counted as current", name)
		}
	}
}
