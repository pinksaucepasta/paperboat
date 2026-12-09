package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updateflow"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/spf13/cobra"
)

type testApp struct {
	Writer, ErrWriter io.Writer
}

func newApp() *testApp { return &testApp{} }

func (app *testApp) Run(args []string) error {
	root := newRootCommand()
	if app.Writer != nil {
		root.SetOut(app.Writer)
	}
	if app.ErrWriter != nil {
		root.SetErr(app.ErrWriter)
	}
	if len(args) > 0 {
		args = args[1:]
	}
	root.SetArgs(args)
	return root.ExecuteContext(context.Background())
}

func TestDeliveredTransferKeyCleanupWarningIsBoundedAndPreservesSuccess(t *testing.T) {
	var stderr bytes.Buffer
	writeDeliveredTransferKeyCleanupWarning(&stderr)
	if got := stderr.String(); got != deliveredTransferKeyCleanupWarning {
		t.Fatalf("warning=%q", got)
	}
	if stderr.Len() > 160 || !strings.Contains(stderr.String(), "File delivery completed") || strings.Contains(strings.ToLower(stderr.String()), "transfer failed") {
		t.Fatalf("warning does not preserve delivered state: %q", stderr.String())
	}
}

func TestOpenSSHArgumentsPlacesRemoteCommandAfterDestination(t *testing.T) {
	destination := managedssh.Destination{User: "root", Host: "machine.local.example.test", Port: 2222, Managed: true}
	got := openSSHArguments(destination, []string{"printf ssh-ok"}, true)
	want := []string{
		"-o", "BatchMode=yes",
		"-o", "IdentitiesOnly=yes",
		"-o", "PreferredAuthentications=publickey",
		"-o", "PasswordAuthentication=no",
		"-o", "KbdInteractiveAuthentication=no",
		"-p", "2222", "root@machine.local.example.test", "printf ssh-ok",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("openSSHArguments() = %q, want %q", got, want)
	}
}

// A user other than the one who set pb up gets no managed-key options: OpenSSH authenticates them with
// their own agent, keys or a password prompt, over the same Paperboat transport (never refused by us).
func TestOpenSSHArgumentsLeaveAuthenticationToOpenSSHForAnotherUser(t *testing.T) {
	destination := managedssh.Destination{User: "bob", Host: "machine.local.example.test", Port: 22}
	got := openSSHArguments(destination, []string{"id"}, true)
	want := []string{"bob@machine.local.example.test", "id"}
	if !slices.Equal(got, want) {
		t.Fatalf("openSSHArguments() = %q, want %q", got, want)
	}
}

func TestResolveSSHRequestedUser(t *testing.T) {
	for _, test := range []struct{ target, flag, want string }{
		{target: "root", want: "root"},
		{flag: "deploy", want: "deploy"},
		{target: "root", flag: "root", want: "root"},
	} {
		got, err := resolveSSHRequestedUser(test.target, test.flag)
		if err != nil || got != test.want {
			t.Fatalf("resolveSSHRequestedUser(%q, %q) = %q, %v", test.target, test.flag, got, err)
		}
	}
	if _, err := resolveSSHRequestedUser("root", "deploy"); !errors.Is(err, managedssh.ErrSSHUsernameConflict) {
		t.Fatalf("conflict error = %v", err)
	}
	if _, err := resolveSSHRequestedUser("", `bad"user`); !errors.Is(err, managedssh.ErrSSHUsernameInvalid) {
		t.Fatalf("invalid username error = %v", err)
	}
}

