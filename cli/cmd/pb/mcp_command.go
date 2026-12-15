package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
	"github.com/pinksaucepasta/paperboat/shared/telemetry/safe"
	"github.com/spf13/cobra"
)

const (
	// mcpMaxOutput bounds what one tool call returns to the agent (and holds in memory).
	mcpMaxOutput = 1 << 20
	// mcpProgressEvery is how often a call that carries a progress token reports that it is still running.
	mcpProgressEvery = 5 * time.Second
	// mcpApprovalWait is how long the person has to answer an approval request.
	mcpApprovalWait = 10 * time.Minute
	// mcpMaxCalls is how many tool calls run at once. A call waits for a place only as long as its own limit.
	mcpMaxCalls = 4
)

// mcpStopGrace is how long a call past its limit has to stop after an interrupt before it is killed (a variable for tests).
var mcpStopGrace = 5 * time.Second

// mcpOptions choose the tools `pb mcp` serves. Tiers copy tailscale-mcp's --allow-write/--allow-destructive (read is
// the default; ~/ref/tailscale-mcp/crates/tailscale-mcp/src/config.rs); toolsets and tools copy GitHub's MCP server
// --toolsets/--tools and ziti-mcp-server's --tools globs, with read-only winning (~/ref/ziti-mcp-server/internal/tools/filter.go).
type mcpOptions struct {
	readOnly, allowWrite, allowDestructive bool
	toolsets, tools                        []string
}

func (o mcpOptions) maxTier() mcpcatalog.Tier {
	switch {
	case o.readOnly:
		return mcpcatalog.TierRead
	case o.allowDestructive:
		return mcpcatalog.TierRisky
	case o.allowWrite:
		return mcpcatalog.TierWrite
	}
	return mcpcatalog.TierRead
}

