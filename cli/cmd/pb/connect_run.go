package main

import (
	"cmp"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/cliout"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"

	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	filetransfer "github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/paste"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/statusbar"
	"github.com/pinksaucepasta/paperboat/cli/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func addConnectFlags(command *cobra.Command) {
	command.Flags().String("name", "", "name for the fresh terminal session")
	command.Flags().String("session", "", "attach an existing terminal session by name or ID")
	command.Flags().Bool("debug", false, "show the pb versions used by this terminal session")
	addRecordFlag(command)
	addStatusBarFlags(command)
}

func addStatusBarFlags(command *cobra.Command) {
	command.Flags().String("status-bar", "", "status bar for this attach: auto or off")
	command.Flags().String("status-bar-fullscreen", "", "status bar in full-screen applications: hide or show")
	command.Flags().String("status-bar-theme", "", "status bar theme: terminal, dark, or light")
}

func validateConnectInvocation(command *cobra.Command) error {
	name, _ := command.Flags().GetString("name")
	ref, _ := command.Flags().GetString("session")
	if strings.TrimSpace(name) != "" && strings.TrimSpace(ref) != "" {
		return localArgumentError("--name and --session cannot be used together")
	}
	for name, allowed := range map[string][]string{
		"status-bar":            {"auto", "off"},
		"status-bar-fullscreen": {"hide", "show"},
		"status-bar-theme":      {"terminal", "dark", "light"},
	} {
		value, _ := command.Flags().GetString(name)
		if value != "" && !containsString(allowed, strings.ToLower(strings.TrimSpace(value))) {
			return localArgumentError(fmt.Sprintf("--%s must be one of %s", name, strings.Join(allowed, ", ")))
		}
	}
	server, _ := command.Flags().GetString("server")
	if strings.TrimSpace(server) != "" {
		if _, err := config.NormalizeServerURL(server); err != nil {
			return invocationError(err)
		}
	}
	return nil
}

func actionConnect(cobraCommand *cobra.Command, c *command.Context) error {
	return actionConnectTarget(cobraCommand, c, "")
}

func localTerminalTarget() (string, string, error) {
	machineID, err := configuredMachineID()
	if err != nil {
		return "", "", err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", "", fmt.Errorf("read current directory: %w", err)
	}
	return machineID, cwd, nil
}

func actionConnectTarget(cobraCommand *cobra.Command, c *command.Context, requested string) error {
	return actionConnectTargetInDirectory(cobraCommand, c, requested, "")
}