func TestPingCommandAndOutputContract(t *testing.T) {
	command, _, err := newRootCommand().Find([]string{"ping"})
	if err != nil {
		t.Fatal(err)
	}
	if command.Use != "ping <machine>" || command.Flags().Lookup("count") == nil || command.Flags().Lookup("timeout") == nil || command.Flags().Lookup("json") == nil {
		t.Fatalf("unexpected ping command contract: %q", command.Use)
	}
	for _, path := range []string{"direct", "peer_relay", "regional_relay", "unknown"} {
		if got := pingPath(path); got != path {
			t.Fatalf("pingPath(%q)=%q", path, got)
		}
	}
	report := pingReport{Schema: "paperboat.ping/v1", MachineID: "machine_01", MachineName: "workstation", Sent: 1, Received: 1, Samples: []pingSample{{Sequence: 1, Path: "regional_relay", RTTMS: 12.5}}}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"candidate", "endpoint", "address", "fingerprint", "credential", "token"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("ping JSON exposed forbidden field category %q: %s", forbidden, encoded)
		}
	}
}

func TestUpdateCommandContract(t *testing.T) {
	root := newRootCommand()
	command, _, err := root.Find([]string{"update"})
	if err != nil || command == nil {
		t.Fatalf("find update: %v", err)
	}
	if command.Use != "update" || command.Flags().Lookup("json") == nil {
		t.Fatalf("unexpected update command contract: %q", command.Use)
	}
	for _, path := range [][]string{{"update", "check"}, {"update", "status"}} {
		child, _, childErr := root.Find(path)
		if childErr != nil || child == nil || child.Flags().Lookup("json") == nil {
			t.Fatalf("find %v: command=%v error=%v", path, child, childErr)
		}
	}
}

// progressBuffer is a bytes.Buffer that the progress goroutine and the test can use together.
type progressBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *progressBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}

func (b *progressBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}

func TestReadLocalDaemonSnapshotIsReadOnly(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("local API transport is platform-specific")
	}
	root := commandRuntimeTestRoot(t)
	if runtime.GOOS != "windows" {
		home, runtimeRoot := filepath.Join(root, "home"), filepath.Join(root, "runtime")
		for _, directory := range []string{home, runtimeRoot} {
			if err := os.MkdirAll(directory, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("HOME", home)
		t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
		t.Setenv("XDG_RUNTIME_DIR", runtimeRoot)
		t.Setenv("TMPDIR", runtimeRoot)
	}
	paths, err := hostDependenciesOf(t.Context()).daemonPaths()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	store, err := localapi.NewSnapshotStore(&localapi.Snapshot{Schema: localapi.SnapshotSchemaV1, Generation: 1, ObservedAt: now, DaemonState: "ready", DaemonVersion: "daemon-build"})
	if err != nil {
		t.Fatal(err)
	}
	serverConfig, err := commandLocalAPIServerConfig(paths.SocketPath, store)
	if err != nil {
		t.Fatal(err)
	}
	server, err := localapi.NewServer(serverConfig)
	if err != nil {
		t.Fatal(err)
	}
	serverCtx, cancelServer := context.WithCancel(context.Background())
	defer cancelServer()
	done := make(chan error, 1)
	go func() { done <- server.Run(serverCtx) }()
	waitForCommandSocket(t, paths.SocketPath)

	installCalls := 0
	probeCtx := withInstallDependencies(t.Context(), func(d *installDependencies) {
		d.installService = func(context.Context, string, string, string) error {
			installCalls++
			return errors.New("unexpected daemon installation")
		}
	})
	snapshot, err := readLocalDaemonSnapshot(probeCtx)
	if err != nil || snapshot.DaemonVersion != "daemon-build" || snapshot.DaemonState != "ready" {
		t.Fatalf("snapshot=%+v err=%v", snapshot, err)
	}
	if installCalls != 0 {
		t.Fatalf("read-only probe invoked installer %d times", installCalls)
	}
	cancelServer()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("server err=%v", err)
	}
}

