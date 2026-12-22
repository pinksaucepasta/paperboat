package main

import (
	"context"
	"os"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
	"golang.org/x/term"
)

// hostDependencies are the machine-level edges many commands share: where this computer's daemon listens, what it
// says, whether a person is at the keyboard, and the platform. Tests replace them to use a private daemon endpoint.
type hostDependencies struct {
	daemonPaths  func() (localapi.Paths, error)
	readSnapshot func(context.Context) (localapi.Snapshot, error) // the daemon's snapshot, read-only
	warmSnapshot func(context.Context) (localapi.Snapshot, error) // the same with a short deadline, for selection
	openBrowser  func(string) error
	isTerminal   func() bool // standard input is a terminal
	euid         func() int
	goos         string
	localProxy   func(context.Context) (browser, socks5 string) // the system proxy setting and the local proxy's address
	// terminalDetails is what the machines say about sessions, read through the daemon.
	terminalDetails func(context.Context, *api.Client, []string) map[string]terminaldetails.Session
	// fileLists is the files of sealed requests, opened by this person's machines the same way.
	fileLists func(context.Context, *api.Client, []string) map[string][]storedfiles.File
}

func defaultHostDependencies() hostDependencies {
	return hostDependencies{
		daemonPaths:     localdaemon.CurrentUserPaths,
		readSnapshot:    readSnapshotWithLookupTimeout,
		warmSnapshot:    readWarmSnapshot,
		openBrowser:     platformOpenBrowser,
		isTerminal:      func() bool { return term.IsTerminal(int(os.Stdin.Fd())) },
		euid:            os.Geteuid,
		goos:            runtime.GOOS,
		localProxy:      readLocalProxy,
		terminalDetails: readTerminalDetails,
		fileLists:       readFileLists,
	}
}

// openBrowserInteractive opens target for a person at a terminal. --json or a run without a terminal on standard
// input (a script, an agent, CI) opens nothing: the caller has printed the link, which is the whole result.
func openBrowserInteractive(ctx context.Context, jsonOutput bool, target string) error {
	deps := hostDependenciesOf(ctx)
	if jsonOutput || !deps.isTerminal() {
		return nil
	}
	return deps.openBrowser(target)
}

func hostDependenciesOf(ctx context.Context) hostDependencies {
	return dependenciesIn(ctx, defaultHostDependencies)
}

func readSnapshotWithLookupTimeout(ctx context.Context) (localapi.Snapshot, error) {
	return readSnapshotFromDaemon(ctx, daemonSnapshotLookupTimeout)
}

func readWarmSnapshot(ctx context.Context) (localapi.Snapshot, error) {
	return readSnapshotFromDaemon(ctx, 300*time.Millisecond)
}

func readSnapshotFromDaemon(ctx context.Context, timeout time.Duration) (localapi.Snapshot, error) {
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return localapi.Snapshot{}, err
	}
	client, err := localapi.NewClient(paths.SocketPath, timeout)
	if err != nil {
		return localapi.Snapshot{}, err
	}
	// The client's timeout bounds only the dial: a daemon that accepts and never answers (stopped, or stalled while
	// a revoked machine turns signed out, F2-05) held exec forever on this peek. The whole request is bounded too.
	requestCtx, cancel := context.WithTimeout(ctx, max(timeout, daemonSnapshotLookupTimeout))
	defer cancel()
	return client.Snapshot(requestCtx)
}
