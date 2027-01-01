//go:build linux || darwin || windows

package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workloadbridge"
)

// SessionsRunningExitCode is the exit status of a `pb daemon __sessions` whose version's owner already runs.
const SessionsRunningExitCode = 3

// RunSessionsChild is pb daemon __sessions: the session owner of this build for the login user. It is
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
	retireOtherSessions(ctx, d.Generation, os.Stderr)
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

// ownerRetireTimeout bounds one old owner's retirement exchange; one that does not answer keeps running and is
// tried at the next sessions child start.
const ownerRetireTimeout = 5 * time.Second

// retireOtherSessions asks every other version's owner to retire (workloadbridge's owner/retire): one with no live
// terminal or command is fenced and its process ends, and its descriptor goes. A busy one (session.ErrUpdateBusy)
// keeps its terminals and stays published, so the host child reattaches to them; it is asked again at the next
// start. A failure is reported and never stops this owner from serving.
func retireOtherSessions(ctx context.Context, self string, stderr io.Writer) {
	others, err := sessionowner.OtherSessions(self)
	if err != nil {
		fmt.Fprintln(stderr, "sessions: listing the other owners failed:", err)
		return
	}
	for _, generation := range others {
		if err := retireSession(ctx, generation); err != nil {
			fmt.Fprintf(stderr, "sessions: retiring the owner %s failed: %v\n", generation, err)
		}
	}
}

func retireSession(ctx context.Context, generation string) error {
	d, err := sessionowner.Read(sessionowner.SessionsDescriptorPath(generation))
	if err != nil {
		return err
	}
	token, err := sessionowner.ReadCapability(d)
	if err != nil {
		return err
	}
	client, err := workloadbridge.NewClient(d.Endpoint, token, generation, 1, d.OwnerSID)
	if err != nil {
		return err
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(ctx, ownerRetireTimeout)
	defer cancel()
	if err := client.Retire(ctx); errors.Is(err, session.ErrUpdateBusy) {
		return nil
	} else if err != nil {
		return err
	}
	return sessionowner.UnpublishSessions(generation)
}

// StopSessionsChildren is pb daemon __sessions --stop: it ends every session owner of the login user (uninstall,
// set-user, reset). It runs as the login user, so it can only signal that account's own processes. The pid files name the
// owners; a scan then ends those whose files are gone (a wiped user/ folder).
func StopSessionsChildren(ctx context.Context) error {
	pids, err := sessionowner.RunningSessionsPIDs()
	errs := []error{err}
	for _, pid := range pids {
		if err := stopSessionsProcess(ctx, pid); err != nil {
			errs = append(errs, fmt.Errorf("ending the terminals process %d failed: %w", pid, err))
		}
	}
	executable, err := os.Executable()
	if err == nil {
		err = stopUnlistedSessions(ctx, executable)
	}
	return errors.Join(append(errs, err)...)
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