// select returns the catalog tools these options serve, or an error naming an unknown toolset or a glob that matches
// no tool (a typo would otherwise serve nothing without saying so).
func (o mcpOptions) selectTools(catalog []mcpcatalog.Tool) ([]mcpcatalog.Tool, error) {
	known := map[string]bool{}
	for _, tool := range catalog {
		known[tool.Toolset] = true
	}
	for _, name := range o.toolsets {
		if !known[name] {
			return nil, fmt.Errorf("unknown toolset %q (toolsets: %s)", name, strings.Join(sortedKeys(known), ", "))
		}
	}
	for _, pattern := range o.tools {
		matched := false
		for _, tool := range catalog {
			ok, err := path.Match(pattern, tool.Name)
			if err != nil {
				return nil, fmt.Errorf("--tools %q is not a valid pattern: %w", pattern, err)
			}
			matched = matched || ok
		}
		if !matched {
			return nil, fmt.Errorf("--tools %q matches no tool", pattern)
		}
	}
	var served []mcpcatalog.Tool
	for _, tool := range catalog {
		if tool.Tier() > o.maxTier() || (len(o.toolsets) > 0 && !slices.Contains(o.toolsets, tool.Toolset)) {
			continue
		}
		if len(o.tools) > 0 && !slices.ContainsFunc(o.tools, func(pattern string) bool { ok, _ := path.Match(pattern, tool.Name); return ok }) {
			continue
		}
		served = append(served, tool)
	}
	return served, nil
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// mcpCommand declares `pb mcp`: a stdio MCP server inside the CLI. Prior art: Coder runs its MCP server as a CLI
// subcommand over stdio on the CLI's own login (github.com/coder/coder, cli/exp_mcp.go: `coder exp mcp server`);
// Fly serves flyctl commands as tools (github.com/superfly/flyctl, internal/command/mcp/server.go: `fly mcp server`).
func mcpCommand() *cobra.Command {
	var options mcpOptions
	command := &cobra.Command{
		Use:   "mcp",
		Short: "Serve Paperboat to AI agents as a local MCP server (stdio)",
		Long: `Run a Model Context Protocol server on this process's standard input and output, so an AI agent
(Claude Code, Cursor, Claude Desktop, ...) can use Paperboat with this machine's pb login. Each tool is one pb
command run with --json.

By default only tools that change nothing are served. --allow-write adds tools that change Paperboat
records (rename, pause, availability). --allow-destructive adds tools that delete or overwrite, run a
program, send local files, expose something publicly or invite a person; each of their calls asks you to
approve it in your MCP client first, and the agent cannot approve it. A client that cannot ask you
(no MCP elicitation) gets those calls refused. --read-only wins over both.

--toolsets and --tools narrow the tools further: toolsets by area (machines, tunnels, ...), tools by name or
glob (tunnel_*).

pb mcp serves more tools than the hosted Paperboat MCP server: exec, file send and anything that needs this
machine's runtime or the peer network run only here. Nothing but MCP messages is written to standard output.`,
		Example: "  pb mcp\n  pb mcp --allow-write --toolsets machines,tunnels\n  pb mcp --allow-destructive --tools 'exec,machine_*'\n  pb --config ~/.config/pb-work.json mcp",
		Args:    commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			var base []string
			for _, name := range []string{"config", "server"} {
				if flag := command.Flags().Lookup(name); flag != nil && flag.Changed {
					base = append(base, "--"+name+"="+flag.Value.String())
				}
			}
			executable, err := os.Executable()
			if err != nil {
				return fmt.Errorf("find this pb program to run tools with: %w", err)
			}
			runner := &mcpServer{base: base, executable: executable}
			var client *api.Client
			var clientOnce sync.Once
			runner.report = func(ctx context.Context, call api.MCPToolCall) {
				clientOnce.Do(func() { client, _ = backendClient(actionContext(command, nil)) })
				if client != nil {
					_ = client.ReportMCPToolCall(ctx, call)
				}
			}
			server, err := newMCPServer(runner, options)
			if err != nil {
				return invocationError(err)
			}
			if err := server.Run(command.Context(), &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
				return fmt.Errorf("mcp server stopped: %w", err)
			}
			return nil
		},
	}
	command.Flags().BoolVar(&options.readOnly, "read-only", false, "serve only the tools that change nothing (wins over --allow-write and --allow-destructive)")
	command.Flags().BoolVar(&options.allowWrite, "allow-write", false, "also serve tools that change Paperboat records without deleting or exposing anything")
	command.Flags().BoolVar(&options.allowDestructive, "allow-destructive", false, "also serve tools that delete, overwrite, run programs, send files or expose things publicly; each call asks you first (implies --allow-write)")
	command.Flags().StringSliceVar(&options.toolsets, "toolsets", nil, "serve only these toolsets (comma-separated, e.g. machines,tunnels)")
	command.Flags().StringSliceVar(&options.tools, "tools", nil, "serve only these tools: names or globs (comma-separated, e.g. exec,tunnel_*)")
	return command
}

// mcpServer runs catalog tools, each as its own pb process. A process per call, not the command in-process: a
// command that ignores its context is still stopped at its limit (interrupt, then kill), calls never wait on each
// other, and no call can read the stdin that carries the MCP frames. Prior art: Teleport runs stdio MCP servers with
// exec.CommandContext, an interrupt and WaitDelay (~/ref/teleport/lib/srv/mcp/stdio.go:208-238); tailscale-mcp runs
// one CLI process per call and kills it at its limit (~/ref/tailscale-mcp/crates/tailscale-cli/src/exec.rs:117-255).
type mcpServer struct {
	base       []string // root flags `pb mcp` was started with (--config, --server), passed to every call
	executable string   // this pb
	env        []string // added to each call's environment (tests)
	takesYes   map[string]bool
	approvals  *mcpApprovals // what the person approved
	calls      chan struct{} // places for running calls
	reports    chan struct{} // places for activity reports in flight
	// report records one finished call in the person's activity log; nil records nothing.
	report func(context.Context, api.MCPToolCall)
}

