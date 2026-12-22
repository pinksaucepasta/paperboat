package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/cli/internal/processlaunch"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

const (
	// mcpKeepOutput is how much unread output of a run is kept; older output is dropped and counted.
	mcpKeepOutput = 1 << 20
	// mcpMaxRuns bounds the runs still going or not read to the end.
	mcpMaxRuns = 32
	// mcpRunIdle is how long a finished run nobody asked about is kept.
	mcpRunIdle = 30 * time.Minute
)

// mcpStopGrace is how long a stopped process has to end after an interrupt before it is killed (a variable for tests).
var mcpStopGrace = 5 * time.Second

// mcpInputWait is how long a call waits for a command to take its input.
const mcpInputWait = 10 * time.Second

// mcpOutput is one stream's output that the agent has not read yet: the newest mcpKeepOutput bytes.
type mcpOutput struct {
	data    []byte
	dropped int
}

func (o *mcpOutput) add(p []byte) {
	o.data = append(o.data, p...)
	if extra := len(o.data) - mcpKeepOutput; extra > 0 {
		o.data = append([]byte(nil), o.data[extra:]...)
		o.dropped += extra
	}
}

// take removes up to limit bytes, never splitting a character.
func (o *mcpOutput) take(limit int) []byte {
	if len(o.data) <= limit {
		out := o.data
		o.data = nil
		return out
	}
	end := limit
	for end > limit-utf8.UTFMax && end > 0 && !utf8.RuneStart(o.data[end]) {
		end--
	}
	out := append([]byte(nil), o.data[:end]...)
	o.data = o.data[end:]
	return out
}

// mcpRun is one `pb exec --json` process: a command on a machine that may outlive the call that started it.
type mcpRun struct {
	machine string
	stdin   io.WriteCloser
	stdinMu sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}

	mu             sync.Mutex
	stdout, stderr mcpOutput
	started        bool
	exit           *int
	signal, failed string
	touched        time.Time
}

type mcpRuns struct {
	mu   sync.Mutex
	runs map[string]*mcpRun
}

func (r *mcpRuns) add(run *mcpRun) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.runs == nil {
		r.runs = map[string]*mcpRun{}
	}
	for id, old := range r.runs {
		if old.finished() && old.idle() > mcpRunIdle {
			delete(r.runs, id)
		}
	}
	if len(r.runs) >= mcpMaxRuns {
		return "", fmt.Errorf("%d commands are already running or not read to the end; read or stop one with exec_continue first", mcpMaxRuns)
	}
	id := "run_" + strings.ToLower(rand.Text()[:12])
	r.runs[id] = run
	return id, nil
}

func (r *mcpRuns) get(id string) *mcpRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runs[id]
}

func (r *mcpRuns) drop(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.runs, id)
}

// stopAll ends every run when the agent goes away, so nothing it started keeps this computer's connections open.
func (r *mcpRuns) stopAll() {
	r.mu.Lock()
	all := make([]*mcpRun, 0, len(r.runs))
	for _, run := range r.runs {
		all = append(all, run)
	}
	r.mu.Unlock()
	for _, run := range all {
		run.cancel()
	}
	for _, run := range all {
		<-run.done
	}
}

// send gives the command input, one call after the other. A command that does not read keeps the call only for a while.
func (r *mcpRun) send(ctx context.Context, input string, closeInput bool) error {
	sent := make(chan error, 1)
	go func() {
		r.stdinMu.Lock()
		defer r.stdinMu.Unlock()
		_, err := io.WriteString(r.stdin, input)
		if closeInput {
			_ = r.stdin.Close()
		}
		sent <- err
	}()
	select {
	case err := <-sent:
		if err != nil {
			return fmt.Errorf("the command does not take input any more: %w", err)
		}
		return nil
	case <-time.After(mcpInputWait):
		return errors.New("the command is not reading its input; it gets this input when it does, so do not send it again")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *mcpRun) finished() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

func (r *mcpRun) idle() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Since(r.touched)
}

