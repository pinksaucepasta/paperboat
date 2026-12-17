package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/causetext"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/spf13/cobra"
)

func openProcessDiagnostics(ctx context.Context, args []string, reporter *errorreport.Reporter, stderr io.Writer) (context.Context, func()) {
	var storageErr error
	var recorder *diagnostics.Recorder
	command, _, findErr := newRootCommand().Find(args)
	// Every step Paperboat itself re-runs as root through sudo (install, update, man pages, purge, ...) acts for
	// the invoking user; a disk segment would land in root's home, where no uninstall removes it. An admin's own
	// `sudo pb ...` has no PAPERBOAT_INVOKING_UID and keeps disk diagnostics.
	elevated := runtime.GOOS != "windows" && hostDependenciesOf(ctx).euid() == 0 && os.Getenv("PAPERBOAT_INVOKING_UID") != ""
	removesStorage := elevated || findErr == nil && diagnosticsStayInMemory(command, args, runtime.GOOS)
	// A short-lived pb gives its reports to the daemon at exit and does not wait for the network. Commands that
	// remove the daemon or run elevated, and the daemon's own processes, send them in-process as before; so does
	// every pb the daemon does not take them from (not installed, refused, too slow): see FlushHandingOff.
	handsOff := !removesStorage && processComponent(args) == "pb"
	if handsOff {
		reporter.HoldForHandoff()
	}
	var directory string
	if removesStorage {
		// These commands remove the diagnostics directory itself. A disk segment
		// would lock that directory on Windows or fail to save at exit. The
		// Windows helper's protected completion status retains failure metadata.
		recorder = diagnostics.NewMemoryRecorder()
	} else {
		if _, root, _ := rootDiagnosticsDirectory(ctx); !root {
			directory = foregroundDiagnosticsDirectory(command, args)
		}
		if directory == "" && notInstalled() {
			// Before `pb install` nobody may create the state directory: no disk diagnostics, and nothing to warn
			// about. Checked before creating, not after a failure: any user may create C:\ProgramData\Paperboat, and
			// the installer then refuses a folder another account owns (golden G-06, 2026-12-17).
			recorder = diagnostics.NewMemoryRecorder()
		} else {
			if directory == "" {
				directory, storageErr = processDiagnosticsDirectory(ctx, command)
			}
			if storageErr == nil {
				reporter.PersistFloodState(filepath.Join(directory, "sentry-flood.json"))
				recorder, storageErr = diagnostics.NewRecorder(diagnostics.DiskConfig{Directory: directory, OwnerUID: os.Geteuid()})
			}
		}
	}
	if storageErr != nil {
		recorder = diagnostics.NewMemoryRecorder()
	}
	ctx = diagnostics.WithRecorder(ctx, recorder)
	restoreLogger := configureProcessLogging(args, recorder, supportref.FromContext(ctx), reporter)
	role := "pb"
	if command != nil {
		role = command.Name()
	}
	stopRuntimeCapture := diagnostics.StartTerminalRuntimeCapture(role)
	restoreFaultObserver := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) {
		_ = recorder.RecordFault(fault)
	})
	registerDiagnosticMetrics(reporter, recorder)
	if storageErr != nil {
		reporter.ObserveFailure(ctx, processComponent(args), "process", "diagnostic_storage", "diagnostic_storage_unavailable", storageErr)
		fmt.Fprintln(stderr, diagnosticStorageWarning(directory, storageErr, supportref.FromContext(ctx)))
	}
	return ctx, func() {
		// Command-owned producers have stopped before this process cleanup. One
		// deadline bounds asynchronous logs and SDK flushing, and disk persistence
		// has its own: a slow export must not use up the time to save.
		stopRuntimeCapture()
		defer restoreLogger()
		defer restoreFaultObserver()
		exportCtx, stopExport := context.WithTimeout(context.Background(), exportShutdownLimit)
		queueErr := diagnosticlog.Flush(exportCtx)
		logging.Flush(exportCtx)
		var handOff func(context.Context, [][]byte) error
		if handsOff {
			handOff = daemonReportHandOff(ctx)
		}
		reporter.FlushHandingOff(exportCtx, handOff)
		stopExport()
		// A drained SDK queue is evidence of finished attempts, not receipt.
		severity := "info"
		if reporter.FlushStatus() == "timed_out" || reporter.SDKSubmissionsDropped() != 0 || reporter.SDKHTTPFailures() != 0 {
			severity = "warning"
		}
		shutdown := map[string]string{
			"component": errorreport.Component(processComponent(args)),
			"operation": "component_shutdown", "state": reporter.FlushStatus(),
			"sdk_submissions_dropped": strconv.FormatUint(reporter.SDKSubmissionsDropped(), 10),
			"sdk_http_failures":       strconv.FormatUint(reporter.SDKHTTPFailures(), 10),
		}
		if refused := reporter.ExportRefusal(); refused != "" {
			shutdown["sdk_http_refused"] = refused
		}
		_ = recorder.RecordWithSupportReference("shutdown", "telemetry_shutdown", severity, supportref.FromContext(ctx), shutdown)
		saveCtx, stopSave := context.WithTimeout(context.Background(), saveShutdownLimit)
		defer stopSave()
		storageErr := recorder.Flush(saveCtx)
		closeErr := recorder.CloseContext(saveCtx)
		reportShutdownSave(stderr, recorder, supportref.FromContext(ctx), queueErr, storageErr, closeErr)
	}
}

