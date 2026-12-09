package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// The five states of the pb doctor review (2026-11-30), as the user sees them.
func renderedDoctorState(t *testing.T, relay string, checks ...doctorpkg.Check) string {
	t.Helper()
	slices.SortFunc(checks, func(a, b doctorpkg.Check) int { return strings.Compare(a.Code, b.Code) })
	doctorOneCauseEach(checks)
	report := doctorpkg.Report{Schema: doctorpkg.SchemaV1, CorrelationID: "support_0123456789abcdef", CheckedAt: time.Date(2026, 11, 30, 12, 4, 31, 0, time.UTC),
		Checks: checks, Version: "2026.11.30.1", OS: "linux", Arch: "amd64", Server: "api.paperboat.test", DurationMS: 3720}
	if relay != "" {
		report.HomeRelay = &doctorpkg.HomeRelay{Region: relay}
	}
	report.Finish()
	if err := report.Validate(); err != nil {
		t.Fatalf("invalid report: %v: %+v", err, report)
	}
	var output bytes.Buffer
	renderDoctorReport(&output, report, doctorRenderOptions{host: "studio"})
	return output.String()
}

func passing(category, code, summary string) doctorpkg.Check {
	return doctorpkg.Check{Category: category, Code: code, Status: doctorpkg.StatusPass, Summary: summary}
}

func healthItemCheck(t *testing.T, item localapi.HealthItem) doctorpkg.Check {
	t.Helper()
	probes := doctorDaemonHealthProbes([]localapi.HealthItem{item})
	if len(probes) != 1 {
		t.Fatalf("probes for %+v: %d", item, len(probes))
	}
	return probes[0].Run(t.Context())
}

