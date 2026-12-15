package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
	"github.com/spf13/cobra"
)

const (
	// mcpMaxOutput bounds what one tool call returns to the agent (and holds in memory).
	mcpMaxOutput = 1 << 20
	// mcpProgressEvery is how often a call that carries a progress token reports that it is still running.
	mcpProgressEvery = 5 * time.Second
)

// mcpCommand declares `pb mcp`: a stdio MCP server inside the CLI. Prior art: Coder runs its MCP server as a CLI
// subcommand over stdio on the CLI's own login (github.com/coder/coder, cli/exp_mcp.go: `coder exp mcp server`);
// Fly serves flyctl commands as tools (github.com/superfly/flyctl, internal/command/mcp/server.go: `fly mcp server`);
// OpenZiti's --read-only flag serves only the tools that change nothing (~/ref/ziti-mcp-server/internal/tools/filter.go).
func mcpCommand() *cobra.Command {
	var readOnly bool
	command := &cobra.Command{
		Use:   "mcp",
		Short: "Serve Paperboat to AI agents as a local MCP server (stdio)",
		Long: `Run a Model Context Protocol server on this process's standard input and output, so an AI agent
(Claude Code, Cursor, Claude Desktop, ...) can use Paperboat: list machines, run commands, send files and manage
previews, tunnels, teams and ENV names. Each tool is one pb command run with --json on this machine's pb login.

Add it to your agent as a stdio server with command "pb" and arguments ["mcp"]. For Claude Code:

  claude mcp add paperboat -- pb mcp

Tools that delete or revoke something are marked destructive: the agent asks you before it runs them and passes
--yes itself once you approve. --read-only serves only the tools that change nothing.

pb mcp serves more tools than the hosted Paperboat MCP server: exec, file send and anything that needs this
machine's runtime or the peer network run only here. Nothing but MCP messages is written to standard output.`,
		Example: "  pb mcp\n  pb mcp --read-only\n  pb --config ~/.config/pb-work.json mcp",
		Args:    commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			var base []string
			for _, name := range []string{"config", "server"} {
				if flag := command.Flags().Lookup(name); flag != nil && flag.Changed {
					base = append(base, "--"+name+"="+flag.Value.String())
				}
			}
			server, err := newMCPServer(base, readOnly)
			if err != nil {
				return err
			}
			if err := server.Run(command.Context(), &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
				return fmt.Errorf("mcp server stopped: %w", err)
			}
			return nil
		},
	}
	command.Flags().BoolVar(&readOnly, "read-only", false, "serve only the tools that change nothing")
	return command
}

// mcpServer runs catalog tools in-process.
type mcpServer struct {
	base []string // root flags `pb mcp` was started with (--config, --server), passed to every call
	// shortcut: one tool call at a time. Commands share package-level state (test seams, update-policy and
	// preference caches), so concurrent in-process runs are unproven; an agent waits on each call anyway. Lift when a
	// command run is shown to be safe in parallel.
	slot chan struct{}
}

// newMCPServer registers every tool of the shared catalog (only the read-only ones with readOnly).
func newMCPServer(base []string, readOnly bool) (*mcp.Server, error) {
	tools, err := mcpcatalog.Tools()
	if err != nil {
		return nil, err
	}
	run := &mcpServer{base: base, slot: make(chan struct{}, 1)}
	server := mcp.NewServer(&mcp.Implementation{Name: "pb", Title: "Paperboat", Version: buildinfo.Version}, &mcp.ServerOptions{
		Instructions: "Paperboat tools: each runs one pb command on the user's machine with their pb login. Tools marked destructive ask the user first; pass yes=true only after they approve.",
	})
	for _, tool := range tools {
		if !readOnly || tool.ReadOnly {
			server.AddTool(tool.MCP(), run.handler(tool))
		}
	}
	return server, nil
}

func (s *mcpServer) handler(tool mcpcatalog.Tool) mcp.ToolHandler {
	return func(ctx context.Context, request *mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
		// The SDK starts handlers on its own goroutines: a panic here would end the whole server.
		defer func() {
			if failure := recover(); failure != nil {
				result, err = mcpToolError(fmt.Sprintf("pb panicked while running %s: %v", tool.Name, failure)), nil
			}
		}()
		arguments, err := tool.Arguments(request.Params.Arguments)
		if err != nil {
			return mcpToolError(err.Error()), nil
		}
		argv, err := mcpCommandLine(tool, arguments)
		if err != nil {
			return mcpToolError(err.Error()), nil
		}
		select {
		case s.slot <- struct{}{}:
			defer func() { <-s.slot }()
		case <-ctx.Done():
			return mcpToolError("canceled before it started"), nil
		}
		ctx, cancel := context.WithTimeout(ctx, time.Duration(tool.TimeoutSeconds)*time.Second)
		defer cancel()
		var stdout, stderr mcpBuffer
		if token := request.Params.GetProgressToken(); token != nil {
			stop := mcpReportProgress(ctx, request.Session, token, &stderr)
			defer stop()
		}
		// An empty reader that is not an *os.File: no command can read the stdin that carries this server's own frames.
		code := runWithInput(ctx, append(append([]string(nil), s.base...), argv...), strings.NewReader(""), &stdout, &stderr, nil)
		return mcpResult(&stdout, &stderr, code, ctx.Err() != nil, tool.TimeoutSeconds), nil
	}
}

// mcpCommandLine turns validated arguments into the pb command line: command path, positional arguments, flags
// (--name=value, so a value is never read as another flag), --json, and the dash arguments after "--". Property
// names are flag names with "_" for "-". Never --yes: the agent passes it as input after the user approved.
func mcpCommandLine(tool mcpcatalog.Tool, arguments map[string]any) ([]string, error) {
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
// command's newest stderr line.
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
					message += ": " + line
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

func mcpToolError(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
}

// mcpResult is the call's output: stdout as text (the CLI's JSON envelope), the parsed object as structured content
// when stdout is exactly one JSON object, IsError when the command failed. pb exec --json prints JSON Lines: those
// stay text.
func mcpResult(stdout, stderr *mcpBuffer, code int, expired bool, timeoutSeconds int) *mcp.CallToolResult {
	text, truncated := stdout.text()
	errText, _ := stderr.text()
	result := &mcp.CallToolResult{IsError: code != 0 || expired}
	if strings.TrimSpace(text) == "" {
		text = strings.TrimSpace(errText)
	}
	if truncated {
		text += fmt.Sprintf("\n[output truncated at %d bytes]", mcpMaxOutput)
	} else {
		var object map[string]any
		decoder := json.NewDecoder(strings.NewReader(text))
		if decoder.Decode(&object) == nil && decoder.Decode(new(json.RawMessage)) == io.EOF {
			result.StructuredContent = object
		}
	}
	if expired {
		text += fmt.Sprintf("\n[stopped: the tool's %d second limit passed or the request was canceled]", timeoutSeconds)
	}
	if strings.TrimSpace(text) == "" {
		text = "(no output)"
	}
	result.Content = []mcp.Content{&mcp.TextContent{Text: text}}
	return result
}