// daemonReportHandOff gives the exit-time error-reporting envelopes to the local daemon: at most reportHandOffDial to
// connect and localapi.ReportingHandoffTimeout in all. Any error returns the envelopes to the caller to send itself.
func daemonReportHandOff(ctx context.Context) func(context.Context, [][]byte) error {
	return func(handCtx context.Context, envelopes [][]byte) error {
		paths, err := hostDependenciesOf(ctx).daemonPaths()
		if err != nil {
			return err
		}
		client, err := localapi.NewClient(paths.SocketPath, reportHandOffDial)
		if err != nil {
			return err
		}
		return client.HandOffReports(handCtx, envelopes)
	}
}

const reportHandOffDial = 100 * time.Millisecond

const (
	// Longer than the 2 s event transport timeout, so an exception captured at the end of a long command (a 90 s
	// pairing readiness wait) is not dropped mid-send at exit (2026.12.01.1: no event for a printed reference).
	exportShutdownLimit = 4 * time.Second
	saveShutdownLimit   = 2 * time.Second
)

// reportShutdownSave keeps which step failed, and why, in the diagnostics directory. The user hears only of a storage
// fault: a step that ran out of time waited behind another pb process or a slow disk, and the command succeeded.
func reportShutdownSave(stderr io.Writer, recorder *diagnostics.Recorder, reference string, queueErr, storageErr, closeErr error) {
	var failed []error
	fault := false
	for _, step := range []struct {
		name string
		err  error
	}{{"queue", queueErr}, {"storage", storageErr}, {"close", closeErr}} {
		if step.err == nil {
			continue
		}
		failed = append(failed, fmt.Errorf("%s: %w", step.name, step.err))
		fault = fault || !diagnostics.SaveDelayed(step.err)
	}
	if len(failed) == 0 {
		return
	}
	note := time.Now().UTC().Format(time.RFC3339) + " diagnostics_shutdown " + reference + "\n" + causetext.Text(errors.Join(failed...)) + "\n"
	_ = recorder.NoteSaveFailure(note) // the note is best effort: the storage it describes may be the broken one
	if fault {
		fmt.Fprintf(stderr, "pb: Some local diagnostics could not be saved before shutdown. Run `pb doctor` to check diagnostic storage. Support reference: %s.\n", reference)
	}
}

func registerDiagnosticMetrics(reporter *errorreport.Reporter, recorder *diagnostics.Recorder) {
	names := []string{
		errorreport.DiagnosticRecordsDroppedMetric,
		errorreport.DiagnosticRecordsFailedMetric,
		errorreport.DiagnosticQueueDroppedMetric,
		errorreport.DiagnosticPersistenceAvailableMetric,
	}
	descriptors := make([]errorreport.MetricDescriptor, len(names))
	for index, name := range names {
		descriptors[index] = errorreport.MetricDescriptor{Name: name}
	}
	reporter.RegisterMetrics(func() []errorreport.MetricSample {
		stats := recorder.Stats()
		available := float64(0)
		if stats.PersistenceAvailable {
			available = 1
		}
		return []errorreport.MetricSample{
			{Name: names[0], Value: float64(stats.DroppedRecords)},
			{Name: names[1], Value: float64(stats.FailedRecords)},
			{Name: names[2], Value: float64(diagnosticlog.Dropped())},
			{Name: names[3], Value: available},
		}
	}, descriptors)
}