// process is this pb run with args. At the end of ctx it gets an interrupt (pb cancels what it started on the machine)
// and mcpStopGrace later a kill (Teleport stops stdio MCP servers the same way: teleport lib/srv/mcp/stdio.go).
func (s *mcpServer) process(ctx context.Context, workspace string, args ...string) *exec.Cmd {
	full := append([]string(nil), s.base...)
	if workspace != "" {
		full = append(full, "--workspace="+workspace)
	}
	command := exec.CommandContext(ctx, s.executable, append(full, args...)...)
	processlaunch.ConfigureBackground(command)
	command.Env = append(slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, mcpTokenEnv+"=") }), s.env...)
	command.Cancel = func() error {
		if runtime.GOOS == "windows" { // no interrupt for another process on Windows
			return command.Process.Kill()
		}
		return command.Process.Signal(os.Interrupt)
	}
	command.WaitDelay = mcpStopGrace
	return command
}

// start runs argv on a machine. Its standard input stays open only when the agent will send some: a command that reads
// it would otherwise wait for ever.
func (s *mcpServer) start(workspace, machine, cwd string, timeout time.Duration, argv []string, input io.Reader, keepInput bool) (*mcpRun, error) {
	ctx, cancel := context.WithCancel(context.Background())
	args := []string{"exec", machine, "--json", "--no-customization", "--timeout=" + timeout.String()}
	if cwd != "" {
		args = append(args, "--cwd="+cwd)
	}
	command := s.process(ctx, workspace, append(append(args, "--"), argv...)...)
	run := &mcpRun{machine: machine, cancel: cancel, done: make(chan struct{}), touched: time.Now()}
	var err error
	if keepInput {
		run.stdin, err = command.StdinPipe()
	} else {
		command.Stdin = input // nil: the null device, never the MCP messages
	}
	var events io.ReadCloser
	if err == nil {
		events, err = command.StdoutPipe()
	}
	var complaints mcpOutput
	command.Stderr = mcpWriter(func(p []byte) { run.mu.Lock(); complaints.add(p); run.mu.Unlock() })
	if err == nil {
		err = command.Start()
	}
	if err != nil {
		cancel()
		return nil, fmt.Errorf("pb could not start: %w", err)
	}
	go func() {
		defer close(run.done)
		defer cancel()
		reader := bufio.NewReaderSize(events, 64<<10)
		for {
			line, readErr := reader.ReadBytes('\n')
			run.event(line)
			if readErr != nil {
				break
			}
		}
		waitErr := command.Wait()
		run.mu.Lock()
		defer run.mu.Unlock()
		if run.exit == nil && run.signal == "" && run.failed == "" {
			run.failed = strings.TrimSpace(string(complaints.data))
			if run.failed == "" {
				run.failed = fmt.Sprintf("the command ended without a result (%v)", waitErr)
			}
		}
		run.touched = time.Now()
	}()
	return run, nil
}

type mcpWriter func([]byte)

func (w mcpWriter) Write(p []byte) (int, error) { w(p); return len(p), nil }

// event reads one paperboat.exec-event/v1 line (writeExecEvent), or the error envelope pb prints when it could not begin.
func (r *mcpRun) event(line []byte) {
	var event struct {
		Event  string `json:"event"`
		Data   []byte `json:"data"`
		Result *struct {
			Code   int    `json:"code"`
			Signal string `json:"signal"`
		} `json:"result"`
		ErrorCode string `json:"error_code"`
		Detail    string `json:"detail"`
		Error     *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(line, &event) != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch event.Event {
	case "stdout":
		r.stdout.add(event.Data)
	case "stderr":
		r.stderr.add(event.Data)
	case "started":
		r.started = true
	case "exited", "signaled":
		if event.Result != nil {
			r.exit, r.signal = &event.Result.Code, event.Result.Signal
		}
	case "failed":
		r.failed = strings.TrimSpace(event.Detail + " (" + event.ErrorCode + ")")
	}
	if event.Error != nil {
		r.failed = event.Error.Message
	}
}

// wait returns when the run ended, the time is up or the agent stopped waiting.
func (r *mcpRun) wait(ctx context.Context, limit time.Duration) {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-r.done:
	case <-timer.C:
	case <-ctx.Done():
	}
}

// mcpEscape is a terminal colour or cursor sequence.
var mcpEscape = regexp.MustCompile("\x1b(?:\\[[0-9;?]*[ -/]*[@-~]|\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|[@-Z\\\\-_])")