func TestSignedUpdateAvailableNeverOffersDowngrade(t *testing.T) {
	for _, test := range []struct {
		installed string
		latest    string
		want      bool
	}{
		{installed: "2026.08.22.28", latest: "2026.08.22.29", want: true},
		{installed: "2026.08.22.28", latest: "2026.08.22.28", want: false},
		{installed: "2026.08.22.28", latest: "2026.08.22.25", want: false},
		{installed: "2026.08.22.28", latest: "", want: false},
	} {
		got, err := signedUpdateAvailable(test.installed, test.latest)
		if err != nil {
			t.Fatalf("signedUpdateAvailable(%q, %q): %v", test.installed, test.latest, err)
		}
		if got != test.want {
			t.Fatalf("signedUpdateAvailable(%q, %q) = %t, want %t", test.installed, test.latest, got, test.want)
		}
	}
	if _, err := signedUpdateAvailable("2026.08.22.28", "latest"); err == nil {
		t.Fatal("malformed signed version was accepted")
	}
}

// Without a Paperboat service to ask, `pb update` fails; it never installs by itself.
func TestUpdateRequiresTheService(t *testing.T) {
	oldVersion := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = oldVersion })
	buildinfo.Version = "2026.08.18.1"
	ctx := t.Context()
	command, _, err := newRootCommand().Find([]string{"update"})
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	command.SetContext(ctx)
	command.SetOut(&output)
	command.SetErr(&output)
	if err := actionUpdate(command, nil); err == nil {
		t.Fatalf("pb update without the service succeeded, output=%q", output.String())
	}
}

func TestDoctorCommandAndOutputContract(t *testing.T) {
	command, _, err := newRootCommand().Find([]string{"doctor"})
	if err != nil {
		t.Fatal(err)
	}
	if command.Use != "doctor [machine]" || command.Flags().Lookup("json") == nil {
		t.Fatalf("unexpected doctor command contract: %q", command.Use)
	}
	report := doctorpkg.Report{
		Schema: doctorpkg.SchemaV1, CorrelationID: "pb-doctor-0123456789abcdef", CheckedAt: time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC), Overall: "degraded", NeedsAction: true,
		Machine: &doctorpkg.Machine{ID: "machine_01", Alias: "Studio"},
		Checks: []doctorpkg.Check{
			{Category: "transport", Code: "selected_path", Status: doctorpkg.StatusWarning, Summary: "The active Paperboat path uses a regional relay.", Recovery: "Direct connectivity is retried automatically."},
			{Category: "network", Code: "udp_ipv4", Status: doctorpkg.StatusPass, Summary: "IPv4 UDP sockets are available."},
		},
	}
	if err := report.Validate(); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	writeDoctorReport(&output, report)
	for _, expected := range []string{"! 1 problem needs your attention", "! Machines       The active Paperboat path uses a regional relay.", "→ Direct connectivity is retried automatically."} {
		if !strings.Contains(output.String(), expected) {
			t.Fatalf("doctor output %q does not contain %q", output.String(), expected)
		}
	}
	for _, internal := range []string{"selected_path", "machine_01", "pb-doctor-0123456789abcdef"} {
		if strings.Contains(output.String(), internal) {
			t.Fatalf("default doctor output shows the internal %q: %s", internal, output.String())
		}
	}
	output.Reset()
	renderDoctorReport(&output, report, doctorRenderOptions{verbose: true})
	for _, expected := range []string{"Machine: Studio (machine_01)", "selected_path", "udp_ipv4", "Support reference: pb-doctor-0123456789abcdef"} {
		if !strings.Contains(output.String(), expected) {
			t.Fatalf("verbose doctor output %q does not contain %q", output.String(), expected)
		}
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"candidate", "endpoint", "fingerprint", "credential", "authorization", "token", "192.0.2."} {
		if strings.Contains(strings.ToLower(string(encoded)), forbidden) {
			t.Fatalf("doctor JSON exposed forbidden field category %q: %s", forbidden, encoded)
		}
	}
}