// configureProcessLogging preserves interactive and machine output while
// retaining bounded source evidence for library logs. Authored semantic faults
// use CaptureFailure/ObserveFailure to retain their specific code and cause.
// Error records also become error events through the log bridge, without their
// message or attribute values.
func configureProcessLogging(args []string, recorder *diagnostics.Recorder, reference string, reporter *errorreport.Reporter) func() {
	previous := slog.Default()
	component := errorreport.Component(processComponent(args))
	handler := newProcessDiagnosticHandler(args, recorder, component, reference)
	bridge := logging.New(reporter.LogSink(component, reference), logging.Options{})
	restoreBridge := logging.Install(bridge)
	slog.SetDefault(slog.New(bridge.Handler(handler)))
	return func() {
		slog.SetDefault(previous)
		bridge.Close()
		restoreBridge()
	}
}

// newProcessDiagnosticHandler is the process's own handler, under the log bridge. Data carriers live in the runtime
// worker; its carrier lines reach the service log through hostd. No other process writes them: an interactive
// command's terminal stays clean.
func newProcessDiagnosticHandler(args []string, recorder *diagnostics.Recorder, component, reference string) processDiagnosticHandler {
	handler := processDiagnosticHandler{recorder: recorder, component: component, reference: reference}
	if i := slices.Index(args, "__host"); i >= 0 && i+1 < len(args) && args[i+1] == "worker" {
		handler.carrierEvents = os.Stderr
	}
	return handler
}

type processDiagnosticHandler struct {
	recorder  *diagnostics.Recorder
	component string
	reference string
	// carrierEvents receives the data-carrier lifecycle lines (connector.WriteCarrierEvent); nil writes none.
	carrierEvents io.Writer
}

func (h processDiagnosticHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo
}

func (h processDiagnosticHandler) Handle(ctx context.Context, record slog.Record) error {
	severity := "info"
	if record.Level >= slog.LevelError {
		severity = "error"
	} else if record.Level >= slog.LevelWarn {
		severity = "warning"
	}
	fields := map[string]string{"component": h.component, "operation": "log"}
	if record.PC != 0 {
		frame, _ := runtime.CallersFrames([]uintptr{record.PC}).Next()
		if file := sourceIdentifier(filepath.Base(frame.File), 128); file != "" {
			fields["source_file"] = file
		}
		if function := sourceIdentifier(frame.Function, 128); function != "" {
			fields["source_function"] = function
		}
		if frame.Line > 0 {
			fields["source_line"] = strconv.Itoa(frame.Line)
		}
	}
	reference := supportref.FromContext(ctx)
	if reference == "" {
		reference = h.reference
	}
	connector.WriteCarrierEvent(h.carrierEvents, record)
	if retainReconnectMetadata(record, fields) {
		if diagnostics.TerminalHopsEnabled() {
			fields["process_id"] = strconv.Itoa(os.Getpid())
		}
		return h.recorder.RecordWithSupportReference("terminal", "reconnect_transport", severity, reference, fields)
	}
	if retainHTTPEnd(record, fields) {
		return h.recorder.RecordWithSupportReference("local_http", "http_end", severity, reference, fields)
	}
	// Record.Message and Attrs may contain upstream URLs, credentials, payloads,
	// or arbitrary LogValuers. Never resolve, format, retain or export them.
	return h.recorder.RecordWithSupportReference("logging", "unclassified_log", severity, reference, fields)
}

func (h processDiagnosticHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h processDiagnosticHandler) WithGroup(string) slog.Handler      { return h }