func actionConnectTargetInDirectory(cobraCommand *cobra.Command, c *command.Context, requested, cwd string) error {
	machineRef := strings.TrimSpace(requested)
	if machineRef == "" {
		machineRef = c.Args().First()
	}
	if machineRef == "" && strings.TrimSpace(c.String("server")) != "" {
		cfg, err := config.Load(c.String("config"))
		if err != nil {
			return err
		}
		server, err := config.NormalizeServerURL(c.String("server"))
		if err != nil {
			return err
		}
		cfg.SetServer(server)
		if err := cfg.Save(); err != nil {
			return err
		}
		fmt.Fprintln(c.Writer, cfg.Path())
		return nil
	}
	if c.Args().Len() > 2 {
		return localArgumentError("expected a machine and optional `new`")
	}
	if c.Args().Len() == 2 && c.Args().Get(1) != "new" {
		return localArgumentError("second argument must be `new`")
	}
	if c.Args().Len() == 2 && strings.TrimSpace(c.String("session")) != "" {
		return localArgumentError("`new` and --session cannot be used together")
	}
	if strings.TrimSpace(c.String("name")) != "" && strings.TrimSpace(c.String("session")) != "" {
		return localArgumentError("--name and --session cannot be used together")
	}

	ctx, cancelConnection := context.WithCancel(c.Context)
	defer cancelConnection()
	ownedCommand := *c
	ownedCommand.Context = ctx
	c = &ownedCommand
	// Keys typed while the connection is made are held raw, so Enter stays CR; session.Run delivers them once the shell
	// attaches.
	releaseInput := selector.HoldInput()
	defer func() { releaseInput() }()
	d, err := buildDeps(c)
	if err != nil {
		return err
	}
	if strings.TrimSpace(d.cfg.ServerURL) == "" {
		return commandRejection{reason: commandRejectMissingServer}
	}
	// A new terminal does not wait out the request timeouts of a control plane that is down (a blackholed API holds each
	// of the token refresh, the grant and the ENV lookup for 30 s): the daemon's health says so, or a health request
	// gets no answer within a few seconds. The health request runs beside the descriptor request, not before it.
	probe := startControlPlaneProbe(c.Context, d.cfg.ServerURL)
	var cred config.Credential
	if !probe.Down() {
		cred, err = probe.credential(d.auth)
		if err != nil && !api.Unreachable(err) { // an expired token that cannot be refreshed offline still opens a new session offline
			return err
		}
	}
	backend, err := newWorkspaceAPIClientWith(c, d.cfg.ServerURL, d.auth, cred)
	if err != nil {
		return err
	}
	if machineRef == "" {
		machineRef, err = defaultWorkspaceEnvironment(c.Context, c, backend, d.cfg)
		if err != nil {
			return err
		}
	}
	sourceMachineID, err := configuredMachineID()
	if err != nil {
		return err
	}
	backend.SetSourceMachineID(sourceMachineID)
	statusConfig := d.cfg.StatusBar
	if value := strings.TrimSpace(c.String("status-bar")); value != "" {
		statusConfig.Mode = strings.ToLower(value)
	}
	if value := strings.TrimSpace(c.String("status-bar-fullscreen")); value != "" {
		statusConfig.Fullscreen = strings.ToLower(value)
	}
	if value := strings.TrimSpace(c.String("status-bar-theme")); value != "" {
		statusConfig.Theme = strings.ToLower(value)
	}
	defer session.PrepareConsoleOutput()() // before the status bar writes its first escape sequence
	bar := statusbar.New(statusbar.Options{
		Mode:          statusConfig.Mode,
		Fullscreen:    statusConfig.Fullscreen,
		Theme:         statusConfig.Theme,
		TerminalTitle: statusConfig.TerminalTitle,
		Colors: statusbar.Colors{
			Foreground: statusConfig.Colors.Foreground,
			Background: statusConfig.Colors.Background,
			Accent:     statusConfig.Colors.Accent,
			Warning:    statusConfig.Colors.Warning,
			Error:      statusConfig.Colors.Error,
		},
		NoticeDuration: time.Duration(d.cfg.StatusBar.NoticeSeconds) * time.Second,
		Layout: statusbar.Layout{
			Left:   d.cfg.StatusBar.Left,
			Center: d.cfg.StatusBar.Center,
			Right:  d.cfg.StatusBar.Right,
		},
	})
	if c.Bool("debug") {
		bar.SetDebugVersions(buildinfo.Version, "")
	}
	defer func() { _ = bar.Close() }()
	useStatusBar := bar.Enabled()
	recordTransferFailure := func(cause error) string {
		return reportTerminalAuxFailure(ctx, "delivery", "file_transfer_failed", cause)
	}
	observeTransferFailure := func(cause error) {
		reference := recordTransferFailure(cause)
		if reference == "" {
			return
		}
		if useStatusBar {
			bar.FailureFor("file_transfer", "File transfer unavailable · "+reference)
		} else {
			fmt.Fprintf(os.Stderr, "File transfer is unavailable. Check `pb inbox` and `pb doctor`, then reconnect. Support reference: %s.\n", reference)
		}
	}
	var info resolver.ConnectInfo
	var launchWarned sync.Once
	record := c.Bool("record")
	recordLaunchWarning := func(codes []string) {
		if slices.Contains(codes, resolver.TerminalRecordingFromHere) {
			const notice = "● REC · this terminal was already running: the recording starts here"
			if useStatusBar {
				bar.Notice(notice)
			} else {
				fmt.Fprint(os.Stderr, "\r\n["+notice+"]\r\n")
			}
		}
		if slices.Contains(codes, resolver.TerminalInputUnconfirmed) {
			notice := "Your last keys may not have reached " + info.Machine + "; check before retyping"
			if useStatusBar {
				bar.Notice(notice)
			} else {
				fmt.Fprint(os.Stderr, "\r\n["+notice+"]\r\n")
			}
		}
		line := launchWarningLine(codes)
		if line == "" {
			return
		}
		launchWarned.Do(func() {
			if useStatusBar && line == environmentHeldMessage {
				bar.Notice(line)
			} else if useStatusBar {
				bar.Notice("ENV not applied: delivery pending (pb env unlock)")
			} else {
				fmt.Fprintln(os.Stderr, line)
			}
		})
	}
	var closeTelemetry func()
	d.telemetry, closeTelemetry = connectTelemetry(d.cfg, os.Stderr)
	defer closeTelemetry()

	sessionName := c.String("name")
	sessionRef := c.String("session")
	// The first server call gets the dial loop's retry budget: on a lossy link its DNS lookup can time out once.
	target, resolvedMachine, err := resolveEnvironmentTargetWithMachine(c.Context, backend, machineRef)
	for attempt := 1; err != nil && attempt <= d.cfg.Connect.DialRetries && retryableInitialConnectError(err); attempt++ {
		select {
		case <-c.Context.Done():
			return errors.Join(c.Context.Err(), err)
		case <-time.After(initialRetryDelay(attempt, d.cfg.Connect.DialRetrySeconds)):
		}
		target, resolvedMachine, err = resolveEnvironmentTargetWithMachine(c.Context, backend, machineRef)
	}
	if err != nil {
		return err
	}
	var createSession *resolver.TerminalSessionCreate
	terminalSessionID := ""
	terminalSessionName := ""
	if resolver.IsOfflineTerminalSessionID(sessionRef) {
		// Opened without Paperboat (the id pb recordings start prints): its host holds it until adoptOfflineSession registers it.
		createSession = &resolver.TerminalSessionCreate{OfflineSessionID: sessionRef, Name: sessionRef, CWD: cwd}
		terminalSessionName = sessionRef
	} else if strings.TrimSpace(sessionRef) != "" {
		session, err := resolveTerminalSession(c.Context, backend, target, sessionRef)
		if err != nil {
			return friendlyCommandError(err)
		}
		terminalSessionID = session.ID
		terminalSessionName = session.Name
	} else if err := validateSessionNameOptional(sessionName); err != nil {
		return err
	} else {
		// Create the durable session and fetch its connection descriptor in
		// one round trip; the idempotency key binds descriptor retries.
		createSession = &resolver.TerminalSessionCreate{Name: sessionName, IdempotencyKey: newIdempotencyKey(), CWD: cwd, Record: record}
		terminalSessionName = sessionName
	}
	bar.SetIdentity(machineRef, terminalSessionName)
	newResolver := func() (*resolver.APIResolver, error) {
		client, err := newWorkspaceAPIClient(c, d.cfg.ServerURL, d.auth)
		if err != nil {
			return nil, err
		}
		client.SetSourceMachineID(sourceMachineID)
		apiResolver := resolver.NewAPIResolver(client, d.cfg)
		apiResolver.Telemetry = d.telemetry
		return apiResolver, nil
	}
	d.resolver, err = newResolver()
	if err != nil {
		return err
	}
	if apiResolver, ok := d.resolver.(*resolver.APIResolver); ok {
		apiResolver.Progress = func(status, reason string, retryAfter time.Duration) {
			if useStatusBar {
				bar.SetConnection("connecting")
				bar.Loading("Preparing connection")
				return
			}
			fmt.Fprintf(os.Stderr, "Connecting: %s (%s), retrying in %s\n", status, reason, retryAfter.Round(time.Second))
		}
	}
	remoteSize := func() (uint16, uint16) {
		if useStatusBar {
			if cols, rows := bar.RemoteSize(); cols > 0 && rows > 0 {
				return cols, rows
			}
		}
		return localTerminalSize()
	}

	var conn tunnel.Conn
	var lastTerminalSequence atomic.Int64
	inputOwner := "owner_" + uuid.NewString() // one pb connect across redials: the daemon keeps its unanswered input
	recordTerminalSequence := func(sequence int) {
		for {
			current := lastTerminalSequence.Load()
			if int64(sequence) <= current || lastTerminalSequence.CompareAndSwap(current, int64(sequence)) {
				return
			}
		}
	}
	recordReplayGap := func(requested, earliest, _ uint64) {
		missing := uint64(0)
		if earliest > requested {
			missing = earliest - requested
		}
		event := telemetry.Event{Name: "terminal.replay_gap", At: time.Now(), Outcome: "recovered", MachineID: info.MachineID, Count: int64(min(missing, math.MaxInt64))}
		if info.Terminal != nil {
			event.EnvironmentID = info.Terminal.EnvironmentID
		}
		if event.Validate() == nil {
			d.telemetry.Record(event)
		}
	}
	var transferLease *localapi.FileTransferLease
	prepareTransfer := func(ctx context.Context, info resolver.ConnectInfo) (prepared preparedTransfer) {
		if info.FileTransfer == nil || d.peerLocal == nil {
			return prepared
		}
		prepared.client, prepared.lease, prepared.err = nativeFileTransferClient(ctx, d.peerLocal, info, newIdempotencyKey())
		if prepared.err == nil && prepared.client != nil {
			prepared.err = prepared.client.VerifyPolicy(ctx, descriptorFileTransferPolicy(info.FileTransfer))
		}
		if prepared.err != nil && prepared.lease != nil {
			_ = recordTransferFailure(prepared.lease.Close())
			prepared.lease = nil
		}
		return prepared
	}
	var pendingTransfer chan preparedTransfer
	startTransfer := func(info resolver.ConnectInfo) chan preparedTransfer {
		if info.Terminal != nil {
			target := *info.Terminal // the dial writes to its own
			info.Terminal = &target
		}
		pending := make(chan preparedTransfer, 1)
		go func() { pending <- prepareTransfer(ctx, info) }()
		return pending
	}
	dropTransfer := func(pending chan preparedTransfer) {
		go func() {
			if prepared := <-pending; prepared.lease != nil {
				_ = recordTransferFailure(prepared.lease.Close())
			}
		}()
	}
	createdSessionID, createdMachineID := "", ""
	offlineSessionID := "" // an offline session is named only once its dial succeeds, so a retry mints another
	// open runs the dial loop; final is a failure to return as it is.
	open := func() (final bool, err error) {
		for attempt := 0; attempt <= d.cfg.Connect.DialRetries; attempt++ {
			resolveRequest := resolver.ConnectRequest{Machine: machineRef, Credential: cred, TerminalSessionID: terminalSessionID, CreateTerminalSession: createSession}
			if target.kind == environmentUserMachine && resolvedMachine.ID != "" && resolvedMachine.InstallationGeneration > 0 {
				resolveRequest.ResolvedMachine = &resolver.ResolvedMachine{ID: resolvedMachine.ID, Name: resolvedMachine.Alias, State: resolvedMachine.State, Generation: uint64(resolvedMachine.InstallationGeneration), EnvironmentID: resolvedMachine.EnvironmentID}
			}
			info, err = resolveWhileProbing(ctx, d.resolver, resolveRequest, probe)
			if err == nil {
				if createSession != nil && info.TerminalSession != nil {
					created := info.TerminalSession
					if terminalSessionID == "" {
						if info.Terminal != nil && info.Terminal.Auth.Offline { // the server never heard of an offline session
							offlineSessionID = created.ID
						} else {
							terminalSessionID = created.ID
							createdSessionID, createdMachineID = created.ID, info.MachineID
						}
					}
					if created.Name != "" && created.Name != terminalSessionName {
						terminalSessionName = created.Name
						bar.SetIdentity(machineRef, terminalSessionName)
					}
					if created.EvictedSession != nil {
						fmt.Fprintf(os.Stderr, "Session limit reached; removed least-recent session %q (%s).\n", created.EvictedSession.Name, created.EvictedSession.State)
					}
				}
				if info.Terminal != nil {
					info.Terminal.Debug = c.Bool("debug")
					info.Terminal.RestartIfNotRunning = true
					info.Terminal.Record = record
					info.Terminal.ReplayHistory = true
					info.Terminal.SequenceSink = recordTerminalSequence
					info.Terminal.ReplayGapSink = recordReplayGap
					info.Terminal.LaunchWarningSink = recordLaunchWarning
					info.Terminal.Env = forwardedTerminalEnv(config.TerminalEnv)
					info.Terminal.Cols, info.Terminal.Rows = remoteSize()
					info.Terminal.InputOwner = inputOwner
					info.Terminal.SessionName = terminalSessionName
				}
				// File transfer is prepared once the terminal is attached and never holds the prompt: its lease costs three
				// server round trips and its policy check dials the host, which would take the peer's handshake turn first.
				if conn, err = d.tunnel.Dial(ctx, info); err == nil {
					pendingTransfer = startTransfer(info)
				}
			}
			if err == nil {
				if offlineSessionID != "" {
					terminalSessionID = offlineSessionID
				}
				break
			}
			if errors.Is(err, api.ErrUnauthenticated) {
				return true, err
			}
			if execRecordingRefusal(err) != "" {
				return false, err
			}
			var retry bool
			retry, err = retryInitialConnect(attempt, d.cfg.Connect.DialRetries, err, func(err error) error {
				return explainMachineVersionSkew(ctx, backend, resolvedMachine, backend.Workspace(), err)
			})
			if !retry {
				break
			}
			if useStatusBar {
				bar.SetConnection("reconnecting")
				bar.Loading("Retrying connection")
			} else {
				fmt.Fprintf(os.Stderr, "Connection attempt %d failed; refreshing the descriptor\n", attempt+1)
			}
			select {
			case <-ctx.Done():
				return true, errors.Join(ctx.Err(), err)
			case <-time.After(initialRetryDelay(attempt+1, d.cfg.Connect.DialRetrySeconds)):
			}
		}
		return false, err
	}
	final, err := open()
	setupClient, setupWorkspace, lookupErr := connectRecordingWorkspace(ctx, backend, createdSessionID, firstNonEmpty(terminalSessionID, sessionRef), err)
	if lookupErr != nil {
		err = execCommandFailure{cause: lookupErr, code: 125}
	} else {
		err = openRecorded(cobraCommand, setupClient, info.MachineID, setupWorkspace, err, func() {
			// The refused session holds no shell; the server would start one in it, unrecorded, while the key is set up.
			if createdSessionID != "" {
				reportTerminalAuxFailure(ctx, "cleanup", "terminal_session_failed", removeAbandonedSession(backend, createdMachineID, createdSessionID))
				terminalSessionID, createdSessionID = "", ""
				createSession.IdempotencyKey = newIdempotencyKey()
			}
			releaseInput() // an environment password is typed, not held for the shell
			releaseInput = func() {}
		}, func() error {
			releaseInput()
			releaseInput = selector.HoldInput()
			final, err = open()
			return err
		})
	}
	if final {
		return err
	}
	if err != nil {
		if useStatusBar {
			bar.SetConnection("failed")
			bar.FailureFor("connection", "Connection failed")
		}
		if createdSessionID != "" {
			reportTerminalAuxFailure(ctx, "cleanup", "terminal_session_failed", closeAbandonedSession(backend, createdMachineID, createdSessionID))
		}
		if refused, ok := err.(execCommandFailure); ok {
			return refused
		}
		if refused := accessNotGiven(ctx, backend, resolvedMachine, "terminal", "open terminals", err); refused != nil {
			return refused
		}
		var skew *machineVersionSkewError
		if errors.As(err, &skew) {
			return err
		}
		name := resolvedMachine.Alias
		if name == "" {
			name = resolvedMachine.ID
		}
		if name == "" {
			name = machineRef
		}
		return withTargetMachine(fmt.Errorf("connect to %q: %w", machineRef, err), name)
	}
	if c.Bool("debug") {
		bar.SetDebugVersions(buildinfo.Version, tunnel.TerminalRuntimeVersion(conn))
	}
	defer func() {
		if transferLease != nil {
			_ = recordTransferFailure(transferLease.Close())
		}
	}()
	if info.Terminal != nil && info.Terminal.Auth.Offline && resolver.IsOfflineTerminalSessionID(terminalSessionID) {
		defer adoptOfflineSession(ctx, backend, info.MachineID, terminalSessionID, adoptFirstRetry)()
	}
	if err := rememberWorkspaceEnvironment(c, d.cfg, info.MachineID); err != nil {
		closeErr := conn.Close()
		return fmt.Errorf("remember connected machine: %w", errors.Join(err, closeErr))
	}
	if useStatusBar {
		bar.SetConnection("connected")
		bar.Notice("Connected")
		bar.ClearRemoteViewport()
	} else if term.IsTerminal(int(os.Stdout.Fd())) {
		_, _ = fmt.Fprint(os.Stdout, "\x1b[2J\x1b[H")
	}
	cols, rows := remoteSize()
	if err := initializeTerminalDisplay(conn, info.Terminal, rows, cols); err != nil {
		return fmt.Errorf("refresh terminal display: %w", errors.Join(err, conn.Close()))
	}
	if useStatusBar && d.peerLocal != nil && info.TargetKind == "machine" {
		pathDone := make(chan struct{})
		go func() { defer close(pathDone); watchMachineTransportPath(ctx, d.peerLocal, info.MachineID, bar) }()
		defer func() { cancelConnection(); <-pathDone }()
	}
	var inboxWorker terminalInboxWorker
	stopInbox := inboxWorker.stop
	startInbox := func(client *filetransfer.Client, sessionID string) {
		stopInbox()
		if client == nil || sessionID == "" {
			return
		}
		notify := func(message string) {
			if useStatusBar {
				bar.Notice(message)
				return
			}
			fmt.Fprintln(os.Stderr, message)
		}
		inboxPath, pathErr := configuredInboxPath()
		if pathErr != nil {
			if reference := reportTerminalAuxFailure(ctx, "delivery", "file_transfer_failed", pathErr); reference != "" {
				notify("File delivery is unavailable. Check `pb inbox` and `pb doctor`, then reconnect. Support reference: " + reference + ".")
			}
			return
		}
		machineID, machineErr := configuredMachineID()
		if machineErr != nil {
			if reference := reportTerminalAuxFailure(ctx, "delivery", "file_transfer_failed", machineErr); reference != "" {
				notify("File delivery is unavailable. Check `pb inbox` and `pb doctor`, then reconnect. Support reference: " + reference + ".")
			}
			return
		}
		own := savedAccount(d.cfg)
		inboxConfig := inbox.Config{Client: client, MachineID: machineID, SessionID: sessionID, Path: inboxPath, Notify: notify,
			Sender: func(sent filetransfer.Manifest) inbox.Sender {
				sender := inbox.Sender{Machine: info.Machine}
				if own.ID != "" && sent.InitiatingUserID == own.ID {
					sender.Name = cmp.Or(own.DisplayName, own.Email)
				}
				return sender
			}}
		receiver, inboxErr := inbox.New(inboxConfig)
		if inboxErr != nil {
			if reference := reportTerminalAuxFailure(ctx, "delivery", "file_transfer_failed", inboxErr); reference != "" {
				notify("File delivery is unavailable. Check `pb inbox` and `pb doctor`, then reconnect. Support reference: " + reference + ".")
			}
			return
		}
		// The receiver retries by itself and ends only when it is replaced or the terminal ends.
		inboxWorker.start(ctx, receiver.Run, func(err error) { _ = recordTransferFailure(err) })
	}
	defer stopInbox()
	var transferRefresh terminalInboxWorker
	defer func() { cancelConnection(); transferRefresh.stop() }()
	pastePolicy := paste.NewPolicy(nil, info.Terminal.SessionID, fileTransferLimits(info.FileTransfer))
	// A file dropped while transfer is being set up waits for it instead of pasting its local path.
	firstSetup := pastePolicy.Pending(info.Terminal.SessionID, fileTransferLimits(info.FileTransfer))
	// attached is the latest attach's descriptor: a redial re-attaches under its access session with the daemon's resume
	// secret, before asking Paperboat for anything.
	var attached atomic.Pointer[resolver.ConnectInfo]
	attached.Store(&info)
	prepareTarget := func(target *resolver.TerminalTarget) {
		target.Debug = c.Bool("debug")
		target.RestartIfNotRunning = false
		target.ReplayHistory = false
		target.AfterSequence = int(lastTerminalSequence.Load())
		target.SequenceSink = recordTerminalSequence
		target.ReplayGapSink = recordReplayGap
		target.LaunchWarningSink = recordLaunchWarning
		target.Env = forwardedTerminalEnv(config.TerminalEnv)
		target.Cols, target.Rows = remoteSize()
		target.InputOwner = inputOwner
		target.SessionName = terminalSessionName
	}
	// resolveFresh asks Paperboat for a grant to this terminal's machine, waiting for its route (seconds right after a
	// machine update).
	resolveFresh := func(reconnectCtx context.Context) (resolver.ConnectInfo, error) {
		freshCred, credErr := d.auth.Credential()
		if credErr != nil {
			return resolver.ConnectInfo{}, credErr
		}
		freshResolver, resolverErr := newResolver()
		if resolverErr != nil {
			return resolver.ConnectInfo{}, resolverErr
		}
		reconnectRequest := resolver.ConnectRequest{Machine: info.MachineID, Credential: freshCred, TerminalSessionID: terminalSessionID}
		if target.kind == environmentUserMachine && info.MachineGeneration > 0 {
			reconnectRequest.ResolvedMachine = &resolver.ResolvedMachine{ID: info.MachineID, Name: info.Machine, State: info.MachineState, Generation: info.MachineGeneration}
		}
		resolveEnd := diagnostics.ReconnectStep(reconnectCtx, "resolve")
		freshInfo, resolveErr := freshResolver.Resolve(reconnectCtx, reconnectRequest)
		resolveEnd(resolveErr)
		if resolveErr != nil {
			return resolver.ConnectInfo{}, sessionResolveError(reconnectCtx, backend, info.MachineID, terminalSessionID, resolveErr)
		}
		if freshInfo.Terminal != nil {
			prepareTarget(freshInfo.Terminal)
		}
		return freshInfo, nil
	}
	// refreshTransfers renews the file-transfer lease and inbox of an attached terminal, and tries again with a new
	// grant while the machine is not ready for it. It has its own cancellable owner and cannot hold the attachment back.
	// Without granted it asks for a grant first.
	refreshTransfers := func(granted *resolver.ConnectInfo, pending chan preparedTransfer, setup paste.Setup) func(context.Context) error {
		attempt := func(refreshCtx context.Context) error {
			current := granted
			granted = nil
			if current == nil {
				freshInfo, err := resolveFresh(refreshCtx)
				if err != nil {
					return err
				}
				current = &freshInfo
			}
			stopInbox()
			if transferLease != nil {
				_ = recordTransferFailure(transferLease.Close())
				transferLease = nil
			}
			var prepared preparedTransfer
			if pending == nil {
				prepared = prepareTransfer(refreshCtx, *current)
			} else {
				select {
				case prepared = <-pending:
					pending = nil
				case <-refreshCtx.Done():
					dropTransfer(pending)
					return refreshCtx.Err()
				}
			}
			if prepared.err == nil {
				prepared.err = refreshCtx.Err()
			}
			if prepared.err != nil || prepared.client == nil {
				if prepared.lease != nil {
					_ = recordTransferFailure(prepared.lease.Close())
				}
				return prepared.err
			}
			transferLease = prepared.lease
			setup.Ready(prepared.client, current.Terminal.SessionID, fileTransferLimits(current.FileTransfer))
			if useStatusBar {
				bar.RecoverFailureFor("file_transfer")
			}
			startInbox(prepared.client.Client, current.Terminal.SessionID)
			return nil
		}
		return func(refreshCtx context.Context) error {
			defer setup.Settle()
			err := retryTransferSetup(refreshCtx, attempt)
			if refreshCtx.Err() != nil { // replaced by a newer link, or the terminal ended
				_ = recordTransferFailure(err)
				return nil
			}
			return err
		}
	}
	transferRefresh.start(ctx, refreshTransfers(&info, pendingTransfer, firstSetup), observeTransferFailure)
	linked := func(freshConn tunnel.Conn) {
		// The old link may still deliver while this one attaches; replayed output it already showed is dropped.
		if link, ok := freshConn.(interface{ SkipDelivered(func() int) }); ok {
			link.SkipDelivered(func() int { return int(lastTerminalSequence.Load()) })
		}
		if c.Bool("debug") {
			bar.SetDebugVersions(buildinfo.Version, tunnel.TerminalRuntimeVersion(freshConn))
		}
	}
	// Every new link repeats the REC state; only a change is shown.
	var recordingShown atomic.Int32 // 0 unknown, 1 recorded, 2 not recorded
	showRecording := func(recording bool) {
		state := int32(2)
		if recording {
			state = 1
		}
		if previous := recordingShown.Swap(state); previous == state || previous == 0 && !recording {
			return
		}
		notice := "Recording stopped"
		if recording {
			notice = "● REC · your team records this session"
			if record {
				notice = "● REC · this terminal is recorded"
			}
		}
		if useStatusBar {
			bar.SetRecording(recording)
			bar.Notice(notice)
		} else {
			fmt.Fprint(os.Stderr, "\r\n["+notice+"]\r\n")
		}
	}
	conn = tunnel.NewObservedReconnectingConn(ctx, conn, tunnel.ReattachAttempts(d.cfg.Connect.DialRetries), time.Duration(d.cfg.Connect.DialRetrySeconds)*time.Second, func(reconnectCtx context.Context) (tunnel.Conn, error) {
		// A held attachment needs no new grant: the daemon re-attaches it with the host's resume secret, so a redial after a
		// clean close (a machine update) waits for no helper route and no network refresh. It keeps its access session;
		// the transfer lease is renewed behind the terminal. Any refusal falls back to a grant below.
		if previous := attached.Load(); previous != nil {
			if resumeInfo, ok := resumeConnectInfo(*previous, prepareTarget); ok {
				resumeEnd := diagnostics.ReconnectStep(reconnectCtx, "local_peer_resume")
				resumed, resumeErr := dialResume(reconnectCtx, func(dialCtx context.Context) (tunnel.Conn, error) {
					return d.tunnel.Dial(dialCtx, resumeInfo)
				})
				resumeEnd(resumeErr)
				if resumeErr == nil {
					linked(resumed)
					setup := pastePolicy.Pending(previous.Terminal.SessionID, fileTransferLimits(previous.FileTransfer))
					transferRefresh.start(ctx, refreshTransfers(nil, nil, setup), observeTransferFailure)
					return resumed, nil
				}
				if reconnectCtx.Err() != nil {
					return nil, resumeErr
				}
			}
		}
		freshInfo, resolveErr := resolveFresh(reconnectCtx)
		if resolveErr != nil {
			return nil, resolveErr
		}
		dialEnd := diagnostics.ReconnectStep(reconnectCtx, "local_peer_open")
		freshConn, dialErr := d.tunnel.Dial(reconnectCtx, freshInfo)
		dialEnd(dialErr)
		if dialErr != nil {
			if !tunnel.FallbackEligible(dialErr) {
				return nil, tunnel.StopReconnect(dialErr)
			}
			return nil, dialErr
		}
		linked(freshConn)
		attached.Store(&freshInfo)
		// Terminal output is ready now. Transfer authorization and inbox setup have their own cancellable owner and
		// cannot hold this attachment back.
		setup := pastePolicy.Pending(freshInfo.Terminal.SessionID, fileTransferLimits(freshInfo.FileTransfer))
		transferRefresh.start(ctx, refreshTransfers(&freshInfo, nil, setup), observeTransferFailure)
		return freshConn, nil
	}, d.telemetry, nil, tunnel.TelemetryContext{MachineID: info.MachineID, EnvironmentID: info.Terminal.EnvironmentID}, tunnel.WithReconnectingOutput(
		d.cfg.Connect.TerminalOutputQueueChunks,
		time.Duration(d.cfg.Connect.TerminalOutputBatchMilliseconds)*time.Millisecond,
	), tunnel.WithReconnectObserver(func(event tunnel.ReconnectEvent) {
		if event == tunnel.ReconnectRecording || event == tunnel.ReconnectNotRecording {
			showRecording(event == tunnel.ReconnectRecording)
			return
		}
		if event == tunnel.ReconnectRecovered {
			bar.ResetRemoteState()
			bar.SetConnection("connected") // first: a full-screen application gets its last row back
			cols, rows := remoteSize()
			_ = forceTerminalRedraw(conn, rows, cols)
		}
		var reason string
		if rc, ok := conn.(*tunnel.ReconnectingConn); ok && event == tunnel.ReconnectRecovered {
			reason = strings.Replace(rc.ReconnectReason(), "the machine", info.Machine, 1)
		}
		var notice string
		reconnecting := reconnectingNotice(info.Machine)
		switch event {
		case tunnel.ReconnectStalled, tunnel.ReconnectStarted:
			notice = reconnecting[0]
		case tunnel.ReconnectResumed:
			notice = "Reconnected"
		case tunnel.ReconnectRecovered:
			notice = "Reconnected after " + reason
		case tunnel.ReconnectFailed:
			notice = "Connection lost"
		}
		if !useStatusBar {
			if event != tunnel.ReconnectFailed {
				fmt.Fprint(os.Stderr, "\r\n["+notice+"]\r\n")
			}
			return
		}
		switch event {
		case tunnel.ReconnectStalled, tunnel.ReconnectStarted:
			bar.SetConnection("reconnecting")
			bar.LoadingPersistent(notice, reconnecting[1:]...)
		case tunnel.ReconnectResumed:
			resize := conn.Resize
			if bar.SetConnection("connected") { // the remote's size never changed: only a change makes it draw
				resize = func(rows, cols uint16) error { return forceTerminalRedraw(conn, rows, cols) }
			}
			cols, rows := remoteSize()
			_ = resize(rows, cols)
			bar.Notice(notice)
		case tunnel.ReconnectRecovered:
			bar.RecoverFailureFor("connection")
			bar.Notice(notice)
		case tunnel.ReconnectFailed:
			bar.SetConnection("failed")
			bar.FailureFor("connection", notice)
		}
	}))

	// Wrap remote input with the file-paste interceptor.
	remotePaste := &session.RemotePaste{}
	interceptor := paste.NewWithPolicy(conn, pastePolicy,
		paste.WithDirectInput(),
		paste.WithRemoteBracketedPaste(remotePaste.Enabled),
		paste.WithNotifier(statusNotifier(useStatusBar)),
		paste.WithFailureReporter(func(cause error) string {
			reference := reportTerminalAuxFailure(ctx, "delivery", "file_transfer_failed", cause)
			if useStatusBar && reference != "" {
				bar.FailureFor("upload", "File paste failed · "+reference)
			}
			return reference
		}),
		paste.WithLifecycle(func(event paste.LifecycleEvent) {
			if !useStatusBar {
				return
			}
			switch event {
			case paste.FileDetected:
				bar.LoadingPersistent("Preparing file")
			case paste.FileUploading:
				bar.LoadingPersistent("Uploading file")
			case paste.FileComplete:
				bar.RecoverFailureFor("upload")
				bar.Notice("File uploaded")
			case paste.FileFailed:
				bar.FailureFor("upload", "File upload failed; pasted original")
			}
		}),
		paste.WithWatchDirs(expandDirs(d.cfg.FilePaste.WatchDirs)),
		paste.WithTempFilePatterns(d.cfg.FilePaste.TempFilePatterns),
		paste.WithMaxQueuedBytes(d.cfg.FilePaste.MaxQueuedInputBytes),
		paste.WithPartialFlushDelay(time.Duration(d.cfg.Connect.InputPartialFlushMilliseconds)*time.Millisecond),
	)

	runOptions := []session.RunOption{
		session.WithOutputBufferBytes(d.cfg.Connect.TerminalOutputBufferBytes),
		session.WithBracketedPaste(remotePaste),
	}
	if useStatusBar {
		bar.SetViewportChanged(func(cols, rows uint16) {
			if cols > 0 && rows > 0 {
				_ = conn.Resize(rows, cols)
			}
		})
		runOptions = append(runOptions, session.WithOutput(bar), session.WithRemoteSize(remoteSize))
	}
	var code int
	if rc, ok := conn.(*tunnel.ReconnectingConn); ok {
		code, err = runEscapableSession(ctx, conn, func() { _ = rc.Close() }, func(detach func()) io.WriteCloser {
			return newEscapeInput(interceptor, func() { rc.Redial("asked") }, detach)
		}, runOptions...)
	} else {
		code, err = session.Run(ctx, conn, interceptor, runOptions...)
	}
	if err == nil {
		if useStatusBar {
			bar.ClearForExit()
		} else if term.IsTerminal(int(os.Stdout.Fd())) {
			_, _ = fmt.Fprint(os.Stdout, "\x1b[r\x1b[2J\x1b[H")
		}
	}
	if rc, ok := conn.(*tunnel.ReconnectingConn); ok && record {
		if err != nil {
			_ = bar.Close() // its last paint must not land on the line below
		}
		printRecorded(os.Stderr, rc.RecordingID())
	}
	if err != nil {
		return joinedTerminalEnd(err)
	}
	if code != 0 {
		return exitCodeError{code: code}
	}
	return nil
}