func TestDoctorMachineProbesReportReadinessWithoutSensitiveDetails(t *testing.T) {
	machine := localapi.MachineStatus{ID: "machine_1", Alias: "Studio", Eligible: true, RuntimeState: "ready", SelectedPath: "wss", RelayRegion: "bom", SSHReadiness: "degraded", NATMappingIPv4: "endpoint_independent", NATMappingIPv6: "destination_dependent", CaptivePortal: "suspected", PMTU: "standard", RouterProtocol: "pcp", RouterMapping: "verified", MappingLifetime: "30s_to_2m", UpdateHealth: "healthy"}
	probes := doctorMachineProbes(machine)
	checks := make(map[string]doctorpkg.Check, len(probes))
	for _, probe := range probes {
		checks[probe.Code] = probe.Run(context.Background())
	}
	if checks["machine_runtime"].Status != doctorpkg.StatusPass || checks["selected_path"].Status != doctorpkg.StatusWarning || checks["ssh_readiness"].Status != doctorpkg.StatusWarning || checks["nat_mapping_ipv4"].Status != doctorpkg.StatusPass || checks["nat_mapping_ipv6"].Status != doctorpkg.StatusPass || checks["captive_portal"].Status != doctorpkg.StatusWarning || checks["path_mtu"].Status != doctorpkg.StatusPass || checks["router_protocol"].Status != doctorpkg.StatusPass || checks["router_mapping"].Status != doctorpkg.StatusPass || checks["mapping_lifetime"].Status != doctorpkg.StatusPass || checks["update_health"].Status != doctorpkg.StatusPass {
		t.Fatalf("checks=%#v", checks)
	}
	encoded, _ := json.Marshal(checks)
	if strings.Contains(string(encoded), "bom") {
		t.Fatalf("machine probes leaked relay detail outside the typed report: %s", encoded)
	}
}

func TestDoctorRouterProtocolCheckUsesOnlyBoundedCategories(t *testing.T) {
	for value, want := range map[string]string{
		"pcp": doctorpkg.StatusPass, "nat_pmp": doctorpkg.StatusPass, "upnp": doctorpkg.StatusPass,
		"none": doctorpkg.StatusUnavailable, "unknown": doctorpkg.StatusUnavailable,
	} {
		check := doctorRouterProtocolCheck(value)
		if check.Status != want || check.Code != "router_protocol" {
			t.Fatalf("value=%q check=%#v", value, check)
		}
		encoded, _ := json.Marshal(check)
		for _, forbidden := range []string{"192.0.2.1", "gateway address", "stun:", "external port", "machine"} {
			if strings.Contains(strings.ToLower(string(encoded)), forbidden) {
				t.Fatalf("value=%q leaked %q: %s", value, forbidden, encoded)
			}
		}
	}
}

func TestDoctorRouterMappingCheckUsesOnlyBoundedCategories(t *testing.T) {
	want := map[string]string{
		"verified":    doctorpkg.StatusPass,
		"unreachable": doctorpkg.StatusWarning,
		"untrusted":   doctorpkg.StatusUnavailable,
		"unavailable": doctorpkg.StatusUnavailable,
		"unknown":     doctorpkg.StatusUnavailable,
	}
	for value, status := range want {
		check := doctorRouterMappingCheck(value)
		if check.Status != status || check.Code != "router_mapping" {
			t.Fatalf("value=%q check=%#v", value, check)
		}
		encoded, _ := json.Marshal(check)
		for _, forbidden := range []string{"192.0.2.1", "stun:", "gateway", "pcp", "upnp", "nat-pmp"} {
			if strings.Contains(strings.ToLower(string(encoded)), forbidden) {
				t.Fatalf("value=%q leaked %q: %s", value, forbidden, encoded)
			}
		}
	}
}

func TestDoctorMappingLifetimeCheckUsesConservativeBuckets(t *testing.T) {
	for value, want := range map[string]string{
		"over_10m":  doctorpkg.StatusPass,
		"2m_to_10m": doctorpkg.StatusPass,
		"30s_to_2m": doctorpkg.StatusPass,
		"under_30s": doctorpkg.StatusWarning,
		"unknown":   doctorpkg.StatusUnavailable,
	} {
		check := doctorMappingLifetimeCheck(value)
		if check.Status != want || check.Code != "mapping_lifetime" {
			t.Fatalf("value=%q check=%#v", value, check)
		}
	}
}