func TestDoctorOutputForTheReviewStates(t *testing.T) {
	account := passing("control", "authentication", "The Paperboat server accepted the current credential.")
	daemon := doctorDaemonCheck(localapi.Snapshot{DaemonState: "ready"})
	hostd := passing("local", "hostd", hostdAnswersSummary)
	udp4 := passing("network", "udp_ipv4", "IPv4 UDP sockets are available.")
	udp6 := passing("network", "udp_ipv6", "IPv6 UDP sockets are available.")
	updates := passing("update", "update_activation", noUpdateSummary)
	paths := passing("transport", "peer_paths", "Paths: studio-2 direct, office-mac relay.")
	now := time.Date(2026, 11, 30, 12, 4, 31, 0, time.UTC)
	pending := doctorUpdateActivationPending("2026.12.01.1", now.Add(3*time.Minute), now)
	rolledBack := doctorUpdateRolledBack("rolled_back", workerupdate.TransactionState{FailedVersion: "2026.12.01.1", FailedStep: "health_check", UpdatedAt: now}, "")
	rejected := doctorCredentialFailure(doctorpkg.Check{Category: "control", Code: "authentication", Status: doctorpkg.StatusFail, Summary: "Paperboat authentication is unavailable.", Recovery: "Check the credential store."}, api.ErrUnauthenticated)
	notSetUp := doctorpkg.Check{Category: "local", Code: "local_state", Status: doctorpkg.StatusWarning, Summary: "Local Paperboat runtime state is not fully configured.", Recovery: "Run pb setup.", Fix: "pb setup"}
	noRelay := healthItemCheck(t, localapi.HealthItem{Code: "relay_failover", Severity: "warning", Title: "No relay is usable: the relays refused admission", Recovery: "Allow UDP and HTTPS to the relays on this network. Direct connections keep working."})
	noPath := doctorPeerPathsCheck([]localapi.MachineStatus{{ID: "machine_office", Alias: "office-mac", RuntimeState: "ready", SelectedPath: "none",
		Health: []localapi.HealthItem{{Code: localapi.NoPathCode, Severity: "error", Title: "No path to office-mac", Recovery: "Check that office-mac is online."}}}}, now)

	footer := "pb 2026.11.30.1 · linux/amd64 · studio · api.paperboat.test · "
	for name, test := range map[string]struct {
		got  string
		want string
	}{
		"healthy": {
			renderedDoctorState(t, "india", account, daemon, hostd, udp4, udp6, paths, updates),
			"✓ Paperboat is healthy\n" +
				"\n" +
				"✓ Account        signed in, accepted by the server\n" +
				"✓ This computer  background service ready, host service ready\n" +
				"✓ Network        UDP sockets ok, home relay india\n" +
				"✓ Machines       studio-2 direct, office-mac relay\n" +
				"✓ Updates        no update in progress\n" +
				"\n" +
				footer + "7 checks in 3.7s (pb doctor -v lists them)\n",
		},
		"stopped by its owner": {
			renderedDoctorState(t, "", account, doctorOwnerStoppedCheck(), passing("local", "local_state", "Local Paperboat state and identity are valid."), updates),
			"✗ Paperboat is offline (stopped by you) → run `pb service start`\n" +
				"\n" +
				"✓ Account        signed in, accepted by the server\n" +
				"✓ Updates        no update in progress\n" +
				"\n" +
				footer + "4 checks in 3.7s (pb doctor -v lists them)\n",
		},
		"signed out": {
			renderedDoctorState(t, "", rejected, doctorDaemonCheck(localapi.Snapshot{DaemonState: "awaiting_enrollment"}), hostd, notSetUp,
				passing("ssh", "managed_ssh_include", "~/.ssh/config includes Paperboat's SSH configuration."),
				passing("local", "machine_credentials", "The server refused none of this machine's recent requests."), udp4, paths, updates),
			"✗ 1 problem needs your attention\n" +
				"\n" +
				"✗ Account        This computer is signed out: its sign-in was revoked (for example, it was removed from the account).\n" +
				"                 → fix: pb login\n" +
				"✓ This computer  host service ready\n" +
				"✓ Network        UDP sockets ok\n" +
				"? Machines       not checked (needs an account)\n" +
				"✓ Updates        no update in progress\n" +
				"\n" +
				doctorLegend + "\n" +
				footer + "9 checks in 3.7s (pb doctor -v lists them)\n",
		},
		"no relay path": {
			renderedDoctorState(t, "", account, daemon, noRelay, udp4, noPath, updates),
			"✗ 2 problems need your attention\n" +
				"\n" +
				"✗ Machines       No path to office-mac: the last connection attempt failed.\n" +
				"                 → fix: pb doctor office-mac\n" +
				"! Network        No relay is usable: the relays refused admission\n" +
				"                 → Allow UDP and HTTPS to the relays on this network. Direct connections keep working.\n" +
				"✓ Account        signed in, accepted by the server\n" +
				"✓ This computer  background service ready\n" +
				"✓ Updates        no update in progress\n" +
				"\n" +
				doctorLegend + "\n" +
				footer + "6 checks in 3.7s (pb doctor -v lists them)\n",
		},
		"update pending": {
			renderedDoctorState(t, "india", account, daemon, udp4, pending),
			"✓ Paperboat is healthy\n" +
				"\n" +
				"✓ Account        signed in, accepted by the server\n" +
				"✓ This computer  background service ready\n" +
				"✓ Network        UDP sockets ok, home relay india\n" +
				"✓ Updates        Update 2026.12.01.1 installed, verifying the new version until " + now.Add(3*time.Minute).Local().Format("15:04") + " (about 3 minutes left)\n" +
				"\n" +
				footer + "4 checks in 3.7s (pb doctor -v lists them)\n",
		},
		"update rolled back": {
			renderedDoctorState(t, "", daemon, rolledBack),
			"! 1 problem needs your attention\n" +
				"\n" +
				"! Updates        " + rolledBack.Summary + "\n" +
				"                 → fix: pb update\n" +
				"✓ This computer  background service ready\n" +
				"\n" +
				doctorLegend + "\n" +
				footer + "2 checks in 3.7s (pb doctor -v lists them)\n",
		},
	} {
		if test.got != test.want {
			t.Errorf("%s:\n--- got\n%s--- want\n%s", name, test.got, test.want)
		}
	}
}

// Something else still starting is not called healthy yet, though it is not a problem either.
func TestDoctorVerdictForAStartingService(t *testing.T) {
	got := renderedDoctorState(t, "", doctorDaemonCheck(localapi.Snapshot{DaemonState: "starting"}))
	if !strings.HasPrefix(got, "… Paperboat is finishing something; there is nothing for you to do\n") {
		t.Fatalf("%s", got)
	}
}