// watchMachineTransportPath keeps the session marker in sync with the observed
// machine path. A mixed machine snapshot cannot identify this session's path.
type machineTransportWatcher interface {
	Snapshot(context.Context) (localapi.Snapshot, error)
	Watch(context.Context, uint64) (<-chan localapi.Snapshot, <-chan error)
}

func watchMachineTransportPath(ctx context.Context, client machineTransportWatcher, machineID string, bar *statusbar.Bar) {
	if client == nil || bar == nil || machineID == "" {
		return
	}
	snapshot, err := client.Snapshot(ctx)
	if err != nil {
		reportTerminalAuxFailure(ctx, "local_gateway", "native_private_failed", err)
		return
	}
	applyMachineTransportPath(snapshot, machineID, bar)
	updates, watchErr := client.Watch(ctx, snapshot.Generation)
	defer func() {
		// Both channels close after the API's stream reader and body cleanup.
		// Consume its final error even when cancellation or update EOF wins
		// the select; neither event proves there was no independent I/O fault.
		for err := range watchErr {
			reportTerminalAuxFailure(ctx, "local_gateway", "native_private_failed", err)
		}
		for range updates {
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case snapshot, ok := <-updates:
			if !ok {
				return
			}
			applyMachineTransportPath(snapshot, machineID, bar)
		case err := <-watchErr:
			if reportTerminalAuxFailure(ctx, "local_gateway", "native_private_failed", err) != "" && ctx.Err() == nil {
				bar.SetTransport("")
				bar.FailureFor("transport_status", "Connection path status unavailable")
			}
			return
		}
	}
}

