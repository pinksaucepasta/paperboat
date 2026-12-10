package installsource

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestInspectBuildUsesCallerVersionAndCandidateProbesTrimpathBinary(t *testing.T) {
	root := t.TempDir()
	binary := buildPaperboatFixture(t, root, "pb", runtime.GOOS, runtime.GOARCH)
	marker := filepath.Join(root, "executed")
	t.Setenv("PB_INSPECT_MARKER", marker)

	source, err := InspectBuild(binary, "signed-index-version")
	if err != nil {
		t.Fatal(err)
	}
	if source.Version != "signed-index-version" || source.Distribution != Custom || source.AutomaticUpdates {
		t.Fatalf("passive inspection source=%+v", source)
	}
	if source.Platform != runtime.GOOS || source.Architecture != runtime.GOARCH {
		t.Fatalf("inspected target=%s/%s, want %s/%s", source.Platform, source.Architecture, runtime.GOOS, runtime.GOARCH)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("passive build inspection executed candidate: stat marker err=%v", err)
	}

	candidate, err := InspectCandidate(context.Background(), binary)
	if err != nil {
		t.Fatal(err)
	}
	if candidate.Version != "fixture-version" || candidate.Distribution != Custom || candidate.AutomaticUpdates {
		t.Fatalf("candidate source=%+v", candidate)
	}
	if markerBytes, err := os.ReadFile(marker); err != nil || string(markerBytes) != "executed" {
		t.Fatalf("candidate probe marker=%q, err=%v", markerBytes, err)
	}

	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InspectBuild(path, "signed-index-version"); !errors.Is(err, ErrInput) {
		t.Fatalf("non-Paperboat Go executable accepted: %v", err)
	}

	textFile := filepath.Join(root, "not-a-go-binary")
	if err := os.WriteFile(textFile, []byte("not executable"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectBuild(textFile, "signed-index-version"); err == nil {
		t.Fatal("non-Go file accepted as a Paperboat executable")
	}
}

func TestInspectBuildRejectsPaperboatExecutableForAnotherPlatform(t *testing.T) {
	wrongPlatform := "windows"
	if runtime.GOOS == "windows" {
		wrongPlatform = "linux"
	}
	binary := buildPaperboatFixture(t, t.TempDir(), "pb-wrong-target", wrongPlatform, runtime.GOARCH)
	if _, err := InspectBuild(binary, "signed-index-version"); err == nil {
		t.Fatal("Paperboat executable for another platform was accepted")
	}
}

// A candidate that runs and fails says why: the exit status and its last stderr line, without control characters.
func TestInspectCandidateReportsWhyTheVersionProbeFailed(t *testing.T) {
	binary := buildPaperboatFixture(t, t.TempDir(), "pb", runtime.GOOS, runtime.GOARCH)
	t.Setenv("PB_PROBE_MODE", "refuse")
	_, err := InspectCandidate(context.Background(), binary)
	var probe *ProbeError
	if !errors.Is(err, ErrInput) || !errors.As(err, &probe) || probe.Status != 3 || probe.Stderr != "pb: [31mset up for another account" {
		t.Fatalf("probe error = %#v (%v)", probe, err)
	}
}

func TestInspectCandidateRejectsMalformedOversizedAndCanceledProbes(t *testing.T) {
	binary := buildPaperboatFixture(t, t.TempDir(), "pb", runtime.GOOS, runtime.GOARCH)
	for _, mode := range []string{"malformed", "duplicate", "trailing", "oversized"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("PB_PROBE_MODE", mode)
			if _, err := InspectCandidate(context.Background(), binary); !errors.Is(err, ErrInput) {
				t.Fatalf("invalid probe output accepted: %v", err)
			}
		})
	}
	t.Setenv("PB_PROBE_MODE", "timeout")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := InspectCandidate(ctx, binary); !errors.Is(err, ErrInput) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled probe error=%v", err)
	}
}

