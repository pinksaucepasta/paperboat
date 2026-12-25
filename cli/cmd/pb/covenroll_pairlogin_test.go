package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// covEnrollPairExecute swaps the pairing bootstrap runner for one test.
func covEnrollPairExecute(t *testing.T, execute func(context.Context, []string, io.Reader, io.Writer, io.Writer) int) {
	t.Helper()
	original := bootstrapExecute
	bootstrapExecute = execute
	t.Cleanup(func() { bootstrapExecute = original })
}

// covEnrollTrustReady keeps the post-pairing trust probe off the real machine guard.
func covEnrollTrustReady(t *testing.T) {
	t.Helper()
	original := installedGuardStatus
	installedGuardStatus = func(context.Context) (machineguard.RuntimeStatus, error) {
		return machineguard.RuntimeStatus{Ready: true, TrustReady: true}, nil
	}
	t.Cleanup(func() { installedGuardStatus = original })
}

// covEnrollPairState isolates the identity store and the replacement note in temp dirs.
func covEnrollPairState(t *testing.T) string {
	t.Helper()
	isolatedReplacementNote(t)
	stateRoot := t.TempDir()
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", stateRoot)
	return stateRoot
}

func covEnrollSaveRegistration(t *testing.T, stateRoot, machineID string) {
	t.Helper()
	store, err := identity.Open(identity.Config{StateRoot: stateRoot})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	if err := store.SaveRegistration(identity.Registration{
		ServerURL:              "https://api.example.test",
		MachineID:              machineID,
		EnvironmentID:          machineID,
		PublicKeyID:            key.ID,
		PublicIdentityKey:      base64.RawURLEncoding.EncodeToString(key.Public()),
		InboxPath:              stateRoot,
		InstallationGeneration: 1,
		UpdatedAt:              time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

func covEnrollPairCommand(t *testing.T, ctx context.Context, out, errOut *bytes.Buffer) *command.Context {
	t.Helper()
	set := flag.NewFlagSet("covEnroll", flag.ContinueOnError)
	set.Bool("json", false, "")
	c := command.NewContext(set, strings.NewReader(""))
	c.Context = ctx
	c.Writer = out
	c.ErrWriter = errOut
	return c
}

func covEnrollReplaceRecorder(ctx context.Context, calls *[]string) context.Context {
	return withInstallDependencies(ctx, func(d *installDependencies) {
		d.replaceMachine = func(_ *command.Context, replacement, retired string) error {
			*calls = append(*calls, replacement+"<"+retired)
			return nil
		}
	})
}

// An enrollment whose approval already expired is refused before any pairing runs.
func TestCovEnrollPairLoginEnrollmentRefusesExpiredEnrollment(t *testing.T) {
	called := false
	covEnrollPairExecute(t, func(context.Context, []string, io.Reader, io.Writer, io.Writer) int {
		called = true
		return 0
	})
	var out, errOut bytes.Buffer
	c := covEnrollPairCommand(t, t.Context(), &out, &errOut)
	enrollment := &config.LoginEnrollment{
		BootstrapToken: "one-shot-token",
		WorkspaceID:    "personal",
		ExpiresAt:      time.Now().Add(-10 * time.Minute),
	}
	err := pairLoginEnrollment(c, "https://api.example.test", enrollment)
	if err == nil || err.Error() != "the approval to add this computer expired; run `pb login` again" {
		t.Fatalf("expired enrollment: err=%v", err)
	}
	if called {
		t.Fatal("an expired enrollment reached the pairing bootstrap")
	}
}

// A pairing that succeeds pairs with the approval's token and only then replaces the old record. An enrollment with
// no approving account (as after a resumed login) adds no owner confirmation; when it does is covered by
// TestPairLoginEnrollmentPassesTheSignedInAccount and hostruntimecmd's TestLoginOwnerArgumentsOnlyWhenElevated.
func TestCovEnrollPairLoginEnrollmentPairsAndReplacesTheOldRecord(t *testing.T) {
	stateRoot := covEnrollPairState(t)
	covEnrollTrustReady(t)
	if err := bootstrap.SaveReplacement("machine_old", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	var calls []string
	ctx = covEnrollReplaceRecorder(ctx, &calls)
	var capturedArgs []string
	var tokenText string
	covEnrollPairExecute(t, func(_ context.Context, args []string, _ io.Reader, out, errOut io.Writer) int {
		capturedArgs = append([]string(nil), args...)
		data, err := os.ReadFile(args[4])
		if err != nil {
			t.Fatal(err)
		}
		tokenText = string(data)
		covEnrollSaveRegistration(t, stateRoot, "machine_new")
		fmt.Fprintln(out, "paired output")
		fmt.Fprintln(errOut, "pair step")
		return 0
	})
	var out, errOut bytes.Buffer
	c := covEnrollPairCommand(t, ctx, &out, &errOut)
	enrollment := &config.LoginEnrollment{
		BootstrapToken: "one-shot-token",
		WorkspaceID:    "personal",
		ExpiresAt:      time.Now().Add(10 * time.Minute),
	}
	if err := pairLoginEnrollment(c, "https://api.example.test", enrollment); err != nil {
		t.Fatalf("pair login enrollment: %v", err)
	}
	if len(capturedArgs) != 5 || capturedArgs[0] != "bootstrap" || capturedArgs[1] != "--server" ||
		capturedArgs[2] != "https://api.example.test" || capturedArgs[3] != "--enrollment-token-file" ||
		filepath.Base(capturedArgs[4]) != "enrollment-token" {
		t.Fatalf("bootstrap args=%v, want no owner confirmation without an approving account", capturedArgs)
	}
	if tokenText != "one-shot-token" {
		t.Fatalf("token file held %q, want the enrollment token", tokenText)
	}
	if _, err := os.Stat(capturedArgs[4]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("token file survived pairing: stat err=%v", err)
	}
	if strings.Join(calls, ",") != "machine_new<machine_old" {
		t.Fatalf("old record replaced as %v, want machine_new<machine_old", calls)
	}
	if note := bootstrap.LoadReplacement(time.Now()); note != "" {
		t.Fatalf("replacement note kept after a successful pairing: %q", note)
	}
	if !strings.Contains(out.String(), "paired output") || !strings.Contains(errOut.String(), "pair step") {
		t.Fatalf("bootstrap output not shown: out=%q err=%q", out.String(), errOut.String())
	}
}

// A pairing that fails after the server accepted a record notes that record as unfinished (taking over the
// unfinished records of earlier attempts) and reports the bootstrap's own "pb: " line, never replacing the old record.
func TestCovEnrollPairLoginEnrollmentFailureNotesTheUnfinishedRecord(t *testing.T) {
	stateRoot := covEnrollPairState(t)
	covEnrollTrustReady(t)
	if err := bootstrap.SaveReplacement("machine_old_unfinished", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	var calls []string
	ctx = covEnrollReplaceRecorder(ctx, &calls)
	var capturedArgs []string
	var tokenText string
	covEnrollPairExecute(t, func(_ context.Context, args []string, _ io.Reader, _ io.Writer, errOut io.Writer) int {
		capturedArgs = append([]string(nil), args...)
		data, err := os.ReadFile(args[4])
		if err != nil {
			t.Fatal(err)
		}
		tokenText = string(data)
		covEnrollSaveRegistration(t, stateRoot, "machine_new")
		fmt.Fprintln(errOut, "pb: bootstrap exploded")
		return 1
	})
	var out, errOut bytes.Buffer
	c := covEnrollPairCommand(t, ctx, &out, &errOut)
	enrollment := &config.LoginEnrollment{
		BootstrapToken: "one-shot-token",
		WorkspaceID:    "personal",
		ExpiresAt:      time.Now().Add(10 * time.Minute),
	}
	err := pairLoginEnrollment(c, "https://api.example.test", enrollment)
	if err == nil || err.Error() != "bootstrap exploded" {
		t.Fatalf("failed pairing: err=%v, want the bootstrap's own line", err)
	}
	if len(capturedArgs) != 5 || capturedArgs[0] != "bootstrap" || capturedArgs[1] != "--server" ||
		capturedArgs[2] != "https://api.example.test" || capturedArgs[3] != "--enrollment-token-file" ||
		filepath.Base(capturedArgs[4]) != "enrollment-token" {
		t.Fatalf("bootstrap args=%v, want no confirmation without an approved account", capturedArgs)
	}
	if tokenText != "one-shot-token" {
		t.Fatalf("token file held %q, want the enrollment token", tokenText)
	}
	if strings.Join(calls, ",") != "machine_new<machine_old_unfinished" {
		t.Fatalf("earlier unfinished record taken over as %v, want machine_new<machine_old_unfinished", calls)
	}
	left := bootstrap.LoadReplacements(time.Now())
	if len(left) != 1 || left[0].MachineID != "machine_new" || !left[0].Unfinished {
		t.Fatalf("replacement note=%+v, want only the unfinished machine_new", left)
	}
	if !strings.Contains(errOut.String(), "pb: bootstrap exploded") {
		t.Fatalf("bootstrap failure not shown on stderr: %q", errOut.String())
	}
}

// pb login --name and --ssh-port reach the pairing that adds this computer.
func TestPairLoginEnrollmentPassesNameAndSSHPort(t *testing.T) {
	covEnrollPairState(t)
	var captured []string
	covEnrollPairExecute(t, func(_ context.Context, args []string, _ io.Reader, _, _ io.Writer) int {
		captured = append([]string(nil), args...)
		return 1 // only the arguments matter here
	})
	set := flag.NewFlagSet("login", flag.ContinueOnError)
	set.Bool("json", false, "")
	set.String("name", "studio", "")
	set.Uint("ssh-port", 2222, "")
	c := command.NewContext(set, strings.NewReader(""))
	c.Context, c.Writer, c.ErrWriter = t.Context(), &bytes.Buffer{}, &bytes.Buffer{}
	_ = pairLoginEnrollment(c, "https://api.example.test", &config.LoginEnrollment{BootstrapToken: "one-shot-token", ExpiresAt: time.Now().Add(10 * time.Minute)})
	if got := strings.Join(captured, " "); !strings.HasSuffix(got, " --name studio --ssh-port 2222") {
		t.Fatalf("bootstrap args=%q", got)
	}
}