func applyMachineTransportPath(snapshot localapi.Snapshot, machineID string, bar *statusbar.Bar) {
	for _, machine := range snapshot.Machines {
		if machine.ID == machineID && (machine.SelectedPath == "direct" || machine.SelectedPath == "relay" || machine.SelectedPath == "wss") {
			bar.SetTransport(machine.SelectedPath)
			return
		}
	}
}

// initialRetryDelay is the wait before retry n (1 is the first) of an open: the first is quick, because most single failures
// (a lost DNS answer, a peer that just restarted) are over at once and a fixed wait was most of such an open.
func initialRetryDelay(retry, seconds int) time.Duration {
	if retry <= 1 {
		return min(200*time.Millisecond, time.Duration(seconds)*time.Second)
	}
	return time.Duration(seconds) * time.Second
}

// preparedTransfer is one attempt to make file transfer ready for a terminal.
type preparedTransfer struct {
	client *filetransfer.NativeClient
	lease  *localapi.FileTransferLease
	err    error
}

func initializeTerminalDisplay(conn tunnel.Conn, target *resolver.TerminalTarget, rows, cols uint16) error {
	// Shared attachments replay pre-join output and must not mutate the
	// owner's geometry merely to display it. Personal attachments join at the
	// live boundary, so an already-idle shell needs a fresh application redraw.
	if target == nil || target.Shared() {
		return nil
	}
	return forceTerminalRedraw(conn, rows, cols)
}