func TestInspectCandidateKeepsALocalFailureToRunTheProbe(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can run a file without the execute bit")
	}
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no execute bit; any .exe the user can read runs")
	}
	binary := buildPaperboatFixture(t, t.TempDir(), "pb", runtime.GOOS, runtime.GOARCH)
	if err := os.Chmod(binary, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectCandidate(context.Background(), binary); errors.Is(err, ErrInput) || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("a permission failure to run the probe is %v, want a local failure that is not ErrInput", err)
	}
}

func buildPaperboatFixture(t *testing.T, root, name, goos, goarch string) string {
	t.Helper()
	for _, directory := range []string{"cmd/pb", "internal/buildinfo"} {
		if err := os.MkdirAll(filepath.Join(root, directory), 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture("go.mod", "module github.com/pinksaucepasta/paperboat/cli\n\ngo 1.27.1\n")
	writeFixture("internal/buildinfo/buildinfo.go", "package buildinfo\nvar Version = \"dev\"\n")
	writeFixture("cmd/pb/main.go", `package main
import (
	"fmt"
	"os"
	"strings"
	"time"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
)
func main() {
	if marker := os.Getenv("PB_INSPECT_MARKER"); marker != "" {
		_ = os.WriteFile(marker, []byte("executed"), 0600)
	}
	switch os.Getenv("PB_PROBE_MODE") {
	case "refuse":
		fmt.Fprintln(os.Stderr, "first line")
		fmt.Fprintln(os.Stderr, "pb: \x1b[31mset up for another account\x07")
		os.Exit(3)
	case "timeout":
		time.Sleep(10 * time.Second)
		return
	case "slow":
		time.Sleep(6 * time.Second)
	case "malformed":
		fmt.Print("{")
		return
	case "duplicate":
		fmt.Print("{\"schema_version\":\"1.0\",\"schema_version\":\"1.0\",\"ok\":true,\"data\":{\"command\":\"pb\",\"version\":\"fixture-version\"}}")
		return
	case "trailing":
		fmt.Print("{\"schema_version\":\"1.0\",\"ok\":true,\"data\":{\"command\":\"pb\",\"version\":\"fixture-version\"}}{}")
		return
	case "oversized":
		_, _ = os.Stdout.Write([]byte(strings.Repeat("x", 4097)))
		return
	}
	fmt.Printf("{\"schema_version\":\"1.0\",\"ok\":true,\"data\":{\"command\":\"pb\",\"version\":%q}}", buildinfo.Version)
}
`)
	if goos == "windows" && filepath.Ext(name) == "" {
		name += ".exe"
	}
	binary := filepath.Join(root, name)
	ldflags := "-X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.Version=fixture-version"
	command := exec.Command("go", "build", "-trimpath", "-o", binary, "-ldflags", ldflags, "./cmd/pb")
	command.Dir = root
	command.Env = append(os.Environ(), "GOWORK=off", "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build %s/%s inspection fixture: %v: %s", goos, goarch, err, output)
	}
	return binary
}

// pb update --from stages a fresh copy and runs it once to read its version. On Windows that first run is held for
// Defender's scan (8.8 s measured three times on Windows test machine), which a 5 s probe budget turned into 'not a Paperboat
// executable'. The fixture answers after 6 s, as a scanned first run does.
func TestInspectCandidateWaitsForASlowFirstRun(t *testing.T) {
	binary := buildPaperboatFixture(t, t.TempDir(), "pb", runtime.GOOS, runtime.GOARCH)
	t.Setenv("PB_PROBE_MODE", "slow")
	candidate, err := InspectCandidate(context.Background(), binary)
	if err != nil || candidate.Version != "fixture-version" {
		t.Fatalf("a candidate that answers after 6 s was rejected: version=%q err=%v", candidate.Version, err)
	}
	// The fixture is quicker than the real scan (8.8 s); the budget keeps a wide margin above it.
	if inputProbeTimeout < 30*time.Second {
		t.Fatalf("probe budget %v is too close to the 8.8 s first-run scan measured on Windows", inputProbeTimeout)
	}
}