// newMCPServer registers the catalog tools options select.
func newMCPServer(s *mcpServer, options mcpOptions) (*mcp.Server, error) {
	catalog, err := mcpcatalog.Tools()
	if err != nil {
		return nil, err
	}
	tools, err := options.selectTools(catalog)
	if err != nil {
		return nil, err
	}
	s.approvals = newMCPApprovals()
	s.takesYes = map[string]bool{}
	s.calls = make(chan struct{}, mcpMaxCalls)
	s.reports = make(chan struct{}, mcpMaxCalls)
	root := newRootCommand()
	for _, tool := range tools {
		if command, _, err := root.Find(tool.Command); err == nil && command.Flags().Lookup("yes") != nil {
			s.takesYes[tool.Name] = true
		}
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "pb", Title: "Paperboat", Version: buildinfo.Version}, &mcp.ServerOptions{
		Instructions: "Paperboat tools: each runs one pb command on the person's machine with their pb login. Tools that delete, overwrite, run programs, send files or expose things publicly ask the person to approve every call. Independent read-only tools can be called in parallel.",
	})
	for _, tool := range tools {
		listed := tool.MCP()
		listed.OutputSchema = mcpEnvelopeSchema
		server.AddTool(listed, s.handler(tool))
	}
	return server, nil
}

// mcpEnvelopeSchema is every tool's output: the CLI's JSON envelope (json_output.go cliJSONEnvelope).
var mcpEnvelopeSchema = json.RawMessage(`{"type":"object","required":["schema_version","ok"],"properties":{"schema_version":{"type":"string"},"ok":{"type":"boolean"},"data":{},"error":{"type":"object"}}}`)

func (s *mcpServer) handler(tool mcpcatalog.Tool) mcp.ToolHandler {
	return func(ctx context.Context, request *mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
		started := time.Now()
		outcome := "error" // "" for a call that only asks the person a question: the retry is the call
		defer func() {
			// The SDK starts handlers on its own goroutines: a panic here would end the whole server.
			if failure := recover(); failure != nil {
				result, err = mcpToolError(fmt.Sprintf("pb panicked while running %s: %v", tool.Name, failure)), nil
			}
			if outcome != "" {
				s.reportCall(tool.Name, mcpClientName(request), outcome, time.Since(started))
			}
		}()
		arguments, err := tool.Arguments(request.Params.Arguments)
		if err != nil {
			return mcpToolError(err.Error()), nil
		}
		risky := tool.Tier() == mcpcatalog.TierRisky
		argv, err := mcpCommandLine(tool, arguments, risky && s.takesYes[tool.Name])
		if err != nil {
			return mcpToolError(err.Error()), nil
		}
		if risky {
			if answer := s.approve(request, tool, append(append([]string(nil), s.base...), argv...)); answer != nil {
				outcome = "denied"
				if len(answer.InputRequests) > 0 {
					outcome = ""
				}
				return answer, nil
			}
		}
		ctx, cancel := context.WithTimeout(ctx, time.Duration(tool.TimeoutSeconds)*time.Second)
		defer cancel()
		// A place to run in, waited for no longer than the call's own limit: no call can hold up the others for good.
		select {
		case s.calls <- struct{}{}:
			defer func() { <-s.calls }()
		case <-ctx.Done():
			outcome = "timeout"
			return mcpToolError("too many tool calls are running; this one gave up waiting for a place"), nil
		}
		var stdout, stderr mcpBuffer
		if token := request.Params.GetProgressToken(); token != nil && request.Session != nil {
			stop := mcpReportProgress(ctx, request.Session, token, &stderr)
			defer stop()
		}
		code, runErr := s.run(ctx, append(append([]string(nil), s.base...), argv...), &stdout, &stderr)
		if runErr != nil {
			return mcpToolError(safe.RedactSecrets(fmt.Sprintf("could not run pb %s: %v", strings.Join(tool.Command, " "), runErr))), nil
		}
		expired := ctx.Err() != nil
		switch {
		case expired:
			outcome = "timeout"
		case code == 0:
			outcome = "ok"
		}
		return mcpResult(&stdout, &stderr, code, expired, tool.TimeoutSeconds), nil
	}
}