// reconnectingNotice is what a person sees while the link is away, the longest first: a narrow window drops the less
// important part first and the key last.
func reconnectingNotice(machine string) []string {
	const key = "Enter ~ r: now"
	return []string{
		"Reconnecting to " + machine + " · typing is kept · " + key,
		"Reconnecting to " + machine + " · " + key,
		"Reconnecting · " + key,
		key,
	}
}

func forceTerminalRedraw(conn tunnel.Conn, rows, cols uint16) error {
	probeRows, probeCols := rows, cols
	if probeRows > 1 {
		probeRows--
	} else if probeCols > 1 {
		probeCols--
	}
	var probeErr error
	if probeRows != rows || probeCols != cols {
		probeErr = conn.Resize(probeRows, probeCols)
	}
	// Restore the requested geometry even if delivery of the probe failed:
	// its remote effect can be ambiguous after a connection failure.
	return errors.Join(probeErr, conn.Resize(rows, cols))
}

func chooseIndex(ctx context.Context, title, subtitle string, count int, item func(int) selector.Item) (int, error) {
	items := make([]selector.Item, count)
	indexes := make(map[string]int, count)
	for index := range count {
		items[index] = item(index)
		if items[index].ID == "" {
			items[index].ID = strconv.Itoa(index)
		}
		indexes[items[index].ID] = index
	}
	selected, err := selector.Choose(selector.Options{Context: ctx, Title: title, Subtitle: subtitle, Items: items, Stdin: os.Stdin, Output: os.Stderr})
	return indexes[selected.ID], err
}