// report is what the agent reads about a run: the output it has not seen, at most limit bytes, and how to go on.
func (r *mcpRun) report(limit int) map[string]any {
	ended := r.finished()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.touched = time.Now()
	out := map[string]any{"machine": r.machine}
	if dropped := r.stdout.dropped + r.stderr.dropped; dropped > 0 {
		out["dropped_bytes"] = dropped
		r.stdout.dropped, r.stderr.dropped = 0, 0
	}
	// Errors first: they are short, and what the agent needs most.
	for _, stream := range []struct {
		name   string
		output *mcpOutput
	}{{"stderr", &r.stderr}, {"stdout", &r.stdout}} {
		text := stream.output.take(limit)
		limit = max(0, limit-len(text))
		if len(text) > 0 {
			out[stream.name] = mcpEscape.ReplaceAllString(string(text), "")
		}
	}
	unread := len(r.stdout.data) + len(r.stderr.data)
	switch {
	case !ended:
		out["state"] = "running"
	case r.failed != "":
		out["state"], out["error"] = "failed", r.failed
	case r.signal != "":
		out["state"], out["signal"] = "ended", r.signal
	case r.exit != nil:
		out["state"], out["exit_code"] = "ended", *r.exit
	}
	if unread > 0 {
		out["unread_bytes"] = unread
	}
	return out
}

// more reports whether the agent may still want something from the run.
func (r *mcpRun) more() bool {
	r.mu.Lock()
	unread := len(r.stdout.data) + len(r.stderr.data)
	r.mu.Unlock()
	return unread > 0 || !r.finished()
}

type mcpExecInput struct {
	mcpcatalog.Workspace
	Machines    []string `json:"machines" jsonschema:"machine names or IDs, up to 20: the command runs on all of them at once"`
	Command     string   `json:"command" jsonschema:"shell command: sh on Linux and macOS, PowerShell on Windows"`
	CWD         string   `json:"cwd,omitempty" jsonschema:"working directory; default the machine's workspace folder"`
	WaitSeconds int      `json:"wait_seconds,omitempty" jsonschema:"answer after this long even when it still runs: 1 to 55, default 30"`
	MaxSeconds  int      `json:"max_seconds,omitempty" jsonschema:"stop the command after this long: up to 86400, default 3600"`
	WillInput   bool     `json:"will_send_input,omitempty" jsonschema:"keep standard input open for exec_continue; otherwise it is empty"`
}

type mcpContinueInput struct {
	Run         string `json:"run" jsonschema:"run ID from exec"`
	Input       string `json:"input,omitempty" jsonschema:"text for the command's standard input; end a line with a newline"`
	CloseInput  bool   `json:"close_input,omitempty" jsonschema:"end the standard input after the text"`
	Stop        bool   `json:"stop,omitempty" jsonschema:"stop the command"`
	WaitSeconds int    `json:"wait_seconds,omitempty" jsonschema:"wait this long for it to end: 1 to 55, default 30"`
}

// mcpShell is the command line that runs a shell command on a machine.
func mcpShell(machine map[string]any, command string) []string {
	if mcpWindows(machine) {
		return []string{"powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", command}
	}
	return []string{"sh", "-c", command}
}

func mcpWindows(machine map[string]any) bool {
	platform, _ := machine["platform"].(string)
	return strings.HasPrefix(strings.ToLower(platform), "windows")
}

// mcpExecOutput bounds one exec answer; several machines share it.
const mcpExecOutput = 28 << 10

func (s *mcpServer) exec(ctx context.Context, caller *mcpcatalog.Caller, in mcpExecInput) (any, error) {
	if len(in.Machines) == 0 || len(in.Machines) > 20 {
		return nil, errors.New("name 1 to 20 machines")
	}
	if strings.TrimSpace(in.Command) == "" {
		return nil, errors.New("the command is empty")
	}
	wait, err := mcpSeconds("wait_seconds", in.WaitSeconds, 30, 55)
	if err != nil {
		return nil, err
	}
	limit, err := mcpSeconds("max_seconds", in.MaxSeconds, 3600, 86400)
	if err != nil {
		return nil, err
	}
	// Every machine is found before anything runs: a wrong name must not leave the command run on half of them.
	machines := make([]map[string]any, len(in.Machines))
	for i, name := range in.Machines {
		if machines[i], err = caller.Machine(ctx, name); err != nil {
			return nil, err
		}
	}
	results := make([]map[string]any, len(machines))
	deadline := time.Now().Add(wait)
	var group sync.WaitGroup
	for i, machine := range machines {
		group.Go(func() {
			name, _ := machine["alias"].(string)
			id, _ := machine["id"].(string)
			run, err := s.start(caller.Workspace, id, in.CWD, limit, mcpShell(machine, in.Command), nil, in.WillInput)
			if err != nil {
				results[i] = map[string]any{"machine": name, "state": "failed", "error": err.Error()}
				return
			}
			run.machine = name
			run.wait(ctx, time.Until(deadline))
			if ctx.Err() != nil { // the agent's client gave up on the call: do not leave the command running unseen
				run.cancel()
				<-run.done
			}
			results[i] = run.report(mcpExecOutput / len(machines))
			if !run.more() {
				return
			}
			handle, err := s.runs.add(run)
			if err != nil {
				run.cancel()
				<-run.done
				results[i]["state"], results[i]["error"] = "stopped", err.Error()
				return
			}
			results[i]["run"] = handle
		})
	}
	group.Wait()
	if len(results) == 1 {
		return results[0], nil
	}
	return map[string]any{"results": results}, nil
}

