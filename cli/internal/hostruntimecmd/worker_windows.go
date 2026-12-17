//go:build windows

package hostruntimecmd

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/freeze"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
	"github.com/pinksaucepasta/paperboat/cli/internal/processlaunch"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"golang.org/x/sys/windows"
)

func ensureWindowsHostdStateDirectory(path, sidValue string) error {
	sid, err := windows.StringToSid(sidValue)
	if err != nil || sid == nil || !sid.IsValid() || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("hostd state directory configuration is invalid")
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	if err != nil || attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return runtimeFailure("hostd state directory is unsafe", err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + sidValue + ")")
	if err != nil {
		return err
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	if err := setWindowsHostdStateSecurity(path, sid, dacl); err != nil {
		return err
	}
	return nil
}

func setWindowsHostdStateSecurity(path string, owner *windows.SID, dacl *windows.ACL) error {
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, owner, nil, dacl, nil)
}

func runWorker(ctx context.Context, args []string, input io.Reader, output, stderr io.Writer) error {
	return runWorkerWith(ctx, args, input, output, stderr, newWorkerFeature)
}
func runWorkerWith(ctx context.Context, args []string, input io.Reader, output, stderr io.Writer, newFeature workerFeatureFactory) (resultErr error) {
	flags := flag.NewFlagSet("worker", flag.ContinueOnError)
	flags.SetOutput(stderr)
	socket := flags.String("socket", "", "hostd lifecycle named pipe")
	tokenStdin := flags.Bool("token-stdin", false, "read the hostd capability token as the first control line")
	ownerSID := flags.String("owner-sid", "", "enrolled Windows owner SID")
	workerID := flags.String("worker-id", "", "runtime worker identity")
	version := flags.String("version", buildinfo.Version, "runtime version")
	apiMin := flags.Uint("api-min", 1, "minimum hostd API")
	apiMax := flags.Uint("api-max", 1, "maximum hostd API")
	heartbeat := flags.Duration("heartbeat", 15*time.Second, "hostd heartbeat interval")
	waitActivation := flags.Bool("wait-activation", false, "wait for private supervisor activation")
	if flags.Parse(args) != nil {
		return errors.New("invalid worker invocation")
	}
	parsedOwnerSID, ownerSIDErr := windows.StringToSid(*ownerSID)
	if flags.NArg() != 0 || !validWindowsPipe(*socket) || !*tokenStdin || ownerSIDErr != nil || parsedOwnerSID == nil || !parsedOwnerSID.IsValid() || parsedOwnerSID.String() != *ownerSID || *workerID == "" || *version == "" || *apiMin == 0 || *apiMin > 1024 || *apiMax < *apiMin || *apiMax > 1024 || *heartbeat < time.Second || *heartbeat > time.Minute {
		return errors.New("invalid worker invocation")
	}
	// The host child hands the token over its control pipe: it lives only in memory (no token file).
	token, err := readWorkerControlToken(input)
	if err != nil {
		return err
	}
	// Then its runtime listener, shared with this process: the feature host adopts it as the Unix worker adopts its
	// inherited descriptor (PAPERBOAT_RUNTIME_LISTEN_FD), so the loopback socket stays open across generations.
	listener, err := readWorkerControlListener(input)
	if err != nil {
		return err
	}
	if err := os.Setenv("PAPERBOAT_RUNTIME_LISTEN_FD", strconv.FormatUint(uint64(listener), 10)); err != nil {
		return runtimeFailure("the runtime worker could not adopt its listener", err, windows.Closesocket(listener))
	}
	client, err := hostdproto.NewClient(*socket, token, 5*time.Second, *ownerSID)
	if err != nil {
		return err
	}
	candidate, err := hostdproto.NewCandidate(client, *workerID, *version, uint16(*apiMin), uint16(*apiMax))
	if err != nil {
		return err
	}
	ready, err := candidate.Ready(ctx)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(output, "ready %d %d\n", ready.Epoch, ready.APIVersion); err != nil {
		return err
	}
	if *waitActivation {
		unbound, err := awaitWindowsWorkerActivation(ctx, input)
		if err != nil {
			return err
		}
		if unbound {
			ctx = context.WithValue(ctx, deferControlPlaneBindKey{}, true)
		}
	}
	active, err := candidate.Activate(ctx)
	if err != nil {
		return err
	}
	procdiag.EnableSampling()
	feature, err := newFeature(ctx, *socket, token, *workerID, active.Epoch, *version)
	if err != nil {
		return err
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if cleanupErr := feature.Shutdown(shutdownCtx); cleanupErr != nil {
			resultErr = withCleanup("runtime worker failed or its cleanup did not finish", resultErr, cleanupErr)
		}
	}()
	// Activation fences the lease before feature startup. Readiness means the
	// feature is usable and its heartbeat is fresh after that startup completes.
	if err := feature.Health(ctx); err != nil {
		return err
	}
	if err := candidate.Heartbeat(ctx); err != nil {
		return runtimeFailure("hostd worker heartbeat failed", err)
	}
	if _, err := fmt.Fprintf(output, "active %d %d\n", active.Epoch, active.APIVersion); err != nil {
		return runtimeFailure("hostd worker activation output could not be written", err)
	}
	var control chan error
	if *waitActivation {
		control = make(chan error, 1)
		go func() { defer safego.Report(); control <- serveWorkerControl(ctx, input, output, feature) }()
	}
	ticker := time.NewTicker(*heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return runtimeShutdownCause(ctx)
		case err := <-control:
			if errors.Is(err, errWorkerControlClosed) {
				// The hostd closes the control input to stop this worker (Unix sends SIGINT): return so the
				// deferred feature.Shutdown sends the final observation, the offline goodbye after a stop. The
				// hostd kills the worker only after its stop grace; ignoring the close lost every goodbye (G-09).
				return nil
			}
			// Drained after a handover (nil), or a handover step failed.
			return err
		case <-ticker.C:
			if err := workerFeatureHealthy(ctx, feature); err != nil {
				return err
			}
			if err := freeze.Retry(ctx, workerFreezeLimit, func() error { return candidate.Heartbeat(ctx) }); err != nil {
				return runtimeFailure("hostd worker heartbeat failed", err)
			}
		}
	}
}