func statusNotifier(enabled bool) io.Writer {
	if enabled {
		return io.Discard
	}
	return os.Stderr
}

func connectTelemetry(cfg *config.Config, warnings io.Writer) (telemetry.Sink, func()) {
	if path := cfg.TelemetryPath(); path != "" {
		fileSink, err := telemetry.NewJSONFileSinkWithLimit(path, cfg.Diagnostics.MaxEventLogBytes)
		if err == nil {
			return fileSink, func() {
				if closeErr := fileSink.Close(); closeErr != nil {
					fault := errorreport.Current().ObserveFailure(context.Background(), "pb", "diagnostic", "diagnostic_storage", "diagnostic_storage_unavailable", closeErr)
					cliout.Warning(warnings, fmt.Sprintf("local event log could not be saved; check its storage permissions. Support reference: %s.", fault.SupportReference))
				}
			}
		}
		fault := errorreport.Current().ObserveFailure(context.Background(), "pb", "diagnostic", "diagnostic_storage", "diagnostic_storage_unavailable", err)
		cliout.Warning(warnings, fmt.Sprintf("local event log unavailable; check its storage permissions. Support reference: %s.", fault.SupportReference))
	}
	return telemetry.NopSink{}, func() {}
}

// retryInitialConnect is whether a failed first dial is tried again; the error it ends with is explained. An older
// machine's refusal looks like a short network failure, so only used-up retries tell them apart.
func retryInitialConnect(attempt, retries int, err error, explain func(error) error) (bool, error) {
	if attempt < retries && retryableInitialConnectError(err) {
		return true, err
	}
	return false, explain(err)
}