func TestDoctorNativeReachabilityUsesObservedPath(t *testing.T) {
	for _, sample := range []struct {
		path   string
		status string
	}{
		{"direct", doctorpkg.StatusPass},
		{"peer_relay", doctorpkg.StatusPass}, // a relayed connection works: nothing to fix
		{"regional_relay", doctorpkg.StatusPass},
		{"unknown", doctorpkg.StatusPass},
	} {
		check := doctorPeerCheck(tunnel.NativeProbe{Path: sample.path, RTT: 8 * time.Millisecond})
		if check.Status != sample.status || check.SelectedPath != sample.path {
			t.Fatalf("path=%q check=%#v", sample.path, check)
		}
		if err := check.Validate(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDoctorNativeReachabilityHonorsFailureAndCancellation(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		parent context.Context
		load   func(context.Context) (tunnel.NativeProbe, error)
		status string
	}{
		{"success", context.Background(), func(context.Context) (tunnel.NativeProbe, error) { return tunnel.NativeProbe{Path: "direct"}, nil }, doctorpkg.StatusPass},
		{"failure", context.Background(), func(context.Context) (tunnel.NativeProbe, error) { return tunnel.NativeProbe{}, errors.New("offline") }, doctorpkg.StatusFail},
		{"canceled", canceledContext(), func(ctx context.Context) (tunnel.NativeProbe, error) { return tunnel.NativeProbe{}, ctx.Err() }, doctorpkg.StatusUnavailable},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			probes := doctorNativeReachabilityProbe(scenario.parent, time.Second, scenario.load)
			if len(probes) != 1 {
				t.Fatalf("probes=%d", len(probes))
			}
			check := probes[0].Run(context.Background())
			if check.Status != scenario.status || check.Code != "peer_reachability" {
				t.Fatalf("check=%#v", check)
			}
		})
	}
}

func TestDoctorNativeProbeHonorsRunnerDeadlineAndRecordsOriginalCause(t *testing.T) {
	restore := errorreport.Install(nil)
	defer restore()
	reference := supportref.New()
	ctx, cancel := context.WithTimeout(supportref.WithContext(t.Context(), reference), 20*time.Millisecond)
	defer cancel()
	var fault errorreport.Fault
	restoreObserver := errorreport.InstallFaultObserver(func(_ context.Context, observed errorreport.Fault) { fault = observed })
	defer restoreObserver()
	probe := doctorNativeReachabilityProbe(context.Background(), time.Second, func(loadCtx context.Context) (tunnel.NativeProbe, error) {
		<-loadCtx.Done()
		return tunnel.NativeProbe{}, loadCtx.Err()
	})[0]
	started := time.Now()
	check := probe.Run(ctx)
	if time.Since(started) > 500*time.Millisecond || check.Status != doctorpkg.StatusFail || !strings.Contains(check.Summary, "in time") || fault.Cause != "deadline_exceeded" || fault.Stage != "peer_connect" || fault.SupportReference != reference {
		t.Fatalf("probe lost deadline or diagnostic evidence: check=%#v fault=%#v", check, fault)
	}
}

func canceledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestActionBridgeCarriesCobraFlagValues(t *testing.T) {
	called := false
	inspect := &cobra.Command{Use: "inspect", Args: commandArgs(cobra.NoArgs), RunE: actionRun(func(ctx *command.Context) error {
		called = true
		if ctx.String("recovery-key") != "fixture-key" || !ctx.Bool("json") || ctx.String("hours") != "3.5" {
			t.Fatalf("action values: recovery-key=%q json=%t hours=%q", ctx.String("recovery-key"), ctx.Bool("json"), ctx.String("hours"))
		}
		return nil
	})}
	inspect.Flags().String("recovery-key", "", "key file")
	inspect.Flags().Bool("json", false, "JSON output")
	inspect.Flags().Float64("hours", 0, "hours")
	tree := &cobra.Command{Use: "fixture"}
	tree.AddCommand(inspect)
	tree.SetOut(io.Discard)
	tree.SetErr(io.Discard)
	tree.SetArgs([]string{"inspect", "--recovery-key", "fixture-key", "--json", "--hours", "3.5"})
	if err := tree.ExecuteContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("action was not called")
	}
}

