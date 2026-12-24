package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

// actAsForMCPTest is what the test binary does when a test starts it as the pb process of a tool call (TestMain).
func actAsForMCPTest(mode string) int {
	switch mode {
	case "exec": // `pb exec <machine> --json ... -- argv`: runs argv here and prints the events pb prints
		return actAsRemoteExec(os.Args[slices.Index(os.Args, "--")+1:])
	case "hang": // ignores the interrupt: only a kill ends it
		signal.Ignore(os.Interrupt)
		time.Sleep(time.Hour)
	case "args":
		_ = writeCLIJSON(os.Stdout, map[string]any{"args": os.Args[1:], "target": os.Args[1:]}) // a tool passes on only the fields it knows
	case "refuse":
		fmt.Println(`{"schema_version":"1.0","ok":false,"error":{"code":"x","message":"the machine is offline"}}`)
		return 1
	}
	return 0
}

func actAsRemoteExec(argv []string) int {
	var mu sync.Mutex
	encoder := json.NewEncoder(os.Stdout)
	event := func(fields map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		_ = encoder.Encode(fields)
	}
	stream := func(name string) io.Writer {
		return mcpWriter(func(p []byte) { event(map[string]any{"event": name, "data": append([]byte(nil), p...)}) })
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	event(map[string]any{"event": "started"})
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, stream("stdout"), stream("stderr")
	command.WaitDelay = time.Second
	err := command.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		event(map[string]any{"event": "failed", "error_code": "exec_start_failed", "detail": err.Error()})
		return 125
	}
	event(map[string]any{"event": "exited", "result": map[string]any{"code": command.ProcessState.ExitCode()}})
	return command.ProcessState.ExitCode()
}

// mcpTestServer runs tool calls as this test binary acting as pb, against an API that knows two machines.
func mcpTestServer(t *testing.T, mode string) *mcpServer {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	platform := runtime.GOOS
	s := &mcpServer{executable: executable, env: []string{"PB_TEST_ACT_AS=" + mode}}
	s.caller = mcpcatalog.Caller{Workspace: "personal", About: map[string]any{"this_computer": "m-one"}, CreateTunnel: s.createTunnel,
		API: func(_ context.Context, _ string, r mcpcatalog.Request) (mcpcatalog.Answer, error) {
			if r.Method != http.MethodGet || r.Path != "/v1/machines" {
				return mcpcatalog.Answer{}, &mcpcatalog.Error{Status: 404, Code: "not_found", Message: "no such route"}
			}
			raw, err := json.Marshal(map[string]any{"items": []map[string]any{{"id": "m-one", "alias": "one", "platform": platform, "online": true}, {"id": "m-two", "alias": "two", "platform": platform, "online": true}}})
			return mcpcatalog.Answer{Data: raw}, err
		}}
	t.Cleanup(s.close)
	return s
}

func mcpTestSession(t *testing.T, s *mcpServer, options mcpOptions, client *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	server, err := s.build(options)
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

func mcpTestCall(t *testing.T, session *mcp.ClientSession, name string, arguments map[string]any) (string, bool) {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		t.Fatalf("%s: protocol error (a bad call must be a tool error): %v", name, err)
	}
	return result.Content[0].(*mcp.TextContent).Text, result.IsError
}

func mcpTestAnswer(t *testing.T, session *mcp.ClientSession, name string, arguments map[string]any) map[string]any {
	t.Helper()
	text, failed := mcpTestCall(t, session, name, arguments)
	var out map[string]any
	if failed || json.Unmarshal([]byte(text), &out) != nil {
		t.Fatalf("%s: %s", name, text)
	}
	return out
}

// mcpTestLine is a shell command that prints text, in the shell exec uses on this system.
func mcpTestLine(text string) string {
	if runtime.GOOS == "windows" {
		return "[Console]::Out.WriteLine('" + text + "')"
	}
	return "echo '" + text + "'"
}