func retryableInitialConnectError(err error) bool {
	return retryableInitialConnectFailure(err)
}

func friendlyAPIError(err error) string {
	var apiErr *api.APIError
	if !errors.As(err, &apiErr) {
		return ""
	}
	switch apiErr.Code {
	case "team_subscription_required":
		return "An active team subscription is required. " + teamSubscriptionRecovery + " No resource was created."
	case "team_suspended", api.TeamSSORequiredCode, api.ConfirmEmailFirstCode, serverfeature.MissingCode:
		return apiErr.Error()
	case "machine_limit_reached", "tunnel_limit_reached", "browser_terminal_limit_reached", "raw_tunnels_limit_reached", "tunnel_names_limit_reached", "account_deletion_console_only", "transfer_too_large", maintenance.Code, "team_limit",
		"invalid_recipe", "invalid_recipe_reach", "unknown_vault", "unknown_repository", "vault_key_missing", "recipe_name_taken", "recipe_token_taken",
		"confirmation_required", "recipe_invalid", "recipe_expired", "recipe_replaced", "recipe_full", "recipe_machine_exists", "recipe_session_used", "vault_in_use", "vault_name_taken":
		// The authored message plus the vetted billing or console link from the response (apiErrorMessageFor).
		return apiErr.Message
	case "policy_version_conflict", "policy_changes_unconfirmed", "invalid_policy", "policy_refuses_change", "policy_edit_forbidden", "policy_read_forbidden", "policy_explain_forbidden", "api_token_name_taken", "invalid_api_token_scope", "api_token_invalid", "outside_token_scope", "outside_recipe_reach",
		api.TeamApprovalRequiredCode, "directory_managed", "invitation_domain_not_verified":
		return api.PublicMessage(apiErr.Code)
	case "machine_capability_unavailable": // one code for several refusals: pb's own sentence says which
		return apiErr.Message
	case "machine_team_limit": // the server's sentence has the number
		return sentence(cmp.Or(apiErr.ServerMessage, apiErr.Message))
	case "tunnel_domain_required": // the server's sentence says what is missing
		return sentence(cmp.Or(apiErr.ServerMessage, apiErr.Message)) + " To add a domain and see its records, run `pb domain add <domain>`, then `pb domain show <domain>`."
	case "edge_policy_transition_required":
		return "A public tunnel takes a list of emails or domains as it runs; to make it private or team-only, change its access first."
	case "credits_exhausted":
		return "credits are exhausted; top up credits in Paperboat, then retry"
	case "entitlement_lost", "payment_required":
		return "your Paperboat plan is inactive; restore billing access, then retry"
	case "tunnel_unavailable":
		return "the secure tunnel is not available yet; retry in a moment"
	case "machine_not_ready":
		return "the machine is not ready yet; retry in a moment"
	case api.PhoneRefused: // the server's sentence names the phone
		return cmp.Or(apiErr.ServerMessage, apiErr.Message)
	case "machine_unreachable": // a temporary tunnel create the server could not hand to the machine: its own words
		return apiErr.Message
	case "machine_offline":
		message := offlineMachineError(cmp.Or(apiErr.Machine, "the machine")).Error()
		if apiErr.Details["no_team_storage"] == true { // a teammate's machine
			message += "; or ask a team admin to connect storage (`pb team bucket set <team>`) so files wait for offline machines"
		}
		if apiErr.Details["hold_not_allowed"] == true {
			message += "; your team's policy does not allow this machine to hold files for it"
		}
		return message
	case "holder_unavailable", "receiver_key_missing", "machine_name_conflict": // the server's sentence says what the machine needs, or what has the name
		return cmp.Or(apiErr.ServerMessage, apiErr.Message)
	case "machine_revoked":
		return "this machine has been disconnected or revoked; reconnect it from Machines in the console"
	case "workspace_unavailable", "invalid_workspace":
		if apiErr.Workspace == "" {
			return api.PublicMessage(apiErr.Code)
		}
		return fmt.Sprintf("The workspace %q is unavailable: it does not exist or this account is not a member of it. Run `pb switch` to list available workspaces, or `pb switch personal` to return to Personal.", apiErr.Workspace)
	}
	return ""
}