// groupActionTestCommand is a command group with one child's behaviour replaced,
// to observe the flag values that reach it.
func groupActionTestCommand(t *testing.T, group *cobra.Command, childName string, action command.Action) *cobra.Command {
	t.Helper()
	child, _, err := group.Find([]string{childName})
	if err != nil || child == group {
		t.Fatalf("%s subcommand %q not found: %v", group.Name(), childName, err)
	}
	child.RunE = actionRun(action)
	return group
}

func TestGroupsExecuteDeclaredFlagsIntoActions(t *testing.T) {
	tests := []struct {
		name        string
		source      func() *cobra.Command
		child       string
		args        []string
		wantStrings map[string]string
		wantBools   map[string]bool
	}{
		{name: "auth login json", source: authCobraCommand, child: "login", args: []string{"login", "--json"}, wantBools: map[string]bool{"json": true}},
		{name: "auth status json", source: authCobraCommand, child: "status", args: []string{"status", "--json"}, wantBools: map[string]bool{"json": true}},
		{name: "config show json", source: configCobraCommand, child: "show", args: []string{"show", "--json"}, wantBools: map[string]bool{"json": true}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			called := false
			tree := groupActionTestCommand(t, test.source(), test.child, func(ctx *command.Context) error {
				called = true
				for name, want := range test.wantStrings {
					if got := ctx.String(name); got != want {
						t.Fatalf("%s=%q, want %q", name, got, want)
					}
				}
				for name, want := range test.wantBools {
					if got := ctx.Bool(name); got != want {
						t.Fatalf("%s=%t, want %t", name, got, want)
					}
				}
				return nil
			})
			tree.SetOut(io.Discard)
			tree.SetErr(io.Discard)
			tree.SetArgs(test.args)
			if err := tree.ExecuteContext(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !called {
				t.Fatal("action was not called")
			}
		})
	}
}

// F14-09/C216: an unreadable --from source is refused with what is wrong and what to run, before any request is made, not
// with the generic "could not finish the command".
func TestUpdateRefusesAnUnreadableSourceWithAClearMessage(t *testing.T) {
	run := func(args ...string) error {
		command, _, err := newRootCommand().Find([]string{"update"})
		if err != nil {
			t.Fatal(err)
		}
		for index := 0; index+1 < len(args); index += 2 {
			if err := command.Flags().Set(args[index], args[index+1]); err != nil {
				t.Fatal(err)
			}
		}
		command.SetContext(context.Background())
		command.SetOut(&bytes.Buffer{})
		command.SetErr(&bytes.Buffer{})
		return actionUpdate(command, nil)
	}
	// --json carries a stable code and the usage category for each refusal.
	assertJSON := func(err error, code string) {
		t.Helper()
		var output bytes.Buffer
		if writeErr := writeCLIJSONError(&output, err); writeErr != nil {
			t.Fatal(writeErr)
		}
		assertCLIJSONFailure(t, output.Bytes(), code, "usage")
	}
	var rejection commandRejection
	missing := filepath.Join(t.TempDir(), "missing-update")
	err := run("from", missing)
	if !errors.As(err, &rejection) || rejection.reason != commandRejectUpdateSource || !strings.Contains(err.Error(), "--from takes the path") || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Fatalf("an unreadable source: %v", err)
	}
	assertJSON(err, "update_source_unreadable")
	if message := userFacingError(err); !strings.Contains(message, "--from takes the path") || strings.Contains(message, "HTTPS") {
		t.Fatalf("an unreadable source reaches the user as %q", message)
	}
	// The service opens a local file only: a URL is refused here, before anything is asked of it.
	if err := run("from", "https://example.test/pb"); err == nil || !strings.Contains(err.Error(), "download it first") {
		t.Fatalf("a URL: %v", err)
	}
}