func TestMCPExecRunsOnManyMachinesAndReportsTheExitCode(t *testing.T) {
	session := mcpTestSession(t, mcpTestServer(t, "exec"), mcpOptions{}, nil)
	out := mcpTestAnswer(t, session, "exec", map[string]any{"machines": []string{"one", "two"}, "command": mcpTestLine("hello") + "; exit 3", "wait_seconds": 50})
	results := out["results"].([]any)
	if len(results) != 2 {
		t.Fatalf("answer %v", out)
	}
	for _, result := range results {
		result := result.(map[string]any)
		if !strings.Contains(fmt.Sprint(result["stdout"]), "hello") || result["exit_code"] != float64(3) || result["state"] != "ended" || result["run"] != nil {
			t.Errorf("result %v", result)
		}
	}
	if text, failed := mcpTestCall(t, session, "exec", map[string]any{"machines": []string{"one", "nowhere"}, "command": mcpTestLine("x")}); !failed || !strings.Contains(text, "nowhere") {
		t.Errorf("a wrong machine name must stop the call before anything runs: %s", text)
	}
}

// A command that outlasts the call goes on; the agent reads on, sends it input and stops it.
func TestMCPExecContinues(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script is a POSIX one; the process handling is the same code")
	}
	server := mcpTestServer(t, "exec")
	session := mcpTestSession(t, server, mcpOptions{}, nil)
	out := mcpTestAnswer(t, session, "exec", map[string]any{"machines": []string{"one"}, "command": `echo ready; read line; echo "got $line"; sleep 600`, "will_send_input": true, "wait_seconds": 2})
	run := fmt.Sprint(out["run"])
	if out["state"] != "running" || !strings.Contains(fmt.Sprint(out["stdout"]), "ready") || run == "<nil>" {
		t.Fatalf("answer %v", out)
	}
	out = mcpTestAnswer(t, session, "exec_continue", map[string]any{"run": run, "input": "words\n", "wait_seconds": 2})
	if out["state"] != "running" || strings.TrimSpace(fmt.Sprint(out["stdout"])) != "got words" {
		t.Fatalf("answer %v", out)
	}
	out = mcpTestAnswer(t, session, "exec_continue", map[string]any{"run": run, "stop": true, "wait_seconds": 20})
	if out["state"] != "stopped" || out["run"] != nil {
		t.Fatalf("answer %v", out)
	}
	if _, failed := mcpTestCall(t, session, "exec_continue", map[string]any{"run": run}); !failed {
		t.Error("a stopped and read run is still known")
	}
}

// Long output comes in parts, nothing lost, and characters are never split.
func TestMCPOutputInParts(t *testing.T) {
	var o mcpOutput
	o.add([]byte(strings.Repeat("é", 1000)))
	var all []byte
	for len(o.data) > 0 {
		part := o.take(333)
		if !utf8.Valid(part) || len(part) == 0 {
			t.Fatalf("a part of %d bytes splits a character", len(part))
		}
		all = append(all, part...)
	}
	if string(all) != strings.Repeat("é", 1000) {
		t.Error("output was lost")
	}
	o.add(make([]byte, mcpKeepOutput+5))
	if o.dropped != 5 || len(o.data) != mcpKeepOutput {
		t.Errorf("kept %d, dropped %d", len(o.data), o.dropped)
	}
}