// awaitWindowsWorkerActivation reads the activation line; "activate-unbound" starts the feature without binding
// its loopback address (the hostd then sends "bind").
// readWorkerControlToken reads the capability token hostd writes first on the control pipe: 64 hex digits and a
// newline, read exactly so the control lines after it stay unread.
func readWorkerControlToken(input io.Reader) ([]byte, error) {
	line := make([]byte, 65)
	defer clear(line)
	if _, err := io.ReadFull(input, line); err != nil || line[64] != '\n' {
		return nil, runtimeFailure("the runtime worker did not get its capability", err)
	}
	token := make([]byte, 32)
	if _, err := hex.Decode(token, line[:64]); err != nil {
		return nil, runtimeFailure("the runtime worker capability is invalid", err)
	}
	return token, nil
}

func awaitWindowsWorkerActivation(ctx context.Context, input io.Reader) (unbound bool, _ error) {
	line, err := readWorkerControlLine(ctx, input)
	if err != nil {
		return false, err
	}
	switch line {
	case "activate\n":
		return false, nil
	case "activate-unbound\n":
		return true, nil
	}
	return false, runtimeFailure("invalid worker activation")
}

// readWorkerControlListener reads the runtime listener hostd shares next on the control pipe (hostdproto.ShareSocket
// for this process, hex and a newline) and opens it.
func readWorkerControlListener(input io.Reader) (windows.Handle, error) {
	line := make([]byte, hex.EncodedLen(hostdproto.SharedSocketBytes)+1)
	if _, err := io.ReadFull(input, line); err != nil || line[len(line)-1] != '\n' {
		return windows.InvalidHandle, runtimeFailure("the runtime worker did not get its listener", err)
	}
	shared := make([]byte, hostdproto.SharedSocketBytes)
	if _, err := hex.Decode(shared, line[:len(line)-1]); err != nil {
		return windows.InvalidHandle, runtimeFailure("the runtime worker listener is invalid", err)
	}
	listener, err := hostdproto.OpenSharedSocket(shared)
	if err != nil {
		return windows.InvalidHandle, runtimeFailure("the runtime worker could not open its listener", err)
	}
	return listener, nil
}

func currentWindowsSID() (string, error) {
	user, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil || !user.User.Sid.IsValid() {
		return "", runtimeFailure("Windows hostd enrolled SID is unavailable", err)
	}
	return user.User.Sid.String(), nil
}

