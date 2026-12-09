//go:build linux || darwin || windows

package hostruntimecmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// RunSessionsChild is pb daemon __sessions: the one process that holds every terminal of the login user. paperboatd
// starts it detached (own session; Windows: outside the service job) so it survives a restart of paperboatd, of the
// host child and an update; the host child reattaches to it by its fixed name (sessionowner.SessionsGeneration).
func RunSessionsChild(ctx context.Context) error {
	d, err := sessionsDescriptor()
	if err != nil {
		return err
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
	return runIndependentSessions(ctx, d, sessionowner.SessionsCatalogRoot(), func() error { return nil }, func() error { return nil }, 0)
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
	account, err := currentSessionsAccount()
	if err != nil {
		return sessionowner.Descriptor{}, err
	}
	return sessionowner.Descriptor{
		Schema: sessionowner.Schema, Generation: sessionowner.SessionsGeneration, Instance: sessionowner.SessionsInstance,
		Source: source, Executable: filepath.Clean(executable), RuntimeRoot: statedir.RuntimeDir(),
		Endpoint: sessionsEndpoint(), UID: account.uid, GID: account.gid, OwnerSID: account.sid,
		Workspace: account.home, Shell: account.shell,
	}, nil
}

type sessionsAccount struct {
	uid, gid         int
	sid, home, shell string
}