// The file tools, on a real file through the shell each system has.
func TestMCPFiles(t *testing.T) {
	session := mcpTestSession(t, mcpTestServer(t, "exec"), mcpOptions{}, nil)
	folder := t.TempDir()
	path := filepath.Join(folder, "it's a $(file); `x`.txt")
	if runtime.GOOS == "windows" {
		path = filepath.Join(folder, "it's a $(file).txt")
	}
	secret := "password=hunter2hunter2"
	content := "first é\n" + secret + "\nlast\n"
	file := func(more map[string]any) map[string]any {
		more["machine"], more["path"] = "one", path
		return more
	}
	mcpTestAnswer(t, session, "file_write", file(map[string]any{"content": content}))
	if got, err := os.ReadFile(path); err != nil || string(got) != content {
		t.Fatalf("wrote %q, %v", got, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	read := mcpTestAnswer(t, session, "file_read", file(map[string]any{}))
	if text := fmt.Sprint(read["content"]); !strings.Contains(text, "first é") || strings.Contains(text, "hunter2") {
		t.Errorf("read %q", text)
	}
	if text, failed := mcpTestCall(t, session, "file_write", file(map[string]any{"content": fmt.Sprint(read["content"])})); !failed {
		t.Errorf("writing back what file_read hid destroyed a secret: %s", text)
	}
	mcpTestAnswer(t, session, "file_edit", file(map[string]any{"old": "last", "new": "end"}))
	mcpTestAnswer(t, session, "file_write", file(map[string]any{"content": "more\n", "append": true}))
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "first é\n"+secret+"\nend\nmore\n" {
		t.Errorf("after the edit %q, %v", got, err)
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 {
		t.Errorf("the file's mode changed: %v %v", info.Mode(), err)
	}
	if text, failed := mcpTestCall(t, session, "file_edit", file(map[string]any{"old": "nowhere", "new": "x"})); !failed || !strings.Contains(text, "does not hold") {
		t.Error(text)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("0123456789é", 5000)), 0o600); err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for offset := any(0); offset != nil; {
		part := mcpTestAnswer(t, session, "file_read", file(map[string]any{"offset": offset}))
		all.WriteString(fmt.Sprint(part["content"]))
		offset = part["next_offset"]
	}
	if all.String() != strings.Repeat("0123456789é", 5000) {
		t.Errorf("a long file came back as %d bytes", all.Len())
	}
	listing := mcpTestAnswer(t, session, "file_read", map[string]any{"machine": "one", "path": folder})
	if !strings.Contains(fmt.Sprint(listing["folder"]), "it's a") {
		t.Errorf("listing %v", listing)
	}
	for _, bad := range []string{"relative.txt", "/a\nb", ""} {
		if _, failed := mcpTestCall(t, session, "file_read", map[string]any{"machine": "one", "path": bad}); !failed {
			t.Errorf("path %q was accepted", bad)
		}
	}
}

// Every choice of tunnel_create reaches pb tunnel create as a flag that command has.
func TestMCPTunnelCreateArgs(t *testing.T) {
	args := mcpTunnelCreateArgs(mcpcatalog.TunnelCreate{Name: "shop", Target: "http://127.0.0.1:3000", Subdomain: "my-shop", Access: "team", ExpiresIn: "24h"})
	command := tunnelCreateCommand()
	if err := command.ParseFlags(args[2:]); err != nil {
		t.Fatal(err)
	}
	got := []string{command.Flags().Arg(0)}
	for _, name := range []string{"from", "subdomain", "team", "ttl", "json"} {
		got = append(got, command.Flag(name).Value.String())
	}
	if strings.Join(got, " ") != "shop http://127.0.0.1:3000 my-shop true 24h0m0s true" {
		t.Errorf("%v gives %v", args, got)
	}
}

// A call that needs approval runs only after the person accepted it, and never through a client that cannot ask.
func TestMCPApproval(t *testing.T) {
	for name, c := range map[string]struct {
		answer string
		runs   bool
	}{"accepted": {"accept", true}, "declined": {"decline", false}, "closed": {"cancel", false}, "cannot ask": {"", false}} {
		t.Run(name, func(t *testing.T) {
			var question string
			var options *mcp.ClientOptions
			if c.answer != "" {
				options = &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					question = r.Params.Message
					return &mcp.ElicitResult{Action: c.answer}, nil
				}}
			}
			session := mcpTestSession(t, mcpTestServer(t, "args"), mcpOptions{}, options)
			text, failed := mcpTestCall(t, session, "tunnel_share", map[string]any{"target": "3000", "access": "public"})
			if ran := strings.Contains(text, "--public"); ran != c.runs || failed == c.runs {
				t.Errorf("answer %q: %s", c.answer, text)
			}
			if c.answer != "" && !strings.Contains(question, "anyone with the link") {
				t.Errorf("the person was asked %q", question)
			}
			// An ID is shown with the name of what it is.
			if _, _ = mcpTestCall(t, session, "exit_node_use", map[string]any{"machine": "m-two"}); c.answer != "" && !strings.Contains(question, `the machine "two" (m-two)`) {
				t.Errorf("the person was asked %q", question)
			}
			// Without widening access nobody is asked.
			question = ""
			if text, failed := mcpTestCall(t, session, "tunnel_share", map[string]any{"target": "3000"}); failed || !strings.Contains(text, "--private") || question != "" {
				t.Errorf("a private tunnel: %s, asked %q", text, question)
			}
		})
	}
}

