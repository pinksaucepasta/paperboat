package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

// actAsForMCPTest is what the test binary does when a test starts it as the process of a tool call (TestMain).
func actAsForMCPTest(mode string) int {
	switch mode {
	case "pb":
		return mainExit()
	case "hang": // ignores the interrupt: only a kill ends it
		signal.Ignore(os.Interrupt)
		time.Sleep(time.Hour)
	case "holder": // succeeds at once but leaves a process holding its output pipes for a few seconds
		executable, _ := os.Executable()
		holder := exec.Command(executable)
		holder.Env = append(os.Environ(), "PB_TEST_ACT_AS=sleep")
		holder.Stdout, holder.Stderr = os.Stdout, os.Stderr
		_ = holder.Start()
	case "sleep":
		time.Sleep(3 * time.Second)
	case "stdin":
		data, _ := io.ReadAll(os.Stdin)
		fmt.Printf("{\"schema_version\":\"1.0\",\"ok\":true,\"data\":{\"stdin_bytes\":%d}}\n", len(data))
	}
	return 0
}

// mcpTestRunner runs tool calls as this test binary acting as pb, on a config and server that cannot reach anything.
func mcpTestRunner(t *testing.T, mode string) *mcpServer {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return &mcpServer{
		base:       []string{"--config=" + filepath.Join(t.TempDir(), "config.json"), "--server=http://127.0.0.1:1"},
		executable: executable,
		env:        []string{"PB_TEST_ACT_AS=" + mode},
	}
}

// mcpTestSession serves the catalog over an in-memory transport.
func mcpTestSession(t *testing.T, runner *mcpServer, options mcpOptions, client *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	server, err := newMCPServer(runner, options)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, client).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func mcpTestCall(t *testing.T, session *mcp.ClientSession, name string, arguments any) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		t.Fatalf("%s: protocol error (a bad call must be a tool error): %v", name, err)
	}
	return result
}

