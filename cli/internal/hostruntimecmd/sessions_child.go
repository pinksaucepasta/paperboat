//go:build linux || darwin || windows

package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// SessionsRunningExitCode is the exit status of a `pb daemon __sessions` whose version's owner already runs.
const SessionsRunningExitCode = 3

// RunSessionsChild is pb daemon __sessions: the session owner of this build for the login user (contract C13). It is
// started detached (by paperboatd at every start, and by the host child when its own version's owner is missing), so
// it survives restarts of both and updates. A second copy for the same version returns
// sessionowner.ErrSessionsRunning (exit 3) on the per-version lock.
func RunSessionsChild(ctx context.Context) (resultErr error) {
	UserUmask()
	d, err := sessionsDescriptor()
	if err != nil {
		return err
	}
	release, err := sessionowner.LockSessions(d.Generation)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, release()) }()
	if err := sessionowner.CollectEndedSessions(); err != nil {
		return fmt.Errorf("removing ended sessions owners failed: %w", err)
	}
	if err := os.MkdirAll(d.RuntimeRoot, 0o700); err != nil {
		return err
	}
	if err := prepareSessionsEndpoint(d); err != nil {
		return err
	}
	if err := sessionowner.PublishSessions(d); err != nil {
		return fmt.Errorf("publishing the sessions descriptor failed: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, sessionowner.UnpublishSessions(d.Generation)) }()
	return runIndependentSessions(ctx, d, sessionowner.SessionsCatalogRoot(), func() error { return nil }, func() error { return nil }, 0)
}

// StopSessionsChildren is pb daemon __sessions --stop: it ends every session owner of the login user (uninstall,
// set-user, reset). It runs as the login user, so it can only signal that account's own processes.
func StopSessionsChildren(ctx context.Context) error {
	pids, err := sessionowner.RunningSessionsPIDs()
	if err != nil {
		return err
	}
	var errs []error
	for _, pid := range pids {
		errs = append(errs, stopSessionsProcess(ctx, pid))
	}
	return errors.Join(errs...)
}

func sessionsDescriptor() (sessionowner.Descriptor, error) {
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.EvalSymlinks(executable)
	}
	if err != nil {
		return sessionowner.Descriptor{}, err
	}
	source, err := installsource.Inspect(executable, buildinfo.Version, buildinfo.Distribution)
	if err != nil {
		return sessionowner.Descriptor{}, fmt.Errorf("reading the pb executable's identity failed: %w", err)
	}
	generation, err := sessionowner.VersionGeneration(source.SHA256)
	if err != nil {
		return sessionowner.Descriptor{}, err
	}
	account, err := currentSessionsAccount()
	if err != nil {
		return sessionowner.Descriptor{}, err
	}
	return sessionowner.Descriptor{
		Schema: sessionowner.Schema, Generation: generation, Instance: sessionowner.SessionsInstance,
		Source: source, Executable: filepath.Clean(executable), RuntimeRoot: statedir.RuntimeDir(),
		Endpoint: sessionowner.SessionsEndpoint(generation), UID: account.uid, GID: account.gid, OwnerSID: account.sid,
		Workspace: account.home, Shell: account.shell,
	}, nil
}

type sessionsAccount struct {
	uid, gid         int
	sid, home, shell string
}