func parseAuthExpiry(value string) time.Time {
	parsed, _ := time.Parse(time.RFC3339, value)
	return parsed
}

// terminalEnvKeyPattern mirrors the terminal RPC environment schema; an invalid
// key or oversized value would reject the whole attach, so filter locally.
var terminalEnvKeyPattern = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)

const maxTerminalEnvValueChars = 8_192

// forwardedTerminalEnv snapshots the configured local environment variables so
// the remote PTY spawns with the client terminal's capabilities.
func forwardedTerminalEnv(keys []string) map[string]string {
	env := make(map[string]string, len(keys))
	for _, key := range keys {
		if !terminalEnvKeyPattern.MatchString(key) {
			continue
		}
		value, ok := os.LookupEnv(key)
		if !ok || value == "" || len(value) > maxTerminalEnvValueChars {
			continue
		}
		env[key] = value
	}
	return env
}

// localTerminalSize returns the current terminal geometry, clamped to the
// terminal RPC schema bounds, or zeros when stdout is not a terminal.
func localTerminalSize() (cols, rows uint16) {
	w, h, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || w <= 0 || h <= 0 {
		return 0, 0
	}
	if w > 1000 {
		w = 1000
	}
	if h > 500 {
		h = 500
	}
	return uint16(w), uint16(h)
}

func expandDirs(dirs []string) []string {
	if len(dirs) == 0 {
		return nil
	}
	home, _ := os.UserHomeDir()
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if home != "" && len(d) >= 1 && d[0] == '~' {
			d = home + d[1:]
		}
		out = append(out, d)
	}
	return out
}

type terminalSessionCloser interface {
	CloseUserMachineTerminalSession(ctx context.Context, machineID, sessionID string) (api.TerminalSessionCloseResult, error)
}

type terminalSessionRemover interface {
	terminalSessionCloser
	DeleteUserMachineTerminalSession(ctx context.Context, machineID, sessionID string) error
}

// closeAbandonedSession closes the session this connect created when it never attached (for
// example the machine refused it at its terminal ceiling), so the server does not keep a live row
// the user never got. The server also reconciles such rows with the host; this is the prompt path.
func closeAbandonedSession(closer terminalSessionCloser, machineID, sessionID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := closer.CloseUserMachineTerminalSession(ctx, machineID, sessionID); err != nil {
		return fmt.Errorf("close the terminal session that did not attach: %w", err)
	}
	return nil
}

// removeAbandonedSession closes such a session and deletes it, so its name is free again.
func removeAbandonedSession(client terminalSessionRemover, machineID, sessionID string) error {
	if err := closeAbandonedSession(client, machineID, sessionID); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return client.DeleteUserMachineTerminalSession(ctx, machineID, sessionID)
}

// resumeConnectInfo is the descriptor of a redial that re-attaches the terminal under the access session it holds, with
// no credential: the daemon supplies the host's resume secret. It reports false for a descriptor with no access session
// to resume under (offline attach). The previous descriptor is not changed.
// resumeAttemptBudget bounds the resume attempt: a host that does not answer it costs this long, not the dial
// deadline, before the grant path below takes over.
const resumeAttemptBudget = 5 * time.Second

// dialResume runs the resume dial under resumeAttemptBudget. Its error means "ask for a grant" unless ctx itself ended.
func dialResume(ctx context.Context, dial func(context.Context) (tunnel.Conn, error)) (tunnel.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, resumeAttemptBudget)
	defer cancel()
	return dial(ctx)
}

func resumeConnectInfo(previous resolver.ConnectInfo, prepare func(*resolver.TerminalTarget)) (resolver.ConnectInfo, bool) {
	if previous.Terminal == nil || previous.Terminal.Auth.ResourceID == "" || previous.Terminal.Auth.Offline {
		return resolver.ConnectInfo{}, false
	}
	target := *previous.Terminal
	target.Resume, target.Auth.Token = true, ""
	prepare(&target)
	previous.Terminal = &target
	return previous, true
}

// runDetachable runs a terminal session that the user may detach from with `~.`. Detaching cancels the session's
// context, so session.Run ends through its normal teardown and the remote session stays alive for pb attach; a user
// detach exits 0, not the 130 of a cancelled link.
func runEscapableSession(ctx context.Context, conn tunnel.Conn, closeLink func(), newInput func(detach func()) io.WriteCloser, opts ...session.RunOption) (int, error) {
	return runDetachable(ctx, func(sessionCtx context.Context, detach func()) (int, error) {
		// Closing the attached link first detaches it without ending the remote session; the cancel then ends session.Run
		// through its teardown.
		return session.Run(sessionCtx, conn, newInput(func() { closeLink(); detach() }), opts...)
	})
}

// runDetachable maps a user detach to exit 0; anything else keeps run's result.
func runDetachable(ctx context.Context, run func(sessionCtx context.Context, detach func()) (int, error)) (int, error) {
	sessionCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var detached atomic.Bool
	code, err := run(sessionCtx, func() { detached.Store(true); cancel() })
	if detached.Load() && ctx.Err() == nil {
		return 0, nil
	}
	return code, err
}