// run starts this pb with args and returns its exit code. At the deadline the process gets an interrupt (pb cleans
// up, a transfer stops) and, mcpStopGrace later, a kill; output pipes held by anything it started are closed then too.
func (s *mcpServer) run(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	command := exec.CommandContext(ctx, s.executable, args...)
	command.Stdout, command.Stderr = stdout, stderr // Stdin stays nil: the null device, never the MCP frames
	command.Env = append(os.Environ(), s.env...)
	command.Cancel = func() error {
		if runtime.GOOS == "windows" { // no interrupt for another process on Windows
			return command.Process.Kill()
		}
		return command.Process.Signal(os.Interrupt)
	}
	command.WaitDelay = mcpStopGrace
	err := command.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exit):
		return exit.ExitCode(), nil
	case errors.Is(err, exec.ErrWaitDelay): // exited 0 but something it started still held the pipes: the command ran
		return 0, nil
	case ctx.Err() != nil: // stopped at the deadline: the result says so
		return -1, nil
	}
	return 0, err
}

// reportCall records a finished call without ever delaying or failing it: bounded in number, in time, and dropped when
// there is no login or no room.
func (s *mcpServer) reportCall(tool, client, outcome string, took time.Duration) {
	if s.report == nil {
		return
	}
	select {
	case s.reports <- struct{}{}:
	default:
		return
	}
	go func() {
		defer func() { <-s.reports; _ = recover() }()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.report(ctx, api.MCPToolCall{Tool: tool, ClientName: client, Outcome: outcome, DurationMS: took.Milliseconds()})
	}()
}

// mcpApprovalID names the one question a risky call asks the person.
const mcpApprovalID = "approve"

// approve is nil when the person approved this exact call, and otherwise the result to return instead: a refusal, or
// the question for the person. The question is an MCP input request (elicitation): the client shows it to the person and
// retries the call with their answer, on every protocol version (the SDK asks on the server's behalf for older
// clients). The agent behind the client never sees the answer and cannot give it. With no way to ask, the call is
// refused (Teleport's deny by default, ~/ref/teleport/lib/srv/mcp/session.go:172-182), as Tailscale Aperture puts a
// human out of band on every sensitive call (tailscale.com/docs/aperture/mcp-server).
// shortcut: this trusts the MCP client to really ask a person, as every elicitation does; a script that plays the
// client can approve for itself. The hosted server's approval link is for exactly that case.
func (s *mcpServer) approve(request *mcp.CallToolRequest, tool mcpcatalog.Tool, argv []string) *mcp.CallToolResult {
	line := "pb " + mcpShellWords(mcpShownArgv(argv))
	// The agent is not handed a command to run (never with --yes): the person decides whether to run it.
	cannot := func(why string) *mcp.CallToolResult {
		return mcpToolError(fmt.Sprintf("%s needs the person's approval, and %s. Nothing was run. Tell the person what you wanted to do; they can run it themselves:\n  %s", tool.Name, why, line))
	}
	if len(line) > mcpMaxApprovalLine { // a long line is clipped by clients, and what is clipped cannot be approved
		return mcpToolError(fmt.Sprintf("%s needs the person's approval, but the command is too long to show them (over %d bytes). Nothing was run: shorten the arguments.", tool.Name, mcpMaxApprovalLine))
	}
	session := request.Session
	if session == nil {
		return cannot("there is no MCP client to ask")
	}
	if params := session.InitializeParams(); params == nil || params.Capabilities == nil || params.Capabilities.Elicitation == nil {
		return cannot("this MCP client cannot ask you (it does not support MCP elicitation)")
	}
	params := request.Params
	if params.RequestState == "" {
		return &mcp.CallToolResult{
			RequestState: s.approvals.issue(tool.Name, argv),
			InputRequests: mcp.InputRequestMap{mcpApprovalID: &mcp.ElicitParams{
				// What the person must weigh comes first and the (bounded) command last, so clipping never hides the risk.
				Message:         fmt.Sprintf("An AI agent wants to: %s\n%s\nIt would run this on your computer with your Paperboat login:\n\n  %s", tool.Title, mcpRiskSentence(tool), line),
				RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			}},
		}
	}
	if !s.approvals.spend(params.RequestState, tool.Name, argv) {
		return mcpToolError(fmt.Sprintf("the approval for %s does not match this call or has expired: call the tool again", tool.Name))
	}
	if answer, _ := params.InputResponses[mcpApprovalID].(*mcp.ElicitResult); answer == nil || answer.Action != "accept" {
		return mcpToolError(fmt.Sprintf("you did not approve %s: nothing was run", tool.Name))
	}
	return nil
}