// An approval cannot be moved to another call, replayed, or used after it expired.
func TestMCPApprovalIsBoundToTheExactCallAndUsedOnce(t *testing.T) {
	approvals := newMCPApprovals()
	call, other := []byte(`{"machine":"studio"}`), []byte(`{"machine":"other"}`)
	state := approvals.issue("machine_revoke", call)
	if approvals.spend(state, "machine_revoke", other) || approvals.spend(state, "tunnel_delete", call) || newMCPApprovals().spend(state, "machine_revoke", call) {
		t.Error("an approval was accepted for another call or by another server")
	}
	if !approvals.spend(state, "machine_revoke", call) || approvals.spend(state, "machine_revoke", call) {
		t.Error("an approval must work exactly once")
	}
	for _, garbage := range []string{"", "not-a-state", state + "A"} {
		if approvals.spend(garbage, "machine_revoke", call) {
			t.Errorf("%q was accepted", garbage)
		}
	}
	issued, nonce := uint64(time.Now().Add(-mcpApprovalWait-time.Minute).Unix()), make([]byte, mcpNonceBytes)
	old := append(binary.BigEndian.AppendUint64(nil, issued), nonce...)
	if approvals.spend(base64.RawURLEncoding.EncodeToString(append(old, approvals.mac(issued, nonce, "machine_revoke", call)...)), "machine_revoke", call) {
		t.Error("an expired approval was accepted")
	}
}

func TestMCPServesWhatItWasStartedWith(t *testing.T) {
	session := mcpTestSession(t, mcpTestServer(t, "args"), mcpOptions{filter: mcpcatalog.Filter{ReadOnly: true}}, nil)
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	size := 0
	for _, tool := range listed.Tools {
		if !tool.Annotations.ReadOnlyHint {
			t.Errorf("--read-only serves %s", tool.Name)
		}
	}
	all, err := mcpTestSession(t, mcpTestServer(t, "args"), mcpOptions{}, nil).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range all.Tools {
		raw, _ := json.Marshal(tool)
		size += len(raw)
	}
	if size > 34<<10 {
		t.Errorf("the tool list takes %d bytes of every agent's context", size)
	}
	t.Logf("%d tools, %d bytes; read-only %d", len(all.Tools), size, len(listed.Tools))
}