func sourceIdentifier(value string, maximum int) string {
	if index := strings.LastIndexByte(value, '/'); index >= 0 {
		value = value[index+1:]
	}
	value = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_.-", r) {
			return r
		}
		return -1
	}, value)
	if len(value) > maximum {
		value = value[:maximum]
	}
	return value
}

// diagnosticStorageWarning names the directory that could not hold this process's diagnostics and why (it said
// neither, and on Windows 2026-12-14 every service child printed it while the real failure went unrecorded).
func diagnosticStorageWarning(directory string, err error, reference string) string {
	if directory == "" {
		directory = "the diagnostics directory"
	}
	return fmt.Sprintf("pb: Local diagnostics could not be saved in %s: %v. Run `pb doctor` to check storage permissions. Support reference: %s.", directory, err, reference)
}

// processDiagnosticsDirectory is the user's state directory, except for the
// root update service and its activation helper, and the root machine guard:
// they run under the service manager with no HOME and own their own state root,
// so their diagnostics live there instead of failing to save at every start.
// foregroundDiagnosticsDirectory is the container supervisor's own directory, on the state volume because the
// supplied image's root filesystem is read-only and root's home is on it. Find does not parse flags, so the
// request for --foreground is read from the arguments.
func foregroundDiagnosticsDirectory(command *cobra.Command, args []string) string {
	if command == nil || command.Name() != "daemon" || !slices.Contains(args, "--foreground") {
		return ""
	}
	return hostruntimecmd.ForegroundDiagnosticsDirectory()
}

func processDiagnosticsDirectory(ctx context.Context, command *cobra.Command) (string, error) {
	if directory, root, err := rootDiagnosticsDirectory(ctx); root {
		return directory, err
	}
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return "", err
	}
	return filepath.Join(paths.StateRoot, "diagnostics"), nil
}

// diagnosticsStayInMemory names the commands that remove the diagnostics directory itself, and those whose own
// profile the user's uninstall never sees: the Windows elevated helper (the UAC bridge).
func diagnosticsStayInMemory(command *cobra.Command, args []string, goos string) bool {
	if command == nil {
		return false
	}
	switch command.Name() {
	case "uninstall", "reset":
		return true
	case "__complete-uninstall":
		return goos == "windows"
	case "__runtime-service":
		i := slices.Index(args, "__runtime-service")
		return i >= 0 && i+1 < len(args) && (args[i+1] == "purge" || args[i+1] == elevation.BridgeCommand)
	}
	return false
}

// rootDiagnosticsDirectory is where a root process on Linux or macOS (paperboatd, `sudo pb ...`) keeps its
// diagnostics: root/diagnostics of an installed machine, never anything under user/ (AMENDMENT 1 B8). A directory
// root created there (user/runtime/daemon/diagnostics) left the login user unable to create its own state. root
// reports whether the process is such a root process; before an install there is no root/ and the diagnostics stay
// in memory.
// notInstalled: a system layout (not user mode) with no root/ yet. Before `pb install` no account may create anything
// in the state directory, so diagnostics stay in memory, without a warning on every command. Windows too: an elevated
// pb asks for root\diagnostics (rootDiagnosticsDirectory), so `pb --version` in an admin shell or on a GitHub runner
// warned before install (release 2026.12.17.0's Windows package smoke).
func notInstalled() bool {
	if usermode.Enabled() {
		return false
	}
	info, err := os.Lstat(statedir.RootDir())
	return err != nil || !info.IsDir()
}

func rootDiagnosticsDirectory(ctx context.Context) (directory string, root bool, err error) {
	privileged := hostDependenciesOf(ctx).euid() == 0
	if runtime.GOOS == "windows" {
		// paperboatd (LocalSystem) and an elevated pb: their user\runtime\daemon\diagnostics left the login user's
		// runtime\ owned by SYSTEM (fresh Windows installs 2026-12-14: sessions custody refused, diagnostics unsaved).
		privileged = statedir.Privileged()
	}
	if !privileged || usermode.Enabled() {
		return "", false, nil
	}
	info, err := os.Lstat(statedir.RootDir())
	if err != nil || !info.IsDir() {
		return "", true, errors.New("paperboat is not installed: root diagnostics stay in memory")
	}
	return filepath.Join(statedir.RootDir(), "diagnostics"), true, nil
}
