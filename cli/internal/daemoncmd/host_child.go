package daemoncmd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/appidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/configsync"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/supervisor"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimeentry"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/spf13/cobra"
)

// The host child (pb daemon __host) is one process tree running as the login user (ARCH-SIMPLIFY 1.2): today's local
// daemon (the work socket), hostd with its worker (the worker is a same-user child process and holds the machine's
// one connection), and config sync. paperboatd starts it with a fresh environment and restarts it when it exits; any
// part failing ends the whole child so the restart brings every part back together. It keeps state only under
// statedir.UserDir().

// hostChildStopLimit bounds how long the parts get to stop after the first one ended or a stop signal arrived.
const hostChildStopLimit = 45 * time.Second // under paperboatd's own 60 s stop limit, so the child finishes its cleanup

// hostChildEnrollmentPoll is how often a part that needs an enrolled machine checks for the enrollment.
var hostChildEnrollmentPoll = 5 * time.Second

func hostChildCommand() *cobra.Command {
	command := &cobra.Command{
		Use:           "__host",
		Hidden:        true,
		Args:          commandArgs(cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(command *cobra.Command, _ []string) error {
			if err := requireLoginUser("__host"); err != nil {
				return err
			}
			return runHostChild(command)
		},
	}
	// The worker: hostd starts it as its own same-user child (pb daemon __host worker …) with the capability token
	// on an inherited descriptor.
	command.AddCommand(&cobra.Command{
		Use: "worker", Hidden: true, DisableFlagParsing: true, SilenceUsage: true, SilenceErrors: true,
		RunE: func(command *cobra.Command, args []string) error {
			code := hostruntimecmd.Execute(command.Context(), append([]string{"worker"}, args...), command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr())
			if code != 0 {
				return exitCodeError{code: code}
			}
			return nil
		},
	})
	return command
}

// sessionsChildCommand is pb daemon __sessions: the session owner of this build for the login user. paperboatd runs
// it at every start, detached; a second copy for the same version exits 3. --stop ends every owner of the account.
func sessionsChildCommand() *cobra.Command {
	command := &cobra.Command{
		Use:           "__sessions",
		Hidden:        true,
		Args:          commandArgs(cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(command *cobra.Command, _ []string) error {
			if err := requireLoginUser("__sessions"); err != nil {
				return err
			}
			if stop, _ := command.Flags().GetBool("stop"); stop {
				return hostruntimecmd.StopSessionsChildren(command.Context())
			}
			err := hostruntimecmd.RunSessionsChild(command.Context())
			if errors.Is(err, sessionowner.ErrSessionsRunning) {
				return exitCodeError{code: hostruntimecmd.SessionsRunningExitCode}
			}
			if err != nil && command.Context().Err() == nil {
				return err
			}
			return nil
		},
	}
	command.Flags().Bool("stop", false, "end every sessions process of this account")
	return command
}

// hostChildEndpoint is hostd's private socket and capability token inside this host child. The token exists only in
// this process's memory (and on the worker's inherited descriptor); there is no token file.
var hostChildEndpoint struct {
	sync.Mutex
	socket string
	token  []byte
}

func currentHostChildHostd() (string, []byte, error) {
	hostChildEndpoint.Lock()
	defer hostChildEndpoint.Unlock()
	if hostChildEndpoint.socket == "" {
		return "", nil, os.ErrNotExist
	}
	return hostChildEndpoint.socket, append([]byte(nil), hostChildEndpoint.token...), nil
}

// hostChildWork is hostd's workload owner in this host child while hostd runs: the work socket's busy answer asks
// it for the worker's open SSH connections and file transfers.
var hostChildWork struct {
	sync.Mutex
	owner hostruntimecmd.HostChildWork
}

func setHostChildWork(owner hostruntimecmd.HostChildWork) {
	hostChildWork.Lock()
	defer hostChildWork.Unlock()
	hostChildWork.owner = owner
}

func currentHostChildWork() (hostruntimecmd.HostChildWork, error) {
	hostChildWork.Lock()
	defer hostChildWork.Unlock()
	if hostChildWork.owner == nil {
		return nil, os.ErrNotExist
	}
	return hostChildWork.owner, nil
}

// localDaemonHooks adds the host child's work-socket hooks to a local daemon configuration; nil adds none.
type localDaemonHooks func(*localdaemon.DaemonConfig)

func (h localDaemonHooks) apply(config *localdaemon.DaemonConfig) {
	if h != nil {
		h(config)
	}
}

// recipeEnrolling is set while a recipe enrollment runs: its registration appears before setup finished, so the
// parts that wait for an enrolled machine keep waiting until it is done.
var recipeEnrolling atomic.Bool

// enrolledMachineID is the machine id once this computer is enrolled and no enrollment is still running.
func enrolledMachineID() (string, error) {
	if recipeEnrolling.Load() {
		return "", os.ErrNotExist
	}
	return configuredMachineID()
}

// hostChildLayout is where the host child keeps its parts' state, all under statedir.RuntimeDir().
type hostChildLayout struct {
	runtime     string // the runtime state root: identity, hostd, sessions
	hostdDir    string
	hostdSocket string
	work        localapi.Paths
}

func currentHostChildLayout() (hostChildLayout, error) {
	runtime := statedir.RuntimeDir()
	hostdDir := filepath.Join(runtime, "hostd")
	socket, err := hostChildHostdSocket(hostdDir)
	if err != nil {
		return hostChildLayout{}, err
	}
	work, err := localapi.CurrentPaths(max(os.Geteuid(), 0)) // Windows reports -1; its work pipe ignores the uid
	if err != nil {
		return hostChildLayout{}, fmt.Errorf("resolving the work socket failed: %w", err)
	}
	return hostChildLayout{runtime: runtime, hostdDir: hostdDir, hostdSocket: socket, work: work}, nil
}

// prepare creates the host child's own directories (owner-only). RunDir()/user, the work socket's directory, is
// paperboatd's to create for the login user; in user mode the host child is that user and creates it itself.
func (l hostChildLayout) prepare() error {
	for _, dir := range []string{l.runtime, l.hostdDir, l.work.StateRoot, l.work.RuntimeRoot} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("creating %s failed: %w", dir, err)
		}
	}
	return nil
}

