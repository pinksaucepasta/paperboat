package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile/atomicfiletest"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"github.com/spf13/cobra"
)

func freshResetTokenFile(t *testing.T) string {
	t.Helper()
	path := t.TempDir() + string(os.PathSeparator) + "token"
	atomicfiletest.WriteOwnerAndSystemOnly(t, path, []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZ"))
	asSudoCaller(t, path)
	return path
}

// noRemember keeps a reset test from writing the replacement note of the real user.
func noRemember(ctx context.Context) context.Context {
	return withInstallDependencies(ctx, func(d *installDependencies) {
		d.rememberReplaced = func() (string, error) { return "", nil }
	})
}

// noServer fails a test that reaches the server to replace a machine record.
func noServer(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	return withInstallDependencies(ctx, func(d *installDependencies) {
		d.replaceMachine = func(*command.Context, string, string) error {
			t.Fatal("the old machine record was replaced before a new machine was verified")
			return nil
		}
	})
}

// isolatedReplacementNote points the replacement note (and the user's state) at a temporary home.
func isolatedReplacementNote(t *testing.T) string {
	t.Helper()
	home := shorttemp.Dir(t) // macOS's local socket path must fit 104 bytes under the state root
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("APPDATA", filepath.Join(home, ".config")) // os.UserConfigDir on Windows
	t.Setenv("LOCALAPPDATA", filepath.Join(home, ".local", "appdata"))
	return home
}

// F1-09: reset is make-before-break. It never removes the old machine record (the new pairing replaces it
// once it works); it notes the record before anything local is removed.
func TestFreshEnrollmentResetKeepsTheOldRecordAndNotesItBeforeCleanup(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	ctx := withInstallDependencies(noServer(t, t.Context()), func(d *installDependencies) {
		d.rememberReplaced = func() (string, error) { order = append(order, "remember"); return "machine_old", nil }
		d.freshCleanup = func(*cobra.Command) error { order = append(order, "cleanup"); return nil }
	})
	var output bytes.Buffer
	command := freshEnrollmentResetCommand()
	command.SetContext(ctx)
	command.SetOut(&output)
	command.SetArgs([]string{"--confirmation", "RESET PAPERBOAT", "--hostname", hostname, "--enrollment-token-file", freshResetTokenFile(t), "--json"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "remember,cleanup" || !strings.Contains(output.String(), `"replaces_machine_id":"machine_old"`) {
		t.Fatalf("order=%v output=%s", order, output.String())
	}
}

// F1-09 (soft-a-11051534): a reset that fails at any step names that step, never "could not finish the
// command", and leaves the old record (no server call) and the note for the next attempt.
func TestFreshEnrollmentResetFailureNamesTheStepAndKeepsTheOldRecord(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name            string
		rememberErr     error
		cleanupErr      error
		want            string
		cleanupExpected bool
	}{
		{name: "note", rememberErr: os.ErrPermission, want: "nothing was removed"},
		{name: "cleanup", cleanupErr: freshResetCleanupError{err: uninstallCleanupError{err: uninstallStepFailure{name: "remove system Paperboat runtime", err: errors.New("exit status 1")}}}, want: "remove system Paperboat runtime", cleanupExpected: true},
	} {
		cleaned := false
		command := freshEnrollmentResetCommand()
		command.SetContext(withInstallDependencies(noServer(t, t.Context()), func(d *installDependencies) {
			d.rememberReplaced = func() (string, error) { return "machine_old", test.rememberErr }
			d.freshCleanup = func(*cobra.Command) error { cleaned = true; return test.cleanupErr }
		}))
		command.SetArgs([]string{"--confirmation", "RESET PAPERBOAT", "--hostname", hostname, "--enrollment-token-file", freshResetTokenFile(t), "--json"})
		err := command.Execute()
		value := classifyCLIJSONError(err)
		if err == nil || !strings.Contains(value.Message, test.want) || strings.Contains(value.Message, "could not finish the command") {
			t.Fatalf("%s: message=%q err=%v", test.name, value.Message, err)
		}
		if cleaned != test.cleanupExpected {
			t.Fatalf("%s: local cleanup ran=%v, want %v", test.name, cleaned, test.cleanupExpected)
		}
	}
	verify := classifyCLIJSONError(machineReplacementError{step: replaceStepVerifyCLI, cause: errors.New("digest changed")})
	if !strings.Contains(verify.Message, "old machine record and its address are kept") {
		t.Fatalf("verify step message=%q", verify.Message)
	}
}

// A machine that loses a replace race, or whose old record is in another scope, is told so in plain words
// instead of "check your connection"; other failures keep the generic text.
func TestMachineReplacementErrorNamesTheServerRefusal(t *testing.T) {
	for _, test := range []struct {
		name  string
		cause error
		want  string
		not   string
	}{
		{"already replaced", &api.APIError{Status: 409, Code: "user_machine_already_replaced"}, "Another machine already replaced machine_old. This machine is paired and working; see `pb machine list`.", "Check your connection"},
		{"team mismatch", fmt.Errorf("replace: %w", &api.APIError{Status: 409, Code: "user_machine_replace_team_mismatch"}), "belongs to a different team or account, so it was left as it is", "Check your connection"},
		{"other api error", &api.APIError{Status: 409, Code: "conflict"}, "could not be replaced (conflict). Remove the old machine in the dashboard.", "Check your connection"},
		{"network error", errors.New("dial tcp: timeout"), "Check your connection, then remove the old machine in the dashboard.", "Another machine"},
	} {
		got := classifyCLIJSONError(machineReplacementError{step: replaceStepCutover, retiredID: "machine_old", cause: test.cause}).Message
		if !strings.Contains(got, test.want) || strings.Contains(got, test.not) {
			t.Fatalf("%s: message=%q", test.name, got)
		}
	}
}

// F1-09: the note naming the old record and the local diagnostics survive the reset's wipe, so a pairing
// that fails afterwards can still be investigated and the next one still replaces the old record.
func TestFreshEnrollmentResetKeepsTheNoteAndDiagnosticsThroughTheWipe(t *testing.T) {
	home := isolatedReplacementNote(t)
	if err := bootstrap.SaveReplacement("machine_old", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Windows resolves the state root from the known-folder registry, not the environment: name it here.
	paths := localapi.Paths{StateRoot: filepath.Join(home, ".local", "state", "paperboat")}
	ctx := withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.daemonPaths = func() (localapi.Paths, error) { return paths, nil }
		d.euid = func() int { return 1000 } // the login user's diagnostics; root keeps root/diagnostics
	})
	command := freshEnrollmentResetCommand()
	command.SetContext(ctx)
	preserved := freshEnrollmentPreserved(command)
	diagnostics := filepath.Join(paths.StateRoot, "diagnostics") // under XDG_STATE_HOME on Linux, Library on macOS
	note, _ := bootstrap.ReplacementPath()
	if len(preserved) != 2 || preserved[0] != note || preserved[1] != diagnostics {
		t.Fatalf("preserved=%v, want [%s %s]", preserved, note, diagnostics)
	}
	if err := os.MkdirAll(diagnostics, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(diagnostics, "segment"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	credentials := filepath.Join(filepath.Dir(note), "credentials")
	if err := os.WriteFile(credentials, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{filepath.Dir(note), filepath.Dir(diagnostics)} {
		if err := removePathPreserving(root, preserved); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(credentials); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("other state survived the wipe: %v", err)
	}
	if bootstrap.LoadReplacement(time.Now()) != "machine_old" {
		t.Fatal("the replacement note was removed by the wipe")
	}
	if _, err := os.Lstat(filepath.Join(diagnostics, "segment")); err != nil {
		t.Fatalf("local diagnostics were removed by the wipe: %v", err)
	}
}

// F1-09/F1-10: the old record is replaced only after the new machine is verified, and the note is kept
// when the cutover fails, so nothing is stranded; with no note nothing is replaced.
func TestFinishMachineReplacementCutsOverOnlyAfterTheNewMachineWorks(t *testing.T) {
	isolatedReplacementNote(t)
	var calls []string
	var replaceErr error
	ctx := &command.Context{Context: withInstallDependencies(t.Context(), func(d *installDependencies) {
		d.replaceMachine = func(_ *command.Context, replacement, retired string) error {
			calls = append(calls, replacement+"<"+retired)
			return replaceErr
		}
	})}
	if err := finishMachineReplacement(ctx, "machine_new"); err != nil || len(calls) != 0 {
		t.Fatalf("no note: err=%v calls=%v", err, calls)
	}
	if err := bootstrap.SaveReplacement("machine_old", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	// A note that names only the machine that just paired is done with: nothing is replaced, and it is not
	// kept to mark that working machine as left behind later.
	if err := finishMachineReplacement(ctx, "machine_old"); err != nil || len(calls) != 0 || bootstrap.LoadReplacement(time.Now()) != "" {
		t.Fatalf("same record: err=%v calls=%v note=%q", err, calls, bootstrap.LoadReplacement(time.Now()))
	}
	if err := bootstrap.SaveReplacement("machine_old", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	replaceErr = errors.New("connection reset")
	err := finishMachineReplacement(ctx, "machine_new")
	value := classifyCLIJSONError(err)
	if err == nil || !strings.Contains(value.Message, "paired and working") || !strings.Contains(value.Message, "machine_old") {
		t.Fatalf("failed cutover: message=%q err=%v", value.Message, err)
	}
	if bootstrap.LoadReplacement(time.Now()) != "machine_old" {
		t.Fatal("the note was dropped although the cutover failed")
	}
	replaceErr = nil
	if err := finishMachineReplacement(ctx, "machine_new"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "machine_new<machine_old,machine_new<machine_old" || bootstrap.LoadReplacement(time.Now()) != "" {
		t.Fatalf("calls=%v note=%q", calls, bootstrap.LoadReplacement(time.Now()))
	}
}

// F1-09: a pairing that fails (anywhere up to the daemon bind) never replaces the old record.
func TestPairThatFailsNeverReplacesTheOldRecord(t *testing.T) {
	isolatedReplacementNote(t)
	if err := bootstrap.SaveReplacement("machine_old", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	reached := false
	command := pairCommand()
	command.SetContext(withAuthDependencies(noServer(t, t.Context()), func(d *authDependencies) {
		d.pairBootstrap = func(context.Context, []string, io.Reader, io.Writer, io.Writer) int { reached = true; return 1 }
	}))
	command.PersistentFlags().String("server", "", "") // the root command's flag
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	command.SetArgs([]string{"--server", "https://api.example.test", "--enrollment-token-file", freshResetTokenFile(t), "--state-root", t.TempDir()})
	if err := command.Execute(); err == nil || !reached {
		t.Fatalf("a failed pairing: err=%v, pairing reached=%v", err, reached)
	}
	if bootstrap.LoadReplacement(time.Now()) != "machine_old" {
		t.Fatal("a failed pairing dropped the note")
	}
}

// pb pair --name reaches the enrollment: the bootstrap gets it (Unix enrolls with it as the typed alias; Windows hands
// it to the service with the token, which gives it to the host child).
func TestPairPassesItsNameToTheEnrollment(t *testing.T) {
	isolatedReplacementNote(t)
	var arguments []string
	command := pairCommand()
	command.SetContext(withAuthDependencies(noServer(t, t.Context()), func(d *authDependencies) {
		d.pairBootstrap = func(_ context.Context, args []string, _ io.Reader, _, _ io.Writer) int { arguments = args; return 1 }
	}))
	command.PersistentFlags().String("server", "", "") // the root command's flag
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	command.SetArgs([]string{"--server", "https://api.example.test", "--enrollment-token-file", freshResetTokenFile(t), "--state-root", t.TempDir(), "--name", "build-box"})
	_ = command.Execute()
	if !strings.Contains(strings.Join(arguments, " "), "--name build-box") {
		t.Fatalf("the bootstrap ran with %q", arguments)
	}
}

func TestFreshEnrollmentResetRequiresCleanupBeforeSuccess(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	cleanupCalls := 0
	command := freshEnrollmentResetCommand()
	command.SetContext(withInstallDependencies(noRemember(t.Context()), func(d *installDependencies) {
		d.freshCleanup = func(*cobra.Command) error {
			cleanupCalls++
			return errors.New("retained service")
		}
	}))
	command.SetArgs([]string{"--confirmation", "RESET PAPERBOAT", "--hostname", hostname, "--enrollment-token-file", freshResetTokenFile(t), "--json"})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "retained service") {
		t.Fatalf("reset error = %v", err)
	}
	if cleanupCalls != 1 {
		t.Fatalf("cleanup calls = %d", cleanupCalls)
	}
}

func TestFreshEnrollmentResetReportsOnlyAfterCleanup(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	command := freshEnrollmentResetCommand()
	command.SetContext(withInstallDependencies(noRemember(t.Context()), func(d *installDependencies) {
		d.freshCleanup = func(*cobra.Command) error { return nil }
	}))
	command.SetOut(&output)
	command.SetArgs([]string{"--confirmation", "RESET PAPERBOAT", "--hostname", hostname, "--enrollment-token-file", freshResetTokenFile(t), "--json"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"ok":true`, `"reset":true`, `"inbox_preserved":true`} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("output %q missing %q", output.String(), want)
		}
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(executable)
	if !strings.Contains(output.String(), `"executable":`+string(encoded)) {
		t.Fatalf("reset did not report its retained executable: %s", output.String())
	}
	// macOS preserves the invocation link in os.Executable. Exercise the
	// public command shape as well as direct invocation without a source seam.
	if os.Getenv("PAPERBOAT_TEST_RESET_COMMAND_LINK") == "1" {
		return
	}
	link := filepath.Join(t.TempDir(), filepath.Base(executable))
	if err := os.Symlink(executable, link); err != nil {
		t.Logf("command link unavailable: %v", err)
		return
	}
	child := exec.Command(link, "-test.run=^TestFreshEnrollmentResetReportsOnlyAfterCleanup$", "-test.count=1")
	child.Env = append(os.Environ(), "PAPERBOAT_TEST_RESET_COMMAND_LINK=1")
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("reset through command link failed: %v\n%s", err, output)
	}
}

// A new computer added with a one-time token: noting the replaced machine leaves nothing behind, so the cleanup that
// follows still sees a computer Paperboat was never installed on (a real Windows 11 PC, 2026-12-22: "pb reset failed
// with exit code 1" on every try).
func TestRememberReplacedMachineLeavesANewComputerUntouched(t *testing.T) {
	base := filepath.Join(t.TempDir(), "state")
	t.Cleanup(statedir.SetBaseForTest(base, filepath.Join(t.TempDir(), "run")))
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", "")
	if id, err := rememberReplacedMachine(); id != "" || err != nil {
		t.Fatalf("new computer: got %q, %v", id, err)
	}
	if !neverInstalled() {
		t.Fatalf("%s was created on a computer Paperboat was never installed on", base)
	}
}

// pb reset only asks paperboatd: OpReset, nothing deleted by the CLI. A refusal (other account) is returned as the
// sentence; any other failure is a freshResetCleanupError (the retained-state marker only for state_kept).
func TestFreshEnrollmentCleanupIsOneAdminReset(t *testing.T) {
	original := resetAdminDo
	t.Cleanup(func() { resetAdminDo = original })
	var sent []adminapi.Op
	failure := error(nil)
	resetAdminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		sent = append(sent, request.Op)
		return adminapi.Response{}, failure
	}
	command := &cobra.Command{}
	command.SetContext(context.Background())
	if err := runFreshEnrollmentCleanup(command); err != nil || len(sent) != 1 || sent[0] != adminapi.OpReset {
		t.Fatalf("reset: err %v sent %v", err, sent)
	}
	failure = &adminclient.Refusal{Message: adminclient.OtherAccountMessage("alice")}
	if err := runFreshEnrollmentCleanup(command); err == nil || err.Error() != adminclient.OtherAccountMessage("alice") {
		t.Fatalf("other account: got %v", err)
	}
	// Nothing installed (the installer's pair on a fresh computer runs reset before pb install): nothing to clear.
	// State left without a service (an interrupted uninstall) still refuses, so it is never reused.
	oldNever := neverInstalled
	t.Cleanup(func() { neverInstalled = oldNever })
	failure = &adminclient.Refusal{Message: "Paperboat is not installed on this computer. Run `sudo pb install`.", Cause: hostinstall.ErrNotInstalled}
	neverInstalled = func() bool { return true }
	if err := runFreshEnrollmentCleanup(command); err != nil {
		t.Fatalf("fresh computer: got %v, want nothing to clear", err)
	}
	neverInstalled = func() bool { return false }
	if err := runFreshEnrollmentCleanup(command); !errors.Is(err, hostinstall.ErrNotInstalled) {
		t.Fatalf("state without a service: got %v, want the not-installed refusal", err)
	}
	failure = errors.New("wipe failed")
	err := runFreshEnrollmentCleanup(command)
	var cleanup freshResetCleanupError
	if !errors.As(err, &cleanup) {
		t.Fatalf("failure: got %#v", err)
	}
}

// win-diff-1 W2: a reset over a stopped Paperboat service said only "not running"; it goes through the call that
// starts a stopped unit first (daemoncmd.AdminDoStarting, as pb doctor --repair does; its start is tested there).
func TestFreshEnrollmentCleanupStartsAStoppedService(t *testing.T) {
	if reflect.ValueOf(resetAdminDo).Pointer() != reflect.ValueOf(daemoncmd.AdminDoStarting).Pointer() {
		t.Fatal("the reset does not start a stopped Paperboat service first")
	}
}

// A pairing that failed in a container before `pb daemon --foreground` says to run pb reset, which had no service to ask.
func TestFreshEnrollmentCleanupStartsTheContainerService(t *testing.T) {
	oldDo, oldStart, oldSystemd, oldNever := resetAdminDo, startContainerSupervisor, hostruntimecmd.NoSystemd, neverInstalled
	t.Cleanup(func() {
		resetAdminDo, startContainerSupervisor, hostruntimecmd.NoSystemd, neverInstalled = oldDo, oldStart, oldSystemd, oldNever
	})
	started := 0
	startContainerSupervisor = func(context.Context, string) error { started++; return nil }
	resetAdminDo = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		if started == 0 {
			return adminapi.Response{}, adminapi.ErrUnavailable
		}
		return adminapi.Response{OK: true}, nil
	}
	neverInstalled = func() bool { return false }
	command := &cobra.Command{}
	command.SetContext(t.Context())
	hostruntimecmd.NoSystemd = func() bool { return false }
	if err := runFreshEnrollmentCleanup(command); !errors.Is(err, adminapi.ErrUnavailable) || started != 0 {
		t.Fatalf("with systemd: err=%v starts=%d", err, started)
	}
	hostruntimecmd.NoSystemd = func() bool { return true }
	if err := runFreshEnrollmentCleanup(command); err != nil || started != 1 {
		t.Fatalf("container without a running service: err=%v starts=%d", err, started)
	}
}

func TestFreshEnrollmentResetPreservesMatchingResume(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	token := "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	record := bootstrap.NewResumeRecord("https://api.example.test", "public-key", token, "machine", "verifier-012345678901234567890123456789", time.Now().Add(time.Hour))
	if err := bootstrap.SaveResume(root, record); err != nil {
		t.Fatal(err)
	}
	tokenFile := freshResetTokenFile(t)
	var output bytes.Buffer
	command := freshEnrollmentResetCommand()
	command.SetContext(withInstallDependencies(noRemember(t.Context()), func(d *installDependencies) {
		d.freshCleanup = func(*cobra.Command) error { t.Fatal("matching resume was reset"); return nil }
		d.freshExecutable = func() (string, error) { return "/owned/pb", nil }
	}))
	command.SetOut(&output)
	command.SetArgs([]string{"--confirmation", "RESET PAPERBOAT", "--hostname", hostname, "--enrollment-token-file", tokenFile, "--state-root", root, "--json"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"resume":true`, `"reset":false`, `"executable":"/owned/pb"`} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("output %q missing %q", output.String(), want)
		}
	}
}

// A new pairing token re-pairs an enrolled computer (user decision 12-07, as `tailscale up --authkey`): the old
// enrollment is wiped with no flag or prompt, one line names what it leaves, and the token pairs it.
func TestPairWithANewTokenReplacesTheOldEnrollment(t *testing.T) {
	shorttemp.LocalRoot(t)
	isolatedReplacementNote(t)
	stateRoot := t.TempDir()
	store, err := identity.Open(identity.Config{StateRoot: stateRoot})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	if err := store.SaveRegistration(identity.Registration{ServerURL: "https://api.example.test", MachineID: "machine_old", EnvironmentID: "machine_old", PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()), InboxPath: stateRoot, InstallationGeneration: 1, UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	var steps []string
	pair := pairCommand()
	ctx := withAuthDependencies(noServer(t, t.Context()), func(d *authDependencies) {
		d.pairBootstrap = func(context.Context, []string, io.Reader, io.Writer, io.Writer) int {
			steps = append(steps, "pair")
			return 1
		}
	})
	ctx = withInstallDependencies(ctx, func(d *installDependencies) {
		d.serverAnswers = func(context.Context, string) error { return nil }
		d.disconnectMachine = func(*command.Context) error {
			steps = append(steps, "leave")
			return errors.New("server unreachable")
		}
		d.freshCleanup = func(*cobra.Command) error {
			steps = append(steps, "cleanup")
			entries, _ := os.ReadDir(stateRoot)
			for _, entry := range entries {
				if err := os.RemoveAll(filepath.Join(stateRoot, entry.Name())); err != nil {
					return err
				}
			}
			return nil
		}
	})
	pair.SetContext(ctx)
	pair.PersistentFlags().String("server", "", "")
	pair.PersistentFlags().String("config", "", "")
	var stderr bytes.Buffer
	pair.SetOut(&bytes.Buffer{})
	pair.SetErr(&stderr)
	pair.SetArgs([]string{"--server", "https://api.example.test", "--enrollment-token-file", freshResetTokenFile(t), "--state-root", stateRoot})
	_ = pair.Execute()
	if got := strings.Join(steps, ","); got != "leave,cleanup,pair" {
		t.Fatalf("steps=%s stderr=%s", got, stderr.String())
	}
	// The old machine leaves first with its own credential; a refusal only says it may still be listed.
	if !strings.Contains(stderr.String(), "may still be listed") {
		t.Fatalf("a failed leave was not named:\n%s", stderr.String())
	}
	if strings.Count(stderr.String(), "Re-pairing: this computer leaves") != 1 || !strings.Contains(stderr.String(), "machine_old") {
		t.Fatalf("the re-pair was not named once:\n%s", stderr.String())
	}
}

// A token file that cannot be read never wipes a working enrollment: the re-pair stops before any cleanup.
func TestPairWithAnUnreadableTokenLeavesTheEnrollment(t *testing.T) {
	isolatedReplacementNote(t)
	stateRoot := t.TempDir()
	store, err := identity.Open(identity.Config{StateRoot: stateRoot})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	if err := store.SaveRegistration(identity.Registration{ServerURL: "https://api.example.test", MachineID: "machine_old", EnvironmentID: "machine_old", PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()), InboxPath: stateRoot, InstallationGeneration: 1, UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	pair := pairCommand()
	ctx := withInstallDependencies(noServer(t, t.Context()), func(d *installDependencies) {
		d.freshCleanup = func(*cobra.Command) error { t.Fatal("cleanup ran for an unreadable token"); return nil }
		d.disconnectMachine = func(*command.Context) error { t.Fatal("the old machine left for an unreadable token"); return nil }
	})
	pair.SetContext(ctx)
	pair.PersistentFlags().String("server", "", "")
	pair.PersistentFlags().String("config", "", "")
	pair.SetOut(&bytes.Buffer{})
	pair.SetErr(&bytes.Buffer{})
	pair.SetArgs([]string{"--enrollment-token-file", filepath.Join(t.TempDir(), "missing"), "--state-root", stateRoot})
	if err := pair.Execute(); err == nil {
		t.Fatal("a missing token file paired")
	}
	if left, err := store.Registration(); err != nil || left.MachineID != "machine_old" {
		t.Fatalf("enrollment changed: %v %+v", err, left)
	}
}

// A server that does not answer never lets a re-pair wipe a working enrollment (Sonnet review): nothing leaves or is
// removed, and the enrollment stays.
func TestPairWhileTheServerIsDownLeavesTheEnrollment(t *testing.T) {
	isolatedReplacementNote(t)
	stateRoot := t.TempDir()
	store, err := identity.Open(identity.Config{StateRoot: stateRoot})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	if err := store.SaveRegistration(identity.Registration{ServerURL: "https://api.example.test", MachineID: "machine_old", EnvironmentID: "machine_old", PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()), InboxPath: stateRoot, InstallationGeneration: 1, UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	pair := pairCommand()
	ctx := withInstallDependencies(noServer(t, t.Context()), func(d *installDependencies) {
		d.serverAnswers = func(context.Context, string) error { return errors.New("connection refused") }
		d.disconnectMachine = func(*command.Context) error { t.Fatal("the old machine left while the server was down"); return nil }
		d.freshCleanup = func(*cobra.Command) error { t.Fatal("cleanup ran while the server was down"); return nil }
	})
	pair.SetContext(ctx)
	pair.PersistentFlags().String("server", "", "")
	pair.PersistentFlags().String("config", "", "")
	pair.SetOut(&bytes.Buffer{})
	pair.SetErr(&bytes.Buffer{})
	pair.SetArgs([]string{"--enrollment-token-file", freshResetTokenFile(t), "--state-root", stateRoot})
	if err := pair.Execute(); err == nil {
		t.Fatal("a re-pair with the server down succeeded")
	}
	if left, err := store.Registration(); err != nil || left.MachineID != "machine_old" {
		t.Fatalf("enrollment changed: %v %+v", err, left)
	}
}