// Colour only paints the marks: with it off (a pipe, NO_COLOR) the output carries no escape sequence.
func TestDoctorColourPaintsOnlyTheMarks(t *testing.T) {
	report := doctorpkg.Report{Schema: doctorpkg.SchemaV1, Checks: []doctorpkg.Check{passing("network", "udp_ipv4", "IPv4 UDP sockets are available.")}}
	report.Finish()
	var plain, coloured bytes.Buffer
	renderDoctorReport(&plain, report, doctorRenderOptions{})
	renderDoctorReport(&coloured, report, doctorRenderOptions{colour: true})
	if strings.Contains(plain.String(), "\x1b") || !regexp.MustCompile("\x1b\\[[0-9;]*m✓").MatchString(coloured.String()) {
		t.Fatalf("plain=%q coloured=%q", plain.String(), coloured.String())
	}
	if regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(coloured.String(), "") != plain.String() {
		t.Fatalf("colour changed the text: %q", coloured.String())
	}
	if colour, restore := doctorColour(&plain); colour {
		t.Fatal("a pipe was coloured")
	} else {
		restore()
	}
}

// What could not be observed, and what is still finishing, never make a healthy machine need action.
func TestDoctorUnknownAndPendingDoNotNeedAction(t *testing.T) {
	for status, want := range map[string]bool{
		doctorpkg.StatusPass: false, doctorpkg.StatusPending: false, doctorpkg.StatusUnavailable: false,
		doctorpkg.StatusWarning: true, doctorpkg.StatusFail: true,
	} {
		report := doctorpkg.Report{Checks: []doctorpkg.Check{{Status: doctorpkg.StatusPass}, {Status: status}}}
		report.Finish()
		if report.NeedsAction != want {
			t.Errorf("%s: needs_action=%v, want %v", status, report.NeedsAction, want)
		}
	}
}

// registerDoctorTestMachine makes stateRoot the state of a set-up computer.
func registerDoctorTestMachine(t *testing.T, stateRoot, inbox, serverURL string) {
	t.Helper()
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", stateRoot)
	store, err := identity.Open(identity.Config{StateRoot: stateRoot})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveRegistration(identity.Registration{ServerURL: serverURL, MachineID: "machine_local", EnvironmentID: "machine_local", PublicKeyID: store.Current().ID,
		PublicIdentityKey: base64.RawURLEncoding.EncodeToString(store.Current().Public()), InboxPath: inbox, InstallationGeneration: 1, UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
}

// enrolledDoctorMachine is a signed-in, set-up computer in a temporary home, with nothing of the host's own
// Paperboat installation in reach. The returned count is how often doctor installed or started the service.
func enrolledDoctorMachine(t *testing.T) (context.Context, string, *int) {
	t.Helper()
	root := commandRuntimeTestRoot(t)
	home, runtimeRoot, stateRoot := filepath.Join(root, "home"), filepath.Join(root, "runtime"), filepath.Join(root, "host-state")
	for _, directory := range []string{home, runtimeRoot, stateRoot} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("XDG_RUNTIME_DIR", runtimeRoot)
	t.Setenv("TMPDIR", runtimeRoot)
	backend := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/me" {
			http.Error(writer, "not found", http.StatusNotFound)
			return
		}
		writeAPIData(t, writer, api.Me{ID: "user_1", Email: "owner@example.test"})
	}))
	t.Cleanup(backend.Close)
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, backend.URL)
	registerDoctorTestMachine(t, stateRoot, home, backend.URL)
	installs := new(int)
	ctx := withInstallDependencies(t.Context(), func(d *installDependencies) {
		d.installService = func(context.Context, string, string, string) error {
			*installs++
			return errors.New("the service did not start")
		}
	})
	ctx = withDoctorDependencies(ctx, func(d *doctorDependencies) {
		d.privilegedRepair = func(context.Context) error { return nil }
		d.hostd = func() []doctorpkg.Probe { return nil }
		d.sshSources = func() []doctorpkg.Probe { return nil }
		d.ownerStopped = func(context.Context) bool { return false }
		d.undoOwnerStop = func(context.Context) error { return nil }
		d.startStoppedDaemon = func(context.Context) error { return nil }
		d.renewalRefused = func() bool { return false }
		d.serviceInstalled = func(context.Context) (bool, error) { return true, nil }
		d.guardStatus = func(context.Context) (machineguard.RuntimeStatus, error) {
			return machineguard.RuntimeStatus{Version: buildinfo.Version, Revision: machineguard.Revision}, nil
		}
	})
	return ctx, configPath, installs
}