// mcpApprovals binds an approval to the exact call it was asked for: the state handed to the client is a keyed hash
// of the tool, its command line, the time and a random nonce (two identical calls get two approvals), valid for
// mcpApprovalWait and for one use.
type mcpApprovals struct {
	key  [32]byte
	mu   sync.Mutex
	used map[string]time.Time
}

func newMCPApprovals() *mcpApprovals {
	approvals := &mcpApprovals{used: map[string]time.Time{}}
	if _, err := rand.Read(approvals.key[:]); err != nil {
		panic(fmt.Errorf("no randomness for the MCP approval key: %w", err))
	}
	return approvals
}

const mcpNonceBytes = 16

func (a *mcpApprovals) mac(issued int64, nonce []byte, tool string, argv []string) []byte {
	mac := hmac.New(sha256.New, a.key[:])
	binary.Write(mac, binary.BigEndian, issued)
	mac.Write(nonce)
	mac.Write([]byte(tool))
	for _, word := range argv {
		mac.Write([]byte{0})
		mac.Write([]byte(word))
	}
	return mac.Sum(nil)
}

func (a *mcpApprovals) issue(tool string, argv []string) string {
	now := time.Now().Unix()
	nonce := make([]byte, mcpNonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		panic(fmt.Errorf("no randomness for an MCP approval: %w", err))
	}
	state := append(binary.BigEndian.AppendUint64(nil, uint64(now)), nonce...)
	return base64.RawURLEncoding.EncodeToString(append(state, a.mac(now, nonce, tool, argv)...))
}