// Every call, finished or refused, lands in the activity log with its tool, agent and outcome, and nothing it carried.
func TestMCPReportsEachCallWithoutItsArguments(t *testing.T) {
	server := mcpTestServer(t, "refuse")
	calls := make(chan api.MCPToolCall, 8)
	server.report = func(_ context.Context, call api.MCPToolCall) { calls <- call }
	session := mcpTestSession(t, server, mcpOptions{}, nil)
	mcpTestCall(t, session, "machine_list", nil)
	mcpTestCall(t, session, "machine_revoke", map[string]any{"machine": "secret-name"}) // this client cannot ask: denied
	if text, failed := mcpTestCall(t, session, "diagnose", nil); !failed || !strings.Contains(text, "the machine is offline") {
		t.Errorf("pb's own reason is lost: %s", text)
	}
	outcomes := map[string]string{}
	for range 3 {
		select {
		case call := <-calls:
			outcomes[call.Tool] = call.Outcome
			if call.ClientName != "test" || strings.Contains(fmt.Sprint(call), "secret-name") {
				t.Errorf("report %+v", call)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a call was not reported")
		}
	}
	if outcomes["machine_list"] != "ok" || outcomes["machine_revoke"] != "denied" || outcomes["diagnose"] != "error" {
		t.Errorf("outcomes = %v", outcomes)
	}
}

// A pb process that ignores the interrupt is killed at the call's limit.
func TestMCPStuckProcessIsKilled(t *testing.T) {
	old := mcpStopGrace
	mcpStopGrace = 200 * time.Millisecond
	defer func() { mcpStopGrace = old }()
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := mcpTestServer(t, "hang").pbJSON(ctx, "", "doctor"); err == nil || time.Since(started) > 5*time.Second {
		t.Fatalf("error %v after %s", err, time.Since(started))
	}
}

// Another web page, a rebound name, another program without the token: none gets an answer from the local HTTP mode.
func TestMCPHTTPGuard(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	handler := guardMCPHTTP(token, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	for name, c := range map[string]struct {
		host, origin, authorization string
		want                        int
	}{
		"agent":             {"127.0.0.1:7340", "", "Bearer " + token, 200},
		"ipv6":              {"[::1]:7340", "", "bearer " + token, 200},
		"local page":        {"localhost:7340", "http://localhost:5173", "Bearer " + token, 200},
		"rebound name":      {"evil.example.test:7340", "", "Bearer " + token, 403},
		"loopback in name":  {"127.0.0.1.example.test:7340", "", "Bearer " + token, 403},
		"other page":        {"127.0.0.1:7340", "https://example.test", "Bearer " + token, 403},
		"sandboxed page":    {"127.0.0.1:7340", "null", "Bearer " + token, 403},
		"no token":          {"127.0.0.1:7340", "", "", 401},
		"wrong token":       {"127.0.0.1:7340", "", "Bearer " + token[1:], 401},
		"token as password": {"127.0.0.1:7340", "", "Basic " + token, 401},
	} {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.Host = c.host
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.authorization != "" {
			r.Header.Set("Authorization", c.authorization)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d", name, w.Code, c.want)
		}
	}
	for _, address := range []string{"0.0.0.0:0", ":0", "192.168.1.5:0", "example.test:80", "[::]:0", "127.0.0.1"} {
		if listener, err := listenLoopback(address); err == nil {
			listener.Close()
			t.Errorf("listens on %q", address)
		}
	}
}

// The whole HTTP mode with a real client.
func TestMCPHTTPServes(t *testing.T) {
	server, err := mcpTestServer(t, "args").build(mcpOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	reader, writer := io.Pipe()
	ended := make(chan error, 1)
	go func() { ended <- serveMCPHTTP(ctx, server, "127.0.0.1:0", "", writer) }()
	buffer := make([]byte, 4096)
	n, err := reader.Read(buffer)
	if err != nil {
		t.Fatal(err)
	}
	notice := string(buffer[:n])
	_, rest, _ := strings.Cut(notice, "Paperboat MCP server: ")
	address, rest, _ := strings.Cut(rest, "\n")
	_, rest, _ = strings.Cut(rest, "Bearer ")
	token, _, _ := strings.Cut(rest, "\n")
	client := &http.Client{Transport: mcpTokenTransport(token)}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: address, HTTPClient: client}, nil)
	if err != nil {
		t.Fatalf("connect with the printed address and token: %v\n%s", err, notice)
	}
	if text, failed := mcpTestCall(t, session, "machine_list", nil); failed || !strings.Contains(text, "m-one") {
		t.Error(text)
	}
	_ = session.Close()
	stop()
	select {
	case err := <-ended:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the server did not stop")
	}
}

type mcpTokenTransport string

func (token mcpTokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(token))
	return http.DefaultTransport.RoundTrip(r)
}