func runDoctorCommand(ctx context.Context, configPath string, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(ctx, append([]string{"--config", configPath}, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// G-27 in process: after the service stopped, pb doctor names that and the command, exits 1, and starts
// nothing. Before this change it started the service and reported its own start as "starting".
func TestDoctorNeverStartsAStoppedService(t *testing.T) {
	ctx, configPath, installs := enrolledDoctorMachine(t)
	code, stdout, stderr := runDoctorCommand(ctx, configPath, "doctor")
	if code != 1 || *installs != 0 || !strings.Contains(stdout, "The Paperboat background service is not running") || !strings.Contains(stdout, "→ fix: pb service start") {
		t.Fatalf("code=%d installs=%d stdout=%q stderr=%q", code, *installs, stdout, stderr)
	}
	code, stdout, _ = runDoctorCommand(ctx, configPath, "doctor", "--json")
	var report doctorpkg.Report
	if err := json.Unmarshal([]byte(stdout), &report); err != nil || code != 1 || *installs != 0 || !report.NeedsAction || report.Overall != "unhealthy" || report.OS != runtime.GOOS {
		t.Fatalf("code=%d installs=%d err=%v report=%+v", code, *installs, err, report)
	}
	if err := report.Validate(); err != nil {
		t.Fatal(err)
	}
}

// A service that is not registered cannot be started: the command is the install.
func TestDoctorNamesTheInstallForAServiceThatIsNotRegistered(t *testing.T) {
	originalNoSystemd := hostruntimecmd.NoSystemd
	t.Cleanup(func() { hostruntimecmd.NoSystemd = originalNoSystemd })
	hostruntimecmd.NoSystemd = func() bool { return false }
	ctx, configPath, installs := enrolledDoctorMachine(t)
	ctx = withDoctorDependencies(ctx, func(d *doctorDependencies) {
		d.serviceInstalled = func(context.Context) (bool, error) { return false, nil }
	})
	code, stdout, stderr := runDoctorCommand(ctx, configPath, "doctor")
	if code != 1 || *installs != 0 || !strings.Contains(stdout, "is not installed") || !strings.Contains(stdout, "→ fix: pb service install") {
		t.Fatalf("code=%d installs=%d stdout=%q stderr=%q", code, *installs, stdout, stderr)
	}
}

// Without systemd (a container) there is no service to install: doctor names pb daemon start.
func TestDoctorNamesDaemonStartWithoutSystemd(t *testing.T) {
	originalNoSystemd := hostruntimecmd.NoSystemd
	t.Cleanup(func() { hostruntimecmd.NoSystemd = originalNoSystemd })
	hostruntimecmd.NoSystemd = func() bool { return true }
	ctx, configPath, _ := enrolledDoctorMachine(t)
	ctx = withDoctorDependencies(ctx, func(d *doctorDependencies) {
		d.serviceInstalled = func(context.Context) (bool, error) { return false, nil }
	})
	code, stdout, stderr := runDoctorCommand(ctx, configPath, "doctor")
	if code != 1 || !strings.Contains(stdout, "→ fix: pb daemon start") || strings.Contains(stdout, "pb service install") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

// A machine stopped with pb service stop is only reported; --repair, which the user asks for, starts it again
// the way pb service start does (golden G-27).
func TestDoctorReportsAMachineItsOwnerStopped(t *testing.T) {
	ctx, configPath, installs := enrolledDoctorMachine(t)
	starts := 0
	ctx = withDoctorDependencies(ctx, func(d *doctorDependencies) {
		d.ownerStopped = func(context.Context) bool { return true }
		d.undoOwnerStop = func(context.Context) error { starts++; return nil }
	})
	code, stdout, stderr := runDoctorCommand(ctx, configPath, "doctor")
	if code != 1 || *installs != 0 || starts != 0 || !strings.HasPrefix(stdout, "✗ Paperboat is offline (stopped by you) → run `pb service start`\n") {
		t.Fatalf("code=%d installs=%d starts=%d stdout=%q stderr=%q", code, *installs, starts, stdout, stderr)
	}
	// G-27 reads the JSON: a check that says the service is stopped, with a pb command as its recovery.
	_, stdout, _ = runDoctorCommand(ctx, configPath, "doctor", "--json")
	var report doctorpkg.Report
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatal(err)
	}
	stopped := regexp.MustCompile(`(?i)(service|daemon)[^.]*\b(not running|stopped|isn.t running)\b`)
	named := 0
	for _, check := range report.Checks {
		if check.Status != doctorpkg.StatusPass && stopped.MatchString(check.Summary) {
			named++
			if !strings.Contains(check.Recovery, "pb service start") {
				t.Fatalf("check=%+v", check)
			}
		}
	}
	if named != 1 || starts != 0 {
		t.Fatalf("named=%d starts=%d report=%+v", named, starts, report)
	}
	_, _, _ = runDoctorCommand(ctx, configPath, "doctor", "--repair")
	if starts != 1 || *installs == 0 {
		t.Fatalf("--repair did not start the stopped machine: starts=%d installs=%d", starts, *installs)
	}
}

// G-27 Linux and macOS: after pb service stop the installed unit only needs starting, and the install check there
// starts nothing. --repair starts it, the way pb service start does, and the machine is healthy again. Before the
// fix --repair waited for a daemon nobody started and failed operation_timeout.
func TestDoctorRepairStartsTheStoppedInstalledService(t *testing.T) {
	ctx, configPath, installs := enrolledDoctorMachine(t)
	paths, err := hostDependenciesOf(t.Context()).daemonPaths()
	if err != nil {
		t.Fatal(err)
	}
	snapshot := localapi.Snapshot{Schema: localapi.SnapshotSchemaV1, Generation: 1, ObservedAt: time.Now().UTC(), DaemonState: "ready", DaemonVersion: "dev", Machines: []localapi.MachineStatus{}}
	store, err := localapi.NewSnapshotStore(&snapshot)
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
	serverCtx, cancel := context.WithCancel(context.Background())
	done, serving := make(chan error, 1), false
	t.Cleanup(func() {
		cancel()
		if serving {
			<-done
		}
	})
	ownerStopped, undone, starts := true, 0, 0
	ctx = withInstallDependencies(ctx, func(d *installDependencies) {
		// Linux and macOS: the unit the privileged install wrote is there; checking it starts nothing.
		d.installService = func(context.Context, string, string, string) error { *installs++; return nil }
	})
	ctx = withDoctorDependencies(ctx, func(d *doctorDependencies) {
		d.ownerStopped = func(context.Context) bool { return ownerStopped }
		d.undoOwnerStop = func(context.Context) error { undone++; ownerStopped = false; return nil }
		d.startStoppedDaemon = func(context.Context) error {
			starts++
			if !serving {
				serving = true
				go func() { done <- server.Run(serverCtx) }()
			}
			return nil
		}
	})
	code, stdout, stderr := runDoctorCommand(ctx, configPath, "doctor", "--repair", "--json")
	var report doctorpkg.Report
	if err := json.Unmarshal([]byte(stdout), &report); err != nil || code != 0 || undone != 1 || starts != 1 || *installs == 0 || !report.StartedService || report.Overall == "unhealthy" {
		t.Fatalf("code=%d undone=%d starts=%d installs=%d err=%v stdout=%q stderr=%q", code, undone, starts, *installs, err, stdout, stderr)
	}
}

// Exit 0 for a healthy machine, and 2 when pb doctor could not diagnose.
func TestDoctorExitCodes(t *testing.T) {
	ctx, configPath, installs := enrolledDoctorMachine(t)
	paths, err := hostDependenciesOf(t.Context()).daemonPaths()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" { // Windows reports a service it could not start in the report itself
		if code, stdout, stderr := runDoctorCommand(ctx, configPath, "doctor", "--repair", "--json"); code != 2 || !strings.Contains(stdout+stderr, `"ok":false`) {
			t.Fatalf("a repair that could not start the service: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	}
	*installs = 0
	snapshot := localapi.Snapshot{Schema: localapi.SnapshotSchemaV1, Generation: 1, ObservedAt: time.Now().UTC(), DaemonState: "ready", DaemonVersion: "dev", Machines: []localapi.MachineStatus{}}
	store, err := localapi.NewSnapshotStore(&snapshot)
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
	serverCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(serverCtx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	waitForCommandSocket(t, paths.SocketPath)
	code, stdout, stderr := runDoctorCommand(ctx, configPath, "doctor")
	if code != 0 || !strings.HasPrefix(stdout, "✓ Paperboat is healthy") || *installs != 0 {
		t.Fatalf("healthy: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if code, stdout, stderr := runDoctorCommand(ctx, configPath, "doctor", "no-such-machine"); code != 2 || stdout != "" {
		t.Fatalf("an unknown machine: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if code, _, _ := runDoctorCommand(ctx, configPath, "doctor", "a", "b"); code != 2 {
		t.Fatalf("bad arguments: code=%d", code)
	}
}
