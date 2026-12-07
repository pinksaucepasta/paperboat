//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"io"
)

func runSessionOwner(ctx context.Context, args []string, _ io.Writer, stderr io.Writer) error {
	generation, _, err := sessionOwnerInvocation(args, stderr)
	if err != nil {
		return err
	}
	catalog := hostinstall.WindowsSessionOwnerCatalogRoot()
	d, err := readSessionOwnerDescriptor(catalog, generation)
	if err != nil {
		return err
	}
	sid, err := currentWindowsSID()
	if err != nil {
		return err
	}
	if sid == d.OwnerSID {
		// The SCM parent owns the enrolled user's job; IPC readiness is checked
		// by the catalog before hostd can use this generation.
		return runIndependentSessions(ctx, d, catalog, func() error { return nil }, func() error { return nil }, 0)
	}
	if sid != "S-1-5-18" {
		return sessionowner.ErrInvalid
	}
	// The native declaration is SYSTEM/Admin-only. The privileged parent
	// verifies it and the installed owner before selecting the enrolled token;
	// the child proves its protected descriptor, actual executable digest,
	// account and store lock.
	entry, err := sessionOwnerServiceEntry(d, catalog)
	if err != nil {
		return err
	}
	if _, err := service.VerifyOwnedWindowsSessionOwnerExecutable(generation, d.Executable); err != nil {
		return err
	}
	return service.RunWindowsService(entry)
}

var verifySessionOwnerAccount = hostinstall.VerifyWindowsInstalledOwner

// sessionOwnerServiceEntry is what the SYSTEM parent runs for a descriptor. It refuses a descriptor that would
// start sessions under any account but the installed owner.
func sessionOwnerServiceEntry(d sessionowner.Descriptor, catalog string) (service.ServiceEntryConfig, error) {
	if d.Instance != hostinstall.WindowsSessionOwnerInstance {
		return service.ServiceEntryConfig{}, sessionowner.ErrInvalid
	}
	if err := verifySessionOwnerAccount(d.OwnerSID); err != nil {
		return service.ServiceEntryConfig{}, errors.Join(sessionowner.ErrInvalid, err)
	}
	name, err := service.WindowsSessionOwnerName(d.Generation)
	if err != nil {
		return service.ServiceEntryConfig{}, err
	}
	return service.ServiceEntryConfig{
		Name: name, Executable: d.Executable, EnrolledSID: d.OwnerSID,
		LogPath:     hostinstall.WindowsSessionOwnerLogPath(),
		Arguments:   []string{"daemon", "__runtime-session-owner", "--generation", d.Generation},
		Environment: map[string]string{"PAPERBOAT_SESSION_OWNER_CATALOG": catalog, "PAPERBOAT_RUNTIME_STATE_ROOT": d.RuntimeRoot, "PAPERBOAT_WORKSPACE_ROOT": d.Workspace, "PAPERBOAT_SHELL": d.Shell},
	}, nil
}