func (s *mcpServer) execContinue(ctx context.Context, _ *mcpcatalog.Caller, in mcpContinueInput) (any, error) {
	run := s.runs.get(in.Run)
	if run == nil {
		return nil, fmt.Errorf("there is no run %q: it ended and was read, or pb mcp was restarted", in.Run)
	}
	wait, err := mcpSeconds("wait_seconds", in.WaitSeconds, 30, 55)
	if err != nil {
		return nil, err
	}
	if in.Input != "" || in.CloseInput {
		if run.stdin == nil {
			return nil, errors.New("this command's standard input is closed; start it with will_send_input")
		}
		if err := run.send(ctx, in.Input, in.CloseInput); err != nil {
			return nil, err
		}
	}
	if in.Stop {
		run.cancel()
	}
	run.wait(ctx, wait)
	out := run.report(mcpExecOutput)
	if in.Stop && run.finished() {
		out["state"] = "stopped"
		delete(out, "error")
	}
	if run.more() {
		out["run"] = in.Run
	} else {
		s.runs.drop(in.Run)
	}
	return out, nil
}

func mcpSeconds(name string, value, standard, most int) (time.Duration, error) {
	if value == 0 {
		value = standard
	}
	if value < 0 || value > most {
		return 0, fmt.Errorf("%s must be between 1 and %d", name, most)
	}
	return time.Duration(value) * time.Second, nil
}

// remote runs one short command on a machine to its end and returns its output: the file tools.
func (s *mcpServer) remote(ctx context.Context, workspace string, machine map[string]any, argv []string, input io.Reader) ([]byte, error) {
	id, _ := machine["id"].(string)
	run, err := s.start(workspace, id, "", 2*time.Minute, argv, input, false)
	if err != nil {
		return nil, err
	}
	select {
	case <-run.done:
	case <-ctx.Done():
		run.cancel()
		<-run.done
		return nil, ctx.Err()
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	switch {
	case run.failed != "":
		return nil, errors.New(run.failed)
	case run.exit == nil || *run.exit != 0:
		message := strings.TrimSpace(string(run.stderr.data))
		if message == "" {
			message = "the machine could not do it"
		}
		return nil, errors.New(message)
	case run.stdout.dropped > 0:
		return nil, errors.New("the answer is too large")
	}
	return run.stdout.data, nil
}

// pbJSON runs a pb command with --json and returns its answer without the envelope.
func (s *mcpServer) pbJSON(ctx context.Context, workspace string, args ...string) (any, error) {
	command := s.process(ctx, workspace, args...)
	var stdout, stderr mcpOutput
	command.Stdout = mcpWriter(stdout.add)
	command.Stderr = mcpWriter(stderr.add)
	runErr := command.Run()
	var answer any
	if json.Unmarshal(stdout.data, &answer) != nil {
		message := strings.TrimSpace(string(stderr.data))
		if message == "" {
			message = strings.TrimSpace(string(stdout.data))
		}
		if runErr == nil {
			return message, nil
		}
		return nil, fmt.Errorf("pb %s failed: %s", args[0], message)
	}
	if envelope, ok := answer.(map[string]any); ok && envelope["schema_version"] != nil && envelope["ok"] != nil {
		if failure, _ := envelope["error"].(map[string]any); failure != nil {
			return nil, fmt.Errorf("%v", failure["message"])
		}
		answer = envelope["data"]
	}
	var exit *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exit) && !errors.Is(runErr, exec.ErrWaitDelay) {
		return nil, runErr
	}
	return answer, nil
}