func runHostChild(command *cobra.Command) error {
	ctx := command.Context()
	hostruntimecmd.UserUmask()
	layout, err := currentHostChildLayout()
	if err != nil {
		return err
	}
	if err := layout.prepare(); err != nil {
		return err
	}
	executable, err := cliExecutable()
	if err != nil {
		return err
	}
	pipe := supervisorPipe()
	// Test-only (pbe2efault builds): a candidate whose host child exits, or never says ready, so the update rolls back.
	if err := hostruntimecmd.E2EHostChildFault(ctx, pipe); err != nil {
		return err
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return fmt.Errorf("creating the hostd capability failed: %w", err)
	}
	hostChildEndpoint.Lock()
	hostChildEndpoint.socket, hostChildEndpoint.token = hostdEndpoint(layout.hostdSocket), token
	hostChildEndpoint.Unlock()
	defer func() {
		hostChildEndpoint.Lock()
		clear(hostChildEndpoint.token)
		hostChildEndpoint.socket, hostChildEndpoint.token = "", nil
		hostChildEndpoint.Unlock()
	}()
	// A missing sessions owner (a crash, or paperboatd's start still coming up) is asked of paperboatd on the
	// supervisor pipe ("sessions", contract A1): it starts it as at boot (StartSessions), so every start logs to the
	// same place (Windows: root\logs\sessions.log; the host child cannot open root\logs).
	sessions := &sessionsRequests{pipe: pipe}
	hostruntime.StartSessionsOwner = sessions.request
	// An enrollment credential comes only on stdin from paperboatd (contract A4), never in the environment or a file.
	offered := readEnrollmentCredential(command.InOrStdin(), enrollmentReadLimit)
	// Both parts that need an enrolled machine wait here; the one-shot credential is used once, by the first.
	var enrollOnce sync.Mutex
	enrollDone := false
	var enrollErr error // the first part's failure, which ends this child: the second part never enrolls again
	enrolled := func(ctx context.Context) error {
		enrollOnce.Lock()
		if enrollErr != nil {
			enrollOnce.Unlock()
			return enrollErr
		}
		if !enrollDone {
			if err := enrollWithOffer(ctx, offered, configuredMachineID, func(ctx context.Context, offer hostEnrollment) error {
				return enrollHostChild(ctx, command, layout.runtime, offer)
			}); err != nil {
				enrollErr = err
				enrollOnce.Unlock()
				return err
			}
			enrollDone = true
		}
		enrollOnce.Unlock()
		return waitHostChildEnrolled(ctx, enrolledMachineID)
	}
	enroll := hostChildRecipeEnroll(productionRecipeEnrollSteps(func() (*config.Config, error) { return loadDaemonConfig(command) }, executable, layout.runtime, command.ErrOrStderr()))
	hooks := func(daemon *localdaemon.DaemonConfig) {
		daemon.RecipeEnroll = enroll
		daemon.WorkerOpenSSH = func(ctx context.Context) (int, error) {
			work, err := currentHostChildWork()
			if err != nil {
				return 0, err
			}
			return work.OpenSSHStreams(ctx)
		}
		daemon.Whois = func(ctx context.Context, network string, address netip.AddrPort) (appidentity.Visitor, error) {
			work, err := currentHostChildWork()
			if err != nil {
				return appidentity.Visitor{}, err
			}
			return work.Whois(ctx, network, address)
		}
		daemon.HostFileTransfers = func(ctx context.Context) (int, error) {
			work, err := currentHostChildWork()
			if err != nil {
				return 0, err
			}
			return work.FileTransfers(ctx)
		}
		daemon.UpdateGate = func(ctx context.Context, body []byte) ([]byte, error) {
			work, err := currentHostChildWork()
			if err != nil {
				return nil, err
			}
			var request hostdproto.UpdateGateRequest
			decoder := json.NewDecoder(bytes.NewReader(body))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&request); err != nil || request.Validate() != nil {
				return nil, errors.New("invalid update gate request")
			}
			response, err := work.HandleUpdateGate(ctx, request)
			if err != nil {
				return nil, err
			}
			return json.Marshal(response)
		}
	}
	// retire closes when paperboatd said "retire" and then exited (an update or reinstall restarts it): the work socket
	// and config sync stop so the next host child can start them, and hostd serves on until that child's hostd takes
	// its listeners over.
	retire := make(chan struct{})
	hostd, hostdServing := hostChildHostd(layout, executable, token, retire)
	components := []hostComponent{
		{name: "local daemon", run: func(ctx context.Context) error {
			// Every install, update and container start passes here as the login user.
			if _, err := syncAgentSkill(command); err != nil {
				fmt.Fprintf(command.ErrOrStderr(), "Paperboat could not update its skill for AI agents: %v\n", err)
			}
			return afterPreviousHostChild(ctx, hostChildStopLimit, func(ctx context.Context) error { return runLocalDaemonService(ctx, command, hooks) })
		}},
		{name: "hostd", outlivesSupervisor: hostdHandsOver, run: func(ctx context.Context) error {
			// A host child still waiting for enrollment has nothing to hand over: paperboatd gone ends the wait.
			waitCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			go func() {
				select {
				case <-retire:
					cancel()
				case <-waitCtx.Done():
				}
			}()
			if err := enrolled(waitCtx); err != nil {
				return err
			}
			defer setHostChildWork(nil)
			return hostruntimecmd.RunHostChildHostd(ctx, command.OutOrStdout(), hostd)
		}},
		{name: "config sync", run: func(ctx context.Context) error {
			if err := enrolled(ctx); err != nil {
				return err
			}
			return runHostChildConfigSync(ctx, layout.runtime)
		}},
	}
	// The supervisor pipe (contract A1): "ready" once the work socket listens, when paperboatd offered an enrollment
	// once this machine is enrolled (paperboatd keeps offering the credential until ready, so a first enrollment that
	// fails is retried by the next host child), and on an enrolled machine once hostd serves. The whole child ends when
	// paperboatd is gone (EOF), except hostd after paperboatd said "retire". Run by hand (no pipe) the child just runs.
	if pipe != nil {
		components = append(components, hostComponent{name: "supervisor pipe", run: func(ctx context.Context) error {
			err := runSupervisorPipe(ctx, pipe, func(ctx context.Context) error {
				return hostChildReady(ctx, offered, func(ctx context.Context) error { return waitWorkSocketListening(ctx, layout.work.SocketPath) }, enrolled, enrolledMachineID, hostdServing)
			}, sessions.answer)
			if errors.Is(err, errSupervisorRetire) {
				close(retire) // before returning: runHostComponents then leaves hostd running
			}
			return err
		}})
	}
	return hostChildExit(runHostComponents(ctx, hostChildStopLimit, components))
}