// spend reports whether state was issued for exactly this call, is not expired and was not used before, and uses it up.
func (a *mcpApprovals) spend(state, tool string, argv []string) bool {
	raw, err := base64.RawURLEncoding.DecodeString(state)
	if err != nil || len(raw) != 8+mcpNonceBytes+sha256.Size {
		return false
	}
	issued, nonce := int64(binary.BigEndian.Uint64(raw)), raw[8:8+mcpNonceBytes]
	age := time.Since(time.Unix(issued, 0))
	if age < 0 || age > mcpApprovalWait || !hmac.Equal(raw[8+mcpNonceBytes:], a.mac(issued, nonce, tool, argv)) {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, spent := a.used[state]; spent {
		return false
	}
	for old, at := range a.used { // forget what has expired anyway
		if time.Since(at) > 2*mcpApprovalWait {
			delete(a.used, old)
		}
	}
	a.used[state] = time.Now()
	return true
}

func mcpRiskSentence(tool mcpcatalog.Tool) string {
	switch {
	case tool.Destructive && tool.OpenWorld:
		return "It can delete or overwrite things and reaches beyond Paperboat (runs a program, sends files or exposes something)."
	case tool.Destructive:
		return "It deletes or overwrites something."
	}
	return "It reaches beyond Paperboat: it runs a program, sends local files, exposes something publicly or contacts a person."
}

var mcpPlainWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./~-]+$`)

// mcpMaxApprovalLine bounds the command line shown to the person.
const mcpMaxApprovalLine = 1024

// mcpShownArgv is argv as the person should read it: without the words the server adds (--yes after approval, --json,
// --no-customization), which come before the "--" that starts the program's own arguments.
func mcpShownArgv(argv []string) []string {
	shown := make([]string, 0, len(argv))
	own := true
	for _, word := range argv {
		switch {
		case word == "--":
			own = false
		case own && (word == "--yes" || word == "--json" || word == "--no-customization"):
			continue
		}
		shown = append(shown, word)
	}
	return shown
}

// mcpShellWords renders a command line the person can read and paste: a word with anything but plain characters is
// quoted in ASCII with every control character and look-alike letter escaped, so an argument cannot hide a line
// break, a terminal escape or a spoofed name in the approval request.
func mcpShellWords(words []string) string {
	quoted := make([]string, len(words))
	for i, word := range words {
		if mcpPlainWord.MatchString(word) {
			quoted[i] = word
		} else {
			quoted[i] = strconv.QuoteToASCII(word)
		}
	}
	return strings.Join(quoted, " ")
}

// mcpCommandLine turns validated arguments into the pb command line: command path, positional arguments, flags
// (--name=value, so a value is never read as another flag), --yes when the person approved, --json, and the dash
// arguments after "--". Property names are flag names with "_" for "-".
func mcpCommandLine(tool mcpcatalog.Tool, arguments map[string]any, yes bool) ([]string, error) {
	argv := append([]string(nil), tool.Command...)
	isPositional := map[string]bool{tool.DashArgs: true}
	missing := ""
	for _, name := range tool.Args {
		isPositional[name] = true
		values, present := mcpStrings(arguments[name])
		if !present {
			missing = name
			continue
		}
		if missing != "" {
			return nil, fmt.Errorf("argument %q is required when %q is given", missing, name)
		}
		for _, value := range values {
			if strings.HasPrefix(value, "-") {
				return nil, fmt.Errorf("argument %q must not start with '-'", name)
			}
			argv = append(argv, value)
		}
	}
	names := make([]string, 0, len(arguments))
	for name := range arguments {
		if !isPositional[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		flag := "--" + strings.ReplaceAll(name, "_", "-")
		switch value := arguments[name].(type) {
		case bool:
			argv = append(argv, flag+"="+strconv.FormatBool(value))
		case []any:
			values, _ := mcpStrings(value)
			for _, item := range values {
				argv = append(argv, flag+"="+item)
			}
		default:
			if values, _ := mcpStrings(value); len(values) == 1 {
				argv = append(argv, flag+"="+values[0])
			}
		}
	}
	if yes {
		argv = append(argv, "--yes")
	}
	argv = append(argv, "--json", "--no-customization")
	if tool.DashArgs != "" {
		values, _ := mcpStrings(arguments[tool.DashArgs])
		argv = append(argv, "--")
		argv = append(argv, values...)
	}
	return argv, nil
}

// mcpStrings renders a validated string, number or array-of-those argument as command-line words.
func mcpStrings(value any) (words []string, present bool) {
	switch value := value.(type) {
	case nil:
		return nil, false
	case string:
		return []string{value}, true
	case float64:
		return []string{strconv.FormatFloat(value, 'f', -1, 64)}, true
	case []any:
		for _, item := range value {
			itemWords, _ := mcpStrings(item)
			words = append(words, itemWords...)
		}
		return words, true
	}
	return nil, false
}

// mcpBuffer is an output sink that keeps the first mcpMaxOutput bytes.
type mcpBuffer struct {
	mu        sync.Mutex
	data      bytes.Buffer
	truncated bool
}

func (b *mcpBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	room := mcpMaxOutput - b.data.Len()
	if len(p) > room {
		b.truncated = true
		b.data.Write(p[:room])
		return len(p), nil // a full write: the command must not fail because the agent's view is capped
	}
	return b.data.Write(p)
}

func (b *mcpBuffer) text() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String(), b.truncated
}

// lastLine is the newest non-empty line (progress events of pb send land here).
func (b *mcpBuffer) lastLine() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	tail := bytes.TrimSpace(b.data.Bytes())
	if cut := bytes.LastIndexByte(tail, '\n'); cut >= 0 {
		tail = tail[cut+1:]
	}
	return string(tail)
}

// mcpReportProgress sends a progress notification every mcpProgressEvery until stopped: elapsed seconds and the
// command's newest stderr line, redacted.
func mcpReportProgress(ctx context.Context, session *mcp.ServerSession, token any, stderr *mcpBuffer) (stop func()) {
	done := make(chan struct{})
	finished := make(chan struct{})
	started := time.Now()
	go func() {
		defer close(finished)
		ticker := time.NewTicker(mcpProgressEvery)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				elapsed := time.Since(started).Round(time.Second)
				message := "running for " + elapsed.String()
				if line := stderr.lastLine(); line != "" {
					message += ": " + safe.RedactSecrets(line)
				}
				_ = session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: token, Progress: elapsed.Seconds(), Message: message})
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

// mcpToolError is a failed call's result. Every text that reaches the agent is redacted (tailscale-mcp redacts in its
// error type so no path can skip it: ~/ref/tailscale-mcp/crates/tailscale-mcp/src/error.rs:487-600).
func mcpToolError(message string) *mcp.CallToolResult {
	message = safe.RedactSecrets(message)
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}},
		StructuredContent: map[string]any{"schema_version": "1.0", "ok": false, "error": map[string]any{"message": message}}}
}

// mcpResult is the call's output, redacted: stdout as text (the CLI's JSON envelope) and as structured content when it
// is exactly one JSON envelope, IsError when the command failed. Other output (pb exec --json prints JSON Lines, a
// failure before --json took effect prints to stderr) is wrapped in an envelope so the output schema always holds.
func mcpResult(stdout, stderr *mcpBuffer, code int, expired bool, timeoutSeconds int) *mcp.CallToolResult {
	text, truncated := stdout.text()
	errText, _ := stderr.text()
	failed := code != 0 || expired
	if strings.TrimSpace(text) == "" {
		text = strings.TrimSpace(errText)
	}
	text = safe.RedactSecrets(text)
	var envelope map[string]any
	if !truncated {
		decoder := json.NewDecoder(strings.NewReader(text))
		if decoder.Decode(&envelope) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF || envelope["ok"] == nil {
			envelope = nil
		}
	} else {
		text += fmt.Sprintf("\n[output truncated at %d bytes]", mcpMaxOutput)
	}
	if expired {
		text += fmt.Sprintf("\n[stopped: the tool's %d second limit passed or the request was canceled]", timeoutSeconds)
	}
	if strings.TrimSpace(text) == "" {
		text = "(no output)"
	}
	if envelope == nil || expired {
		envelope = map[string]any{"schema_version": "1.0", "ok": !failed}
		if failed {
			envelope["error"] = map[string]any{"message": text}
		} else {
			envelope["data"] = map[string]any{"text": text}
		}
	}
	return &mcp.CallToolResult{IsError: failed, Content: []mcp.Content{&mcp.TextContent{Text: text}}, StructuredContent: envelope}
}

// mcpClientName is the agent's name as its client gave it (MCP clientInfo), for the activity log.
func mcpClientName(request *mcp.CallToolRequest) string {
	if request == nil || request.Session == nil {
		return ""
	}
	if params := request.Session.InitializeParams(); params != nil && params.ClientInfo != nil {
		return mcpBoundedName(params.ClientInfo.Name)
	}
	return ""
}

func mcpBoundedName(name string) string {
	name = strings.ToValidUTF8(name, "")
	for len(name) > mcpMaxClientName { // cut on a character boundary
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return name
}

// mcpMaxClientName bounds the client's own name, which it chose, before it reaches the activity log.
const mcpMaxClientName = 64