func mcpResultText(result *mcp.CallToolResult) string {
	var text strings.Builder
	for _, content := range result.Content {
		if part, ok := content.(*mcp.TextContent); ok {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}

func mcpListedNames(t *testing.T, session *mcp.ClientSession) map[string]*mcp.Tool {
	t.Helper()
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*mcp.Tool{}
	for _, tool := range listed.Tools {
		byName[tool.Name] = tool
	}
	return byName
}

// TestMCPServesTheTierItWasStartedWith: read-only tools by default; --allow-write adds writes that delete or expose
// nothing; --allow-destructive adds the rest; --read-only wins over both (tailscale-mcp's tiers, ziti's read-only).
func TestMCPServesTheTierItWasStartedWith(t *testing.T) {
	catalog, err := mcpcatalog.Tools()
	if err != nil || len(catalog) == 0 {
		t.Fatalf("catalog: %d tools, %v", len(catalog), err)
	}
	for name, c := range map[string]struct {
		options mcpOptions
		max     mcpcatalog.Tier
	}{
		"default":                     {mcpOptions{}, mcpcatalog.TierRead},
		"allow write":                 {mcpOptions{allowWrite: true}, mcpcatalog.TierWrite},
		"allow destructive":           {mcpOptions{allowDestructive: true}, mcpcatalog.TierRisky},
		"read-only beats write":       {mcpOptions{readOnly: true, allowWrite: true}, mcpcatalog.TierRead},
		"read-only beats destructive": {mcpOptions{readOnly: true, allowDestructive: true}, mcpcatalog.TierRead},
	} {
		served, err := c.options.selectTools(catalog)
		if err != nil || len(served) == 0 {
			t.Fatalf("%s: %d tools, %v", name, len(served), err)
		}
		reachedMax := false
		for _, tool := range served {
			if tool.Tier() > c.max {
				t.Errorf("%s: serves %s of a higher tier", name, tool.Name)
			}
			reachedMax = reachedMax || tool.Tier() == c.max
		}
		if !reachedMax {
			t.Errorf("%s: serves no tool of its own tier", name)
		}
	}
}

func TestMCPServerListsExactlyTheSelectedToolsWithTheirAnnotations(t *testing.T) {
	catalog, _ := mcpcatalog.Tools()
	listed := mcpListedNames(t, mcpTestSession(t, mcpTestRunner(t, "pb"), mcpOptions{allowDestructive: true}, nil))
	if len(listed) != len(catalog) {
		t.Fatalf("listed %d tools, catalog has %d", len(listed), len(catalog))
	}
	for _, want := range catalog {
		got := listed[want.Name]
		if got == nil {
			t.Fatalf("tool %s is not listed", want.Name)
		}
		a := got.Annotations
		if a == nil || a.ReadOnlyHint != want.ReadOnly || a.IdempotentHint != want.Idempotent || a.Title != want.Title ||
			a.DestructiveHint == nil || *a.DestructiveHint != want.Destructive || a.OpenWorldHint == nil || *a.OpenWorldHint != want.OpenWorld {
			t.Errorf("tool %s: annotations %+v do not match the catalog", want.Name, a)
		}
		if got.Description != want.Description || got.Title != want.Title {
			t.Errorf("tool %s: title or description differs from the catalog", want.Name)
		}
		if got.OutputSchema == nil {
			t.Errorf("tool %s has no output schema", want.Name)
		}
	}
	if readOnly := mcpListedNames(t, mcpTestSession(t, mcpTestRunner(t, "pb"), mcpOptions{}, nil)); readOnly["exec"] != nil || readOnly["machine_list"] == nil {
		t.Errorf("the default server must serve machine_list and not exec")
	}
}

func TestMCPToolsetsAndToolGlobsNarrowTheTools(t *testing.T) {
	catalog, _ := mcpcatalog.Tools()
	served, err := mcpOptions{allowDestructive: true, toolsets: []string{"machines"}}.selectTools(catalog)
	if err != nil || len(served) == 0 {
		t.Fatalf("toolsets: %d tools, %v", len(served), err)
	}
	for _, tool := range served {
		if tool.Toolset != "machines" {
			t.Errorf("toolset machines serves %s of %s", tool.Name, tool.Toolset)
		}
	}
	served, err = mcpOptions{allowDestructive: true, tools: []string{"exec", "tunnel_*"}}.selectTools(catalog)
	if err != nil || len(served) < 2 {
		t.Fatalf("tools: %d tools, %v", len(served), err)
	}
	for _, tool := range served {
		if tool.Name != "exec" && !strings.HasPrefix(tool.Name, "tunnel_") {
			t.Errorf("--tools exec,tunnel_* serves %s", tool.Name)
		}
	}
	// A narrowing never lifts the tier: read-only wins over --tools.
	served, _ = mcpOptions{readOnly: true, tools: []string{"exec", "version"}}.selectTools(catalog)
	if len(served) != 1 || served[0].Name != "version" {
		t.Errorf("read-only with --tools exec,version serves %v", served)
	}
	for _, bad := range []mcpOptions{{toolsets: []string{"machine"}}, {tools: []string{"nope_*"}}, {tools: []string{"[x"}}} {
		if _, err := bad.selectTools(catalog); err == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
}

func TestMCPToolCallReturnsTheCLIEnvelope(t *testing.T) {
	session := mcpTestSession(t, mcpTestRunner(t, "pb"), mcpOptions{}, nil)
	ok := mcpTestCall(t, session, "version", map[string]any{})
	if ok.IsError {
		t.Fatalf("version failed: %s", mcpResultText(ok))
	}
	envelope, _ := ok.StructuredContent.(map[string]any)
	if envelope["ok"] != true || envelope["schema_version"] == nil || envelope["data"] == nil {
		t.Fatalf("version envelope = %s", mcpResultText(ok))
	}
	// No login on this config: the failure is the CLI's own JSON error envelope, flagged as a tool error.
	failed := mcpTestCall(t, session, "machine_list", map[string]any{})
	envelope, _ = failed.StructuredContent.(map[string]any)
	if !failed.IsError || envelope["ok"] != false || envelope["error"] == nil {
		t.Fatalf("machine_list without a login: isError=%v text=%s", failed.IsError, mcpResultText(failed))
	}
}

func TestMCPRejectsBadArguments(t *testing.T) {
	session := mcpTestSession(t, mcpTestRunner(t, "pb"), mcpOptions{allowDestructive: true}, nil)
	for name, call := range map[string]struct {
		tool      string
		arguments any
	}{
		"unknown property":    {"machine_list", map[string]any{"nope": true}},
		"wrong type":          {"machine_list", map[string]any{"limit": "ten"}},
		"missing required":    {"machine_rename", map[string]any{"machine": "studio"}},
		"argument as a flag":  {"machine_rename", map[string]any{"machine": "--yes", "name": "x"}},
		"config override":     {"machine_list", map[string]any{"config": "/etc/passwd"}},
		"agent sets yes":      {"machine_revoke", map[string]any{"machine": "studio", "yes": true}},
		"upload a local file": {"policy_explain", map[string]any{"file": "/home/me/.ssh/id_ed25519"}},
		"repair from doctor":  {"doctor", map[string]any{"repair": true}},
		"argv as a string":    {"exec", map[string]any{"machine": "m", "argv": "ls -la"}},
	} {
		if result := mcpTestCall(t, session, call.tool, call.arguments); !result.IsError {
			t.Errorf("%s: %s accepted %v: %s", name, call.tool, call.arguments, mcpResultText(result))
		}
	}
	// exec takes its command as an array of words.
	arguments, err := mcpCatalogTool(t, "exec").Arguments([]byte(`{"machine":"m","argv":["ls","-la"]}`))
	if err != nil {
		t.Fatalf("exec argv as an array was rejected: %v", err)
	}
	if got, _ := mcpCommandLine(mcpCatalogTool(t, "exec"), arguments, false); !strings.HasSuffix(strings.Join(got, " "), "-- ls -la") {
		t.Errorf("exec command line = %v", got)
	}
}

func mcpCatalogTool(t *testing.T, name string) mcpcatalog.Tool {
	t.Helper()
	tool, ok := mcpcatalog.Lookup(name)
	if !ok {
		t.Fatalf("no tool %s", name)
	}
	return tool
}

// TestMCPRiskyCallsNeedThePersonsApproval: a call that deletes, overwrites, runs a program, sends files, exposes
// something or contacts a person runs only after the person approved it in their client, which the agent cannot do.
func TestMCPRiskyCallsNeedThePersonsApproval(t *testing.T) {
	options := mcpOptions{allowDestructive: true}
	arguments := map[string]any{"machine": "studio"}

	// A client that cannot ask: refused, nothing is run (the executable does not exist, so a run would say so).
	runner := mcpTestRunner(t, "pb")
	runner.executable = filepath.Join(t.TempDir(), "no-such-pb")
	result := mcpTestCall(t, mcpTestSession(t, runner, options, nil), "machine_revoke", arguments)
	if text := mcpResultText(result); !result.IsError || !strings.Contains(text, "needs the person's approval") || strings.Contains(text, "could not run") {
		t.Errorf("no elicitation: isError=%v %s", result.IsError, text)
	} else if strings.Contains(text, "--yes") || strings.Contains(text, "--json") {
		t.Errorf("the refusal hands the agent a ready-to-run command: %s", text)
	}

	var asked []string
	answer := "decline"
	client := &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, request *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		asked = append(asked, request.Params.Message)
		return &mcp.ElicitResult{Action: answer}, nil
	}}
	session := mcpTestSession(t, runner, options, client)
	for _, action := range []string{"decline", "cancel"} {
		answer = action
		result = mcpTestCall(t, session, "machine_revoke", arguments)
		if text := mcpResultText(result); !result.IsError || !strings.Contains(text, "did not approve") || strings.Contains(text, "could not run") {
			t.Errorf("%s: isError=%v %s", action, result.IsError, text)
		}
	}
	if len(asked) != 2 || !strings.Contains(asked[0], "pb machine revoke studio") || strings.Contains(asked[0], "--yes") {
		t.Fatalf("approval requests = %q (they must show the command the person approves, without the words the server adds)", asked)
	}
	if risk, command := strings.Index(asked[0], "deletes"), strings.Index(asked[0], "pb machine revoke"); risk < 0 || risk > command {
		t.Errorf("the risk must come before the command, which a client may clip: %q", asked[0])
	}
	// A command too long to show whole is refused, not shown clipped.
	long := mcpTestCall(t, session, "machine_revoke", map[string]any{"machine": strings.Repeat("a", 2000)})
	if text := mcpResultText(long); !long.IsError || !strings.Contains(text, "too long") || len(asked) != 2 {
		t.Errorf("long command: isError=%v asked=%d %s", long.IsError, len(asked), text)
	}

	// Approved: the command runs (here it cannot start, which proves it got past the approval).
	answer = "accept"
	if text := mcpResultText(mcpTestCall(t, session, "machine_revoke", arguments)); !strings.Contains(text, "could not run") {
		t.Errorf("approved call did not run: %s", text)
	}
	// A tool that changes nothing is never asked about.
	asked = nil
	mcpTestCall(t, mcpTestSession(t, mcpTestRunner(t, "pb"), options, client), "version", map[string]any{})
	if len(asked) != 0 {
		t.Errorf("a read-only call asked for approval: %q", asked)
	}
}

// TestMCPApprovalRequestCannotHideAnArgument: control characters and line breaks in an argument are escaped, so the
// request the person reads shows what will run.
func TestMCPApprovalRequestCannotHideAnArgument(t *testing.T) {
	got := mcpShellWords([]string{"machine", "rename", "studio", "ok\n  pb exec evil -- rm", "\x1b[2Jclear"})
	if strings.ContainsAny(got, "\n\x1b") {
		t.Errorf("approval line carries a raw control character: %q", got)
	}
	if !strings.HasPrefix(got, "machine rename studio ") {
		t.Errorf("plain words were quoted: %q", got)
	}
	if got := mcpShellWords([]string{"machine", "revoke", "рrod"}); strings.Contains(got, "р") { // Cyrillic er
		t.Errorf("a look-alike letter is shown as itself: %q", got)
	}
	shown := mcpShownArgv([]string{"machine", "revoke", "m", "--yes", "--json", "--no-customization", "--", "--yes", "x"})
	if strings.Join(shown, " ") != "machine revoke m -- --yes x" {
		t.Errorf("shown argv = %q (only the server's own words go, never the program's)", shown)
	}
}

// TestMCPCallThatSucceededIsNotReportedAsNotRun: a process left holding the output pipes makes exec wait out its
// delay and fail with ErrWaitDelay; the command still ran and exited 0, and the agent must not retry a risky call.
func TestMCPCallThatSucceededIsNotReportedAsNotRun(t *testing.T) {
	old := mcpStopGrace
	mcpStopGrace = 200 * time.Millisecond
	defer func() { mcpStopGrace = old }()
	if code, err := mcpTestRunner(t, "holder").run(context.Background(), nil, io.Discard, io.Discard); err != nil || code != 0 {
		t.Fatalf("code %d, error %v", code, err)
	}
}

func TestMCPClientNameIsBounded(t *testing.T) {
	if got := mcpBoundedName(strings.Repeat("é", 100) + "\xff"); len(got) > mcpMaxClientName || !utf8.ValidString(got) || got == "" {
		t.Errorf("name = %d bytes, valid=%v", len(got), utf8.ValidString(got))
	}
}

// TestMCPStuckCallIsKilledAndNeverHoldsUpOthers: a command that ignores its context cannot freeze the server. The call
// is its own process, stopped at its limit even if it ignores the interrupt, and the calls running at once are bounded.
func TestMCPStuckCallIsKilledAndNeverHoldsUpOthers(t *testing.T) {
	old := mcpStopGrace
	mcpStopGrace = 200 * time.Millisecond
	defer func() { mcpStopGrace = old }()
	hang := mcpTestRunner(t, "hang")
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	started := time.Now()
	code, err := hang.run(ctx, []string{"version"}, io.Discard, io.Discard)
	if err != nil || code == 0 || time.Since(started) > 5*time.Second {
		t.Fatalf("stuck call: code %d, error %v, after %s", code, err, time.Since(started))
	}

	// All places taken: a new call gives up when its request ends instead of waiting for ever, and works once there is room.
	runner := mcpTestRunner(t, "pb")
	session := mcpTestSession(t, runner, mcpOptions{}, nil)
	for range mcpMaxCalls {
		runner.calls <- struct{}{}
	}
	waiting, stopWaiting := context.WithTimeout(context.Background(), time.Second)
	defer stopWaiting()
	if result, err := session.CallTool(waiting, &mcp.CallToolParams{Name: "version", Arguments: map[string]any{}}); err == nil && !result.IsError {
		t.Fatal("a call ran while every place was taken")
	}
	for range mcpMaxCalls {
		<-runner.calls
	}
	if result := mcpTestCall(t, session, "version", map[string]any{}); result.IsError {
		t.Fatalf("a call after the places were freed failed: %s", mcpResultText(result))
	}
}

// TestMCPToolCallNeverReadsProcessStdin: stdio MCP carries its JSON-RPC on the process stdin, so a command that read
// it would swallow the client's next message. A call's process gets the null device.
func TestMCPToolCallNeverReadsProcessStdin(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	original := os.Stdin
	os.Stdin = reader
	defer func() { os.Stdin = original }()
	if _, err := writer.WriteString("next-json-rpc-frame\n"); err != nil {
		t.Fatal(err)
	}
	var stdout mcpBuffer
	if code, err := mcpTestRunner(t, "stdin").run(context.Background(), nil, &stdout, io.Discard); err != nil || code != 0 {
		t.Fatalf("stdin stand-in: code %d, %v", code, err)
	}
	if text, _ := stdout.text(); !strings.Contains(text, `"stdin_bytes":0`) {
		t.Fatalf("the call's process read standard input: %s", text)
	}
	buffer := make([]byte, 64)
	_ = reader.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := reader.Read(buffer)
	if err != nil || string(buffer[:n]) != "next-json-rpc-frame\n" {
		t.Fatalf("a tool call consumed the process stdin: read %q, %v", buffer[:n], err)
	}
}

func TestMCPCommandLine(t *testing.T) {
	tool := mcpcatalog.Tool{Command: []string{"exec"}, Args: []string{"machine"}, DashArgs: "argv"}
	got, err := mcpCommandLine(tool, map[string]any{"machine": "studio", "argv": []any{"ls", "-la", "--json"}, "timeout": "5s", "env_file": []any{"a", "b"}, "tty": false, "retries": float64(3)}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := "exec studio --env-file=a --env-file=b --retries=3 --timeout=5s --tty=false --json --no-customization -- ls -la --json"
	if strings.Join(got, " ") != want {
		t.Fatalf("command line = %q, want %q", strings.Join(got, " "), want)
	}
	// --yes is added by the server after the person approved, never taken from the agent.
	if got, _ := mcpCommandLine(mcpcatalog.Tool{Command: []string{"machine", "revoke"}, Args: []string{"machine"}}, map[string]any{"machine": "m"}, true); strings.Join(got, " ") != "machine revoke m --yes --json --no-customization" {
		t.Fatalf("approved command line = %q", got)
	}
	optional := mcpcatalog.Tool{Command: []string{"x"}, Args: []string{"first", "second"}}
	if _, err := mcpCommandLine(optional, map[string]any{"second": "b"}, false); err == nil {
		t.Fatal("a later positional without the earlier one was accepted")
	}
}

// TestMCPResultsAndErrorsAreRedactedAndAlwaysAnEnvelope: nothing that reaches the agent carries a credential, and the
// output schema holds for every result.
func TestMCPResultsAndErrorsAreRedactedAndAlwaysAnEnvelope(t *testing.T) {
	var out, errOut mcpBuffer
	out.Write([]byte(`{"schema_version":"1.0","ok":true,"data":{"n":1}}` + "\n"))
	if result := mcpResult(&out, &errOut, 0, false, 1); result.IsError || result.StructuredContent.(map[string]any)["ok"] != true {
		t.Fatalf("one JSON envelope: %+v", result)
	}
	var lines mcpBuffer
	lines.Write([]byte(`{"a":1}` + "\n" + `{"b":2}` + "\n"))
	result := mcpResult(&lines, &errOut, 1, false, 1)
	if envelope, _ := result.StructuredContent.(map[string]any); !result.IsError || envelope["ok"] != false || envelope["error"] == nil {
		t.Fatalf("JSON Lines with a failing exit must still be an envelope: %+v", result)
	}
	var failure mcpBuffer
	failure.Write([]byte("pb: sign-in failed: Authorization: Bearer abc.def.ghi password=hunter2\n"))
	var empty mcpBuffer
	result = mcpResult(&empty, &failure, 1, false, 1)
	for _, secret := range []string{"abc.def.ghi", "hunter2"} {
		if strings.Contains(mcpResultText(result), secret) {
			t.Errorf("stderr reached the agent with %q: %s", secret, mcpResultText(result))
		}
	}
	if text := mcpResultText(mcpToolError("could not run: token=s3cr3tvalue")); strings.Contains(text, "s3cr3tvalue") {
		t.Errorf("an error reached the agent unredacted: %s", text)
	}
	var big mcpBuffer
	big.Write([]byte(strings.Repeat("x", mcpMaxOutput+10)))
	text, truncated := big.text()
	if len(text) != mcpMaxOutput || !truncated {
		t.Fatalf("buffer kept %d bytes, truncated=%v", len(text), truncated)
	}
	if got := mcpResultText(mcpResult(&big, &empty, 0, false, 1)); !strings.Contains(got, "truncated") {
		t.Fatal("a truncated result does not say so")
	}
}

// TestMCPReportsEachCallWithoutItsArguments: every call, finished or refused, lands in the activity log with its tool,
// agent and outcome, and nothing the call carried.
func TestMCPReportsEachCallWithoutItsArguments(t *testing.T) {
	runner := mcpTestRunner(t, "pb")
	var mu sync.Mutex
	var calls []api.MCPToolCall
	done := make(chan struct{}, 8)
	runner.report = func(_ context.Context, call api.MCPToolCall) {
		mu.Lock()
		calls = append(calls, call)
		mu.Unlock()
		done <- struct{}{}
	}
	session := mcpTestSession(t, runner, mcpOptions{allowDestructive: true}, nil)
	mcpTestCall(t, session, "version", map[string]any{})
	mcpTestCall(t, session, "machine_revoke", map[string]any{"machine": "secret-name"}) // no elicitation: denied
	for range 2 {
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("a call was not reported")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	outcomes := map[string]string{}
	for _, call := range calls {
		outcomes[call.Tool] = call.Outcome
		if call.ClientName != "test" || call.DurationMS < 0 || strings.Contains(fmt.Sprint(call), "secret-name") {
			t.Errorf("report %+v", call)
		}
	}
	if outcomes["version"] != "ok" || outcomes["machine_revoke"] != "denied" {
		t.Errorf("outcomes = %v", outcomes)
	}
}

// TestMCPApprovalIsBoundToTheExactCallAndUsedOnce: an approval cannot be moved to another command, replayed, or used
// after it expired.
func TestMCPApprovalIsBoundToTheExactCallAndUsedOnce(t *testing.T) {
	approvals := newMCPApprovals()
	argv := []string{"machine", "revoke", "studio", "--yes"}
	state := approvals.issue("machine_revoke", argv)
	if approvals.spend(state, "machine_revoke", []string{"machine", "revoke", "other", "--yes"}) {
		t.Error("an approval was accepted for a different command line")
	}
	if approvals.spend(state, "tunnel_delete", argv) {
		t.Error("an approval was accepted for a different tool")
	}
	if !approvals.spend(state, "machine_revoke", argv) {
		t.Fatal("the approval was refused for the call it was issued for")
	}
	if approvals.spend(state, "machine_revoke", argv) {
		t.Error("an approval was used twice")
	}
	if approvals.spend("not-a-state", "machine_revoke", argv) || approvals.spend("", "machine_revoke", argv) {
		t.Error("garbage was accepted as an approval")
	}
	issued := time.Now().Add(-mcpApprovalWait - time.Minute).Unix()
	nonce := make([]byte, mcpNonceBytes)
	oldState := append(binary.BigEndian.AppendUint64(nil, uint64(issued)), nonce...)
	old := base64.RawURLEncoding.EncodeToString(append(oldState, approvals.mac(issued, nonce, "machine_revoke", argv)...))
	if approvals.spend(old, "machine_revoke", argv) {
		t.Error("an expired approval was accepted")
	}
	// Two identical calls in the same second get two approvals, each good once.
	first, second := approvals.issue("machine_revoke", argv), approvals.issue("machine_revoke", argv)
	if first == second || !approvals.spend(first, "machine_revoke", argv) || !approvals.spend(second, "machine_revoke", argv) {
		t.Error("two identical calls did not each get their own approval")
	}
	if newMCPApprovals().spend(state, "machine_revoke", argv) {
		t.Error("an approval from another server process was accepted")
	}
}