// hostChildExit is the host child's result: a final refusal of paperboatd's enrollment credential is its exit status
// (paperboatd then never offers that credential again), not the joined errors of the parts it stopped.
func hostChildExit(err error) error {
	var refused exitCodeError
	if errors.As(err, &refused) && refused.code == hostruntimecmd.EnrollmentRefusedExitCode {
		return refused
	}
	return err
}

// hostChildHostd is the host child's hostd configuration and the channel its Ready hook closes once hostd serves
// (local components started, the worker active, a handover committed): hostChildReady waits on it.
func hostChildHostd(layout hostChildLayout, executable string, token []byte, retire <-chan struct{}) (hostruntimecmd.HostChildHostd, <-chan struct{}) {
	serving := make(chan struct{})
	var once sync.Once
	return hostruntimecmd.HostChildHostd{Socket: layout.hostdSocket, StateDir: layout.hostdDir, Executable: executable, Token: token,
		Owner: setHostChildWork, Retire: retire, Ready: func() { once.Do(func() { close(serving) }) }}, serving
}

// afterPreviousHostChild runs the work socket's daemon. After paperboatd restarted, the previous host child stops its
// own within limit (its hostd serves on until this one's takes over), so a lock still held is waited for, not a failure.
func afterPreviousHostChild(ctx context.Context, limit time.Duration, run func(context.Context) error) error {
	deadline := time.Now().Add(limit)
	for {
		err := run(ctx)
		if !errors.Is(err, localapi.ErrAlreadyRunning) || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// hostChildReady returns once the work socket listens, the machine is enrolled when an enrollment was offered, and
// hostd serves when the machine is enrolled. The work socket alone is not ready: pb daemon restart returned while
// hostd still started (G-47 2026-12-17). Ready means serving from local state, never a control-plane answer, so a
// restart in an outage is ready at once (systemd READY=1 once the service serves). A machine not yet paired has no
// hostd until pb pair, so its work socket is all there is to wait for.
func hostChildReady(ctx context.Context, offered hostEnrollment, listening, enrolled func(context.Context) error, machineID func() (string, error), hostdServing <-chan struct{}) error {
	if err := listening(ctx); err != nil {
		return err
	}
	if offered.Credential != "" {
		if err := enrolled(ctx); err != nil {
			return err
		}
	} else if _, err := machineID(); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err // an unreadable registration: hostd ends on it too, never wait for it to serve
	}
	select {
	case <-hostdServing:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// sessionsRequests asks paperboatd to start the sessions process and waits for its answer (contract A1), so a
// failed start reaches hostd at once with its cause. paperboatd answers every request it takes, and several waiting
// requests may share one start, so an answer wakes every waiter. *os.File serializes the request with "ready".
type sessionsRequests struct {
	pipe    *os.File // nil when run by hand: there is no paperboatd to ask
	mu      sync.Mutex
	waiters []chan error
	gone    error // set once paperboatd's lines ended: later requests get it at once
}

func (s *sessionsRequests) request(ctx context.Context) error {
	if s.pipe == nil {
		return errors.New("no Paperboat service to start the sessions process: run `pb daemon __sessions`, or start the host child through the service")
	}
	answer := make(chan error, 1)
	s.mu.Lock()
	if s.gone != nil {
		s.mu.Unlock()
		return s.gone
	}
	s.waiters = append(s.waiters, answer)
	s.mu.Unlock()
	if _, err := io.WriteString(s.pipe, "sessions\n"); err != nil {
		s.drop(answer)
		return fmt.Errorf("asking the Paperboat service for the sessions process failed: %w", err)
	}
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		s.drop(answer)
		return ctx.Err()
	}
}

// answer hands paperboatd's answer to every request waiting for one; errSupervisorGone (the pipe's end) also
// answers every later request.
func (s *sessionsRequests) answer(err error) {
	s.mu.Lock()
	if errors.Is(err, errSupervisorGone) {
		s.gone = err
	}
	waiters := s.waiters
	s.waiters = nil
	s.mu.Unlock()
	for _, waiter := range waiters {
		waiter <- err
	}
}

func (s *sessionsRequests) drop(answer chan error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, waiter := range s.waiters {
		if waiter == answer {
			s.waiters = append(s.waiters[:i], s.waiters[i+1:]...)
			return
		}
	}
}

// errSupervisorGone ends the host child when paperboatd closed its end of the supervisor pipe.
var errSupervisorGone = errors.New("paperboatd closed the supervisor pipe")

// errSupervisorRetire is EOF after paperboatd's "retire" line: it restarts for an update or reinstall, and this host
// child's hostd serves until the next host child takes over (L15).
var errSupervisorRetire = fmt.Errorf("paperboatd restarts and hands this host child over: %w", errSupervisorGone)

// runSupervisorPipe writes "ready\n" once listening returns, then reads paperboatd's lines until EOF, handing its
// answers to sessions requests to answer (nil: none expected) and errSupervisorGone to them at the end; it returns
// errSupervisorRetire at EOF after a "retire" line, errSupervisorGone at a plain EOF, or ctx's error when the host
// child stops for another reason.
func runSupervisorPipe(ctx context.Context, pipe io.ReadWriteCloser, listening func(context.Context) error, answer func(error)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	closed := make(chan struct{})
	go func() {
		defer safego.Report()
		select {
		case <-ctx.Done():
			_ = pipe.Close() // unblocks the read below
		case <-closed:
		}
	}()
	readyErr := make(chan error, 1)
	go func() {
		defer safego.Report()
		if err := listening(ctx); err != nil {
			readyErr <- err
			return
		}
		_, err := io.WriteString(pipe, "ready\n")
		readyErr <- err
	}()
	retiring, readErr := readSupervisorAnswers(pipe, answer)
	if answer != nil {
		answer(errSupervisorGone)
	}
	close(closed)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if readErr != nil && !errors.Is(readErr, os.ErrClosed) && !supervisorDisconnected(readErr) {
		return fmt.Errorf("reading the supervisor pipe failed: %w", readErr)
	}
	if retiring {
		return errSupervisorRetire
	}
	return errSupervisorGone
}

// readSupervisorAnswers reads paperboatd's lines (at most 1 KiB; a longer one is skipped) until the pipe ends. It hands
// sessions answers to answer, reports whether a "retire" line came, and returns the read error (io.EOF included as nil).
func readSupervisorAnswers(pipe io.Reader, answer func(error)) (retiring bool, err error) {
	reader := bufio.NewReaderSize(pipe, 1024)
	long := false
	for {
		line, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			long = true
			continue
		}
		if !long {
			text := strings.TrimRight(string(line), "\r\n")
			if text == "retire" {
				retiring = true
			} else if result, ok := supervisor.ParseSessionsAnswer(text); ok && answer != nil {
				answer(result)
			}
		}
		long = false
		if errors.Is(err, io.EOF) {
			return retiring, nil
		}
		if err != nil {
			return retiring, err
		}
	}
}

// waitWorkSocketListening returns once the work socket accepts a connection.
func waitWorkSocketListening(ctx context.Context, address string) error {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		dialCtx, cancel := context.WithTimeout(ctx, time.Second)
		conn, err := dialWorkSocket(dialCtx, address)
		cancel()
		if err == nil {
			_ = conn.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// enrollmentReadLimit bounds the wait for paperboatd's stdin: it writes the credential and closes stdin at once, or
// gives no stdin at all.
const enrollmentReadLimit = 5 * time.Second

// hostEnrollment is what paperboatd writes to the host child's stdin when the deployment supplied a one-shot
// enrollment credential (a container): JSON, then stdin closes (contract A4; P2's HostEnrollment).
type hostEnrollment struct {
	Credential string `json:"enrollment_credential"`
	MachineID  string `json:"machine_id,omitempty"` // refuse a state already enrolled as another machine
	Name       string `json:"name,omitempty"`       // the machine name pb pair --name chose; empty: the computer's name
}

// readEnrollmentCredential reads paperboatd's enrollment offer from stdin (at most 4 KiB, until EOF). A terminal
// (a hand run) or /dev/null holds none: it is not waited for. Anything that is not the offer is ignored.
func readEnrollmentCredential(stdin io.Reader, limit time.Duration) hostEnrollment {
	if stdin == nil {
		return hostEnrollment{}
	}
	if file, ok := stdin.(*os.File); ok {
		if info, err := file.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			return hostEnrollment{}
		}
	}
	result := make(chan hostEnrollment, 1)
	go func() {
		defer safego.Report()
		data, _ := io.ReadAll(io.LimitReader(stdin, 4<<10))
		var offer hostEnrollment
		if len(bytes.TrimSpace(data)) == 0 || json.Unmarshal(data, &offer) != nil {
			offer = hostEnrollment{}
		}
		offer.Credential = strings.TrimSpace(offer.Credential)
		result <- offer
	}()
	select {
	case offer := <-result:
		return offer
	case <-time.After(limit):
		return hostEnrollment{}
	}
}

// enrollWithOffer enrolls with paperboatd's credential when this state has no machine yet. A state already enrolled
// as another machine than the offer names is refused: the container was given someone else's state.
func enrollWithOffer(ctx context.Context, offer hostEnrollment, machineID func() (string, error), enroll func(context.Context, hostEnrollment) error) error {
	if offer.Credential == "" {
		return nil
	}
	current, err := machineID()
	if errors.Is(err, os.ErrNotExist) {
		return enroll(ctx, offer)
	}
	if err != nil {
		return err
	}
	if offer.MachineID != "" && current != offer.MachineID {
		return fmt.Errorf("this state is enrolled as machine %s, not %s; remove the container's Paperboat state or give it the matching PAPERBOAT_MACHINE_ID", current, offer.MachineID)
	}
	return nil
}

// enrollHostChild enrolls this machine as the login user with paperboatd's credential (no service install).
func enrollHostChild(ctx context.Context, command *cobra.Command, runtimeRoot string, offer hostEnrollment) error {
	controlURL := strings.TrimSpace(os.Getenv("PAPERBOAT_CONTROL_URL"))
	if controlURL == "" {
		controlURL = buildinfo.DefaultServerURL
	}
	code := hostruntimecmd.Execute(ctx, enrollArguments(controlURL, runtimeRoot, offer), strings.NewReader(""), command.OutOrStdout(), command.ErrOrStderr())
	if code != 0 {
		return exitCodeError{code: code} // the enrollment printed and reported its own reason
	}
	return nil
}

// enrollArguments is the enroll-only bootstrap for offer: with the name pb pair --name chose, else the computer's.
func enrollArguments(controlURL, runtimeRoot string, offer hostEnrollment) []string {
	arguments := []string{"bootstrap", "--enroll-only", "--server", controlURL, "--enrollment-token", offer.Credential, "--state-root", runtimeRoot}
	if offer.Name != "" {
		arguments = append(arguments, "--name", offer.Name)
	}
	return arguments
}

// waitHostChildEnrolled returns once this computer is enrolled (a machine id is recorded). Before that only the local
// daemon runs: it serves the work socket so pb pair and pb login work.
func waitHostChildEnrolled(ctx context.Context, machineID func() (string, error)) error {
	ticker := time.NewTicker(hostChildEnrollmentPoll)
	defer ticker.Stop()
	for {
		_, err := machineID()
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// runHostChildConfigSync is the config sync part (was the __runtime-config service), in process.
func runHostChildConfigSync(ctx context.Context, runtimeRoot string) error {
	store, err := identity.Open(identity.Config{StateRoot: runtimeRoot})
	if err != nil {
		return fmt.Errorf("open machine identity: %w", err)
	}
	registration, err := store.Registration()
	if err != nil {
		return fmt.Errorf("load machine registration: %w", err)
	}
	homeRoot, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	hosts := configsync.RepositoryHostsFromEnvironment(os.Getenv("PAPERBOAT_CONFIG_REPOSITORY_HOSTS"))
	return hostruntimeentry.RunConfigWorker(ctx, hostruntimeentry.ConfigWorkerConfig{
		ControlURL: registration.ServerURL, StateRoot: runtimeRoot, HomeRoot: filepath.Clean(homeRoot), RepositoryHosts: hosts,
	})
}

// hostComponent is one part of the host child.
type hostComponent struct {
	name string
	run  func(context.Context) error
	// outlivesSupervisor keeps the part running when paperboatd is gone (hostd: until the next host child takes over).
	outlivesSupervisor bool
}

// hostComponentError names the part whose end stopped the host child.
type hostComponentError struct {
	name string
	err  error
}

func (e *hostComponentError) Error() string {
	if e.err == nil {
		return "the host child's " + e.name + " stopped"
	}
	return "the host child's " + e.name + " failed: " + e.err.Error()
}
func (e *hostComponentError) Unwrap() error { return e.err }

// runHostComponents runs every part until ctx ends or the first part returns; then it stops the others and waits
// for them, at most stopLimit. A stop by ctx returns nil (a clean stop); a part that ended by itself returns its
// error (or a hostComponentError for a part that returned nil), so the host child exits non-zero and paperboatd
// restarts it. When paperboatd retires the child (errSupervisorRetire), parts marked outlivesSupervisor are not stopped: they
// end by themselves within their own bound, or stopLimit after a stop signal (ctx).
func runHostComponents(ctx context.Context, stopLimit time.Duration, components []hostComponent) error {
	if len(components) == 0 {
		return errors.New("the host child has no parts")
	}
	type result struct {
		index int
		err   error
	}
	results := make(chan result, len(components))
	cancels := make([]context.CancelFunc, len(components))
	for i, component := range components {
		partCtx, cancel := context.WithCancel(ctx)
		cancels[i] = cancel
		go func() {
			defer safego.Report()
			results <- result{index: i, err: component.run(partCtx)}
		}()
	}
	defer func() {
		for _, cancel := range cancels {
			cancel()
		}
	}()
	running := make([]bool, len(components))
	for i := range running {
		running[i] = true
	}
	var first *hostComponentError
	// A stop signal is ctx, or paperboatd closing the supervisor pipe (contract A1: EOF is its stop, as tailscaled's
	// Windows subprocess treats stdin EOF), so a restart by paperboatd is not a failure of the child.
	stopped, retiring := false, false
	select {
	case r := <-results:
		running[r.index] = false
		retiring = ctx.Err() == nil && errors.Is(r.err, errSupervisorRetire)
		stopped = ctx.Err() != nil || errors.Is(r.err, errSupervisorGone)
		if !stopped {
			first = &hostComponentError{name: components[r.index].name, err: r.err}
		}
	case <-ctx.Done():
		stopped = true
	}
	outlives := func(i int) bool { return retiring && components[i].outlivesSupervisor }
	for i, cancel := range cancels {
		if !outlives(i) {
			cancel()
		}
	}
	var stopErrs []error
	collect := func(r result) {
		running[r.index] = false
		if r.err != nil && !errors.Is(r.err, context.Canceled) {
			stopErrs = append(stopErrs, &hostComponentError{name: components[r.index].name, err: r.err})
		}
	}
	pending := func(outliving bool) int {
		n := 0
		for i, run := range running {
			if run && outlives(i) == outliving {
				n++
			}
		}
		return n
	}
	timer := time.NewTimer(stopLimit)
	defer timer.Stop()
	stuck := 0
stopping:
	for pending(false) > 0 {
		select {
		case r := <-results:
			collect(r)
		case <-timer.C:
			stuck = pending(false)
			break stopping
		}
	}
	if pending(true) > 0 {
		// hostd serves until the restarted paperboatd's host child takes over, then drains; it bounds that itself. A
		// stop signal (ctx, which every part's context derives from) starts the stop limit.
		signal, limit := ctx.Done(), (<-chan time.Time)(nil)
	retired:
		for pending(true) > 0 {
			select {
			case r := <-results:
				collect(r)
			case <-signal:
				signal = nil
				timer.Reset(stopLimit)
				limit = timer.C
			case <-limit:
				stuck += pending(true)
				break retired
			}
		}
	}
	if stuck > 0 {
		stopErrs = append(stopErrs, fmt.Errorf("the host child's parts did not stop within %s: %d part(s)", stopLimit, stuck))
	}
	if first != nil {
		return errors.Join(append([]error{first}, stopErrs...)...)
	}
	if stopped && stuck == 0 {
		return nil // a stop signal: the parts' own stop errors are not failures of a stopped child
	}
	return errors.Join(stopErrs...)
}