func validWindowsPipe(value string) bool {
	return strings.HasPrefix(strings.ToLower(value), `\\.\pipe\`) && len(value) > len(`\\.\pipe\`) && !strings.ContainsAny(value, "\x00\r\n")
}

func validateWindowsWorkerExecutable(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !strings.EqualFold(filepath.Ext(path), ".exe") {
		return errors.New("Paperboat Windows runtime executable is invalid")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return runtimeFailure("Paperboat Windows runtime executable is unavailable", err)
	}
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	if err != nil || attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return runtimeFailure("Paperboat Windows runtime executable is unsafe", err)
	}
	return nil
}

func waitForWindowsHostdPipe(ctx context.Context, socket, ownerSID string, token []byte, done <-chan error) error {
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	var lastErr error
	for {
		client, err := hostdproto.NewClient(socket, token, time.Second, ownerSID)
		if err == nil {
			probeCtx, cancel := context.WithTimeout(ctx, time.Second)
			_, err = client.Active(probeCtx)
			cancel()
			if err == nil {
				return nil
			}
		}
		if err != nil && !runtimeCausesOnly(err, os.ErrNotExist, context.Canceled) {
			lastErr = err
		}
		select {
		case serverErr := <-done:
			return runtimeFailure("hostd lifecycle listener exited before readiness", serverErr, lastErr)
		case <-ctx.Done():
			return runtimeFailure("hostd lifecycle readiness canceled", runtimeContextFailure(ctx), lastErr)
		case <-deadline.C:
			return runtimeFailure("hostd lifecycle named pipe did not become ready", context.DeadlineExceeded, lastErr)
		case <-tick.C:
		}
	}
}

type windowsRuntimeWorker struct {
	command *exec.Cmd
	control io.WriteCloser
	// closeControl closes control once; the hostd's context ending calls it too (configureWorkerStop).
	closeControl func() error
	lines        *bufio.Reader
	workerID     string
	mu           sync.Mutex
	ready        hostdproto.Status
	active       bool // the control pipe then carries the handover lines (serveWorkerControl)
	stdout       io.ReadCloser
	stderr       *tailBuffer
	outputOnce   sync.Once
	outputErr    error
	waitOnce     sync.Once
	waitDone     chan struct{}
	waitErr      error
}

// windowsWorkerCommand is the worker's command. It is not tied to ctx: the host child ending cancels it, and Go would
// terminate the worker before hostd has written the goodbye marker and stopped it (windowsRuntimeWorker.Stop closes its
// control pipe and waits) so its last observation can say the machine went offline (`pb service stop`). The worker is a
// background child, so its console window is hidden here, where the process-launch policy sees the exec call.
func windowsWorkerCommand(ctx context.Context, executable string, args ...string) *exec.Cmd {
	command := exec.CommandContext(context.WithoutCancel(ctx), executable, args...)
	processlaunch.ConfigureBackground(command)
	return command
}

// startWindowsRuntimeWorkerForRelease starts the worker as a same-user child; its first control line is the
// capability token (hex), so the token never touches a file, the command line or the environment, and its second
// hostd's runtime listener shared with the worker's process (hex protocol info).
func startWindowsRuntimeWorkerForRelease(ctx context.Context, executable, socket string, token []byte, listener *os.File, ownerSID, workerID, version string, apiMin, apiMax uint16) (*windowsRuntimeWorker, error) {
	sid, sidErr := windows.StringToSid(ownerSID)
	if sidErr != nil || sid == nil || !sid.IsValid() || sid.String() != ownerSID || version == "" || apiMin == 0 || apiMin > apiMax || apiMax > 1024 {
		return nil, runtimeFailure("Windows runtime worker release parameters are invalid", sidErr)
	}
	if listener == nil {
		return nil, runtimeFailure("the runtime worker needs hostd's runtime listener")
	}
	command := windowsWorkerCommand(ctx, executable, "daemon", "__host", "worker", "--socket", socket, "--token-stdin", "--owner-sid", ownerSID, "--worker-id", workerID, "--version", version, "--api-min", strconv.FormatUint(uint64(apiMin), 10), "--api-max", strconv.FormatUint(uint64(apiMax), 10), "--wait-activation")
	control, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, runtimeFailure("starting the runtime worker failed", err, control.Close())
	}
	stderr := &tailBuffer{limit: 2048}
	// The worker's carrier lines belong in this service's log; the rest of its stderr is only kept for a failure.
	command.Stderr = connector.NewCarrierEventSplitter(os.Stderr, stderr)
	closeControl := configureWorkerStop(command, control, windowsWorkerStopGrace)
	if err := command.Start(); err != nil {
		return nil, runtimeFailure("starting the runtime worker failed", err, control.Close(), stdout.Close())
	}
	line := make([]byte, hex.EncodedLen(len(token))+1)
	hex.Encode(line, token)
	line[len(line)-1] = '\n'
	_, err = control.Write(line)
	clear(line)
	var shared []byte
	if err == nil {
		shared, err = hostdproto.ShareSocket(listener, uint32(command.Process.Pid))
	}
	if err == nil {
		_, err = control.Write(append([]byte(hex.EncodeToString(shared)), '\n'))
	}
	if err != nil {
		return nil, runtimeFailure("handing the runtime worker its capability and listener failed", err, closeControl(), stdout.Close(), command.Process.Kill(), command.Wait())
	}
	return &windowsRuntimeWorker{command: command, control: control, closeControl: closeControl, lines: bufio.NewReader(io.LimitReader(stdout, 4096)), workerID: workerID, stdout: stdout, stderr: stderr}, nil
}

func (w *windowsRuntimeWorker) Ready(ctx context.Context) (hostdproto.Status, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ready.Epoch != 0 {
		return w.ready, nil
	}
	line, err := readWindowsWorkerLine(ctx, w.lines, w.closeOutput)
	if err != nil {
		return hostdproto.Status{}, w.exitFailure(err)
	}
	status, err := parseWindowsWorkerStatus(line, "ready", w.workerID)
	if err == nil {
		w.ready = status
	}
	return status, err
}

func (w *windowsRuntimeWorker) Activate(ctx context.Context) (hostdproto.Status, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ready.Epoch == 0 || w.control == nil || w.active {
		return hostdproto.Status{}, errors.New("worker is not ready")
	}
	if _, err := io.WriteString(w.control, "activate-unbound\n"); err != nil {
		return hostdproto.Status{}, err
	}
	w.active = true
	line, err := readWindowsWorkerLine(ctx, w.lines, w.closeOutput)
	if err != nil {
		return hostdproto.Status{}, w.exitFailure(err)
	}
	status, err := parseWindowsWorkerStatus(line, "active", w.workerID)
	if err != nil || status.Epoch != w.ready.Epoch || status.APIVersion != w.ready.APIVersion {
		return hostdproto.Status{}, errors.New("invalid Windows worker activation")
	}
	return status, nil
}

// exitFailure adds the worker's own last output to an end of its lifecycle output: the worker exited, and only its
// stderr says why (a bare EOF rolled an update back on Windows test machine with no cause anywhere).
func (w *windowsRuntimeWorker) exitFailure(err error) error {
	if !errors.Is(err, io.EOF) || w.stderr == nil {
		return err
	}
	select {
	case <-w.exited():
	case <-time.After(2 * time.Second):
	}
	if tail := w.stderr.String(); tail != "" {
		return fmt.Errorf("%w; the runtime worker said: %s", err, tail)
	}
	return err
}

// exited starts the one Wait for the worker process and returns its completion.
func (w *windowsRuntimeWorker) exited() <-chan struct{} {
	w.waitOnce.Do(func() {
		w.waitDone = make(chan struct{})
		go func() { w.waitErr = w.command.Wait(); close(w.waitDone) }()
	})
	return w.waitDone
}

func (w *windowsRuntimeWorker) Exited() <-chan struct{} { return w.exited() }

// ExitReason reports the exit status and the last stderr lines (the worker holds no secrets in them).
func (w *windowsRuntimeWorker) ExitReason() string {
	<-w.exited()
	reason := "exit status 0"
	if w.waitErr != nil {
		reason = w.waitErr.Error()
	}
	if tail := w.stderr.String(); tail != "" {
		reason += "; last output: " + tail
	}
	return reason
}

func (w *windowsRuntimeWorker) closeOutput() error {
	w.outputOnce.Do(func() {
		if w.stdout != nil {
			w.outputErr = w.stdout.Close()
		}
	})
	return w.outputErr
}

// handover writes one handover line to the active worker and checks its answer (serveWorkerControl).
func (w *windowsRuntimeWorker) handover(ctx context.Context, line, answer string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.active || w.control == nil {
		return errors.New("the runtime worker is not active")
	}
	if _, err := io.WriteString(w.control, line); err != nil {
		return runtimeFailure("the runtime worker handover request could not be written", err)
	}
	got, err := readWindowsWorkerLine(ctx, w.lines, w.closeOutput)
	if err != nil {
		return runtimeFailure("the runtime worker handover answer could not be read", err)
	}
	if got != answer {
		return errors.New("invalid Windows worker handover answer")
	}
	return nil
}

// BindControlPlane takes the worker's loopback address, left alone by its unbound activation.
func (w *windowsRuntimeWorker) BindControlPlane(ctx context.Context) error {
	return w.handover(ctx, "bind\n", "bound\n")
}

// StopAccepting closes the worker's loopback listener; its accepted connections keep running.
func (w *windowsRuntimeWorker) StopAccepting(ctx context.Context) error {
	return w.handover(ctx, "stop\n", "stopped\n")
}

// ResumeAccepting binds the worker's loopback listener again after a handover that did not complete.
func (w *windowsRuntimeWorker) ResumeAccepting(ctx context.Context) error {
	return w.handover(ctx, "resume\n", "resumed\n")
}

// Drain lets the worker finish its accepted work and exit, until ctx ends; then it is stopped.
func (w *windowsRuntimeWorker) Drain(ctx context.Context) error {
	w.mu.Lock()
	var writeErr error
	if w.active && w.control != nil {
		_, writeErr = io.WriteString(w.control, "drain\n")
	}
	w.mu.Unlock()
	return errors.Join(writeErr, w.stopWithin(ctx, 0))
}

func (w *windowsRuntimeWorker) Stop(ctx context.Context) error {
	return w.stopWithin(ctx, windowsWorkerStopGrace)
}

// windowsWorkerStopGrace is how long a stopping worker gets to send its goodbye and exit before it is killed
// (the Unix execWorker.Stop grace).
const windowsWorkerStopGrace = 5 * time.Second

// stopWithin waits for the worker to exit for grace (until ctx ends when grace is 0), then kills it.
func (w *windowsRuntimeWorker) stopWithin(ctx context.Context, grace time.Duration) error {
	if w == nil || w.command == nil || w.command.Process == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	closeErr := w.closeOutput()
	w.mu.Lock()
	if w.control != nil {
		if w.closeControl == nil {
			w.closeControl = sync.OnceValue(w.control.Close)
		}
		closeErr = errors.Join(closeErr, w.closeControl())
		w.control = nil
	}
	w.mu.Unlock()
	w.exited()
	var expired <-chan time.Time
	if grace > 0 {
		timer := time.NewTimer(grace)
		defer timer.Stop()
		expired = timer.C
	}
	var stopErr error
	select {
	case <-w.waitDone:
	case <-ctx.Done():
		stopErr = runtimeContextFailure(ctx)
	case <-expired:
	}
	select {
	case <-w.waitDone:
	default:
		killErr := w.command.Process.Kill()
		if killErr != nil && !runtimeCausesOnly(killErr, os.ErrProcessDone) {
			stopErr = runtimeFailure("stopping the runtime worker failed", stopErr, killErr)
		}
		<-w.waitDone
	}
	// An exit status after fencing or explicit termination proves reaping. Other
	// Wait failures are retained; a second caller uses this same completed Wait.
	var exit *exec.ExitError
	waitErr := w.waitErr
	if errors.As(waitErr, &exit) {
		waitErr = nil
	}
	return runtimeFailureIfAny("runtime worker cleanup failed", stopErr, closeErr, waitErr)
}

func readWindowsWorkerLine(ctx context.Context, reader *bufio.Reader, closeInput func() error) (string, error) {
	type result struct {
		line string
		err  error
	}
	resultCh := make(chan result, 1)
	go func() { line, err := reader.ReadString('\n'); resultCh <- result{line, err} }()
	select {
	case <-ctx.Done():
		closeErr := closeInput()
		result := <-resultCh
		readErr := result.err
		if runtimeCausesOnly(readErr, os.ErrClosed, io.EOF) {
			readErr = nil
		}
		return "", runtimeFailure("worker lifecycle read canceled", runtimeContextFailure(ctx), closeErr, readErr)
	case result := <-resultCh:
		if result.err != nil || len(result.line) > 64 {
			if result.err != nil {
				return "", result.err
			}
			return "", errors.New("worker lifecycle response exceeds limit")
		}
		return result.line, nil
	}
}

func parseWindowsWorkerStatus(line, state, workerID string) (hostdproto.Status, error) {
	parts := strings.Fields(line)
	if len(parts) != 3 || parts[0] != state || workerID == "" {
		return hostdproto.Status{}, errors.New("invalid Windows worker lifecycle response")
	}
	var epoch uint64
	var api uint16
	if _, err := fmt.Sscanf(parts[1], "%d", &epoch); err != nil || epoch == 0 {
		return hostdproto.Status{}, runtimeFailure("invalid Windows worker lifecycle response", err)
	}
	if _, err := fmt.Sscanf(parts[2], "%d", &api); err != nil || api == 0 {
		return hostdproto.Status{}, runtimeFailure("invalid Windows worker lifecycle response", err)
	}
	hostState := hostdproto.StateCandidate
	if state == "active" {
		hostState = hostdproto.StateActive
	}
	return hostdproto.Status{State: hostState, WorkerID: workerID, Epoch: epoch, APIVersion: api}, nil
}