// C217 on Windows: a release with no build for this platform is named, not "could not finish the command".
func TestUpdateCheckAndBundleNameAnUnpublishedPlatform(t *testing.T) {
	err := releaseCheckError(bootstrap.ErrReleasePlatformUnpublished)
	message := userFacingError(err)
	if !strings.Contains(message, "no build for this platform ("+runtime.GOOS+"/"+runtime.GOARCH+")") || strings.Contains(message, "could not finish") {
		t.Fatalf("an unpublished platform reaches the user as %q", message)
	}
	var output bytes.Buffer
	if writeErr := writeCLIJSONError(&output, err); writeErr != nil || !strings.Contains(output.String(), `"update_platform_unpublished"`) {
		t.Fatalf("json: %s %v", output.String(), writeErr)
	}
	if other := errors.New("x"); releaseCheckError(other) != other {
		t.Fatal("other export errors must pass through unchanged")
	}
}

// Canary update 11-26: during the 10-minute stability window `pb update` and `pb update status` said only
// "pending"; they now say the update is finishing its health check and roughly how long is left.
func TestActivationFinishingTextSaysTimeLeft(t *testing.T) {
	now := time.Date(2026, 11, 26, 8, 44, 0, 0, time.UTC)
	for _, c := range []struct {
		deadline time.Time
		want     string
	}{
		{time.Time{}, "(up to 10 minutes)"},
		{now.Add(6*time.Minute + 10*time.Second), "(about 7 minutes left)"},
		{now.Add(30 * time.Second), "(about a minute left)"},
		{now.Add(-time.Minute), "(about a minute left)"},
	} {
		if got := activationFinishingText(c.deadline, now); !strings.HasPrefix(got, "installed, verifying the new version ") || !strings.HasSuffix(got, c.want) {
			t.Fatalf("deadline %v: %q", c.deadline, got)
		}
	}
}

// A rolled-back update says which version failed, where and when, and offers the retry (canary
// 2026-11-26: status said only "failed (drain_failed)", update_available was false, doctor was green).
func TestDoctorUpdateActivationPendingSaysFinishing(t *testing.T) {
	now := time.Date(2026, 11, 26, 8, 44, 0, 0, time.UTC)
	check := doctorUpdateActivationPending("2026.11.30.2", now.Add(5*time.Minute), now)
	if check.Status != doctorpkg.StatusPending || check.Summary != "Update 2026.11.30.2 installed, verifying the new version until "+now.Add(5*time.Minute).Local().Format("15:04")+" (about 5 minutes left)." || check.Validate() != nil {
		t.Fatalf("%+v validate=%v", check, check.Validate())
	}
	if unnamed := doctorUpdateActivationPending("", now.Add(5*time.Minute), now); unnamed.Summary != "An update is installed, verifying the new version until "+now.Add(5*time.Minute).Local().Format("15:04")+" (about 5 minutes left)." {
		t.Fatalf("%+v", unnamed)
	}
}

func TestRolledBackUpdateIsReported(t *testing.T) {
	at := time.Date(2026, 11, 26, 10, 28, 3, 0, time.UTC)
	state := workerupdate.TransactionState{Stage: updateflow.StageIdle, ActiveVersion: "2026.11.26.4", Failure: updateflow.FailureCandidate,
		FailedVersion: "2026.11.26.6", FailedStep: "participant", FailedReason: "daemon_state", UpdatedAt: at}
	want := "Last update to 2026.11.26.6 failed at participant (daemon_state) and was rolled back at " + at.Local().Format(time.RFC3339) + "; run `pb update` to retry."
	check := doctorUpdateRolledBack(string(state.Failure), state, "")
	if check.Status != doctorpkg.StatusWarning || check.Summary != want || check.Validate() != nil {
		t.Fatalf("%+v validate=%v", check, check.Validate())
	}
}
