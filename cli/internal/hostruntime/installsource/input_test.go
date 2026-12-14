package installsource

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// Ported from the deleted TestInspectBuildUsesCallerVersionAndCandidateProbesTrimpathBinary
// (input_test.go at 6a15de71): InspectBuild and the candidate version probe are gone, so the
// live half is Inspect stamping the caller's version onto the source without executing the
// candidate. The candidate-probe and buildinfo module-rejection blocks tested deleted code.
func TestInspectBuildUsesCallerVersionAndCandidateProbesTrimpathBinary(t *testing.T) {
	root := t.TempDir()
	binary := buildInspectFixture(t, root, "pb")
	marker := filepath.Join(root, "executed")
	t.Setenv("PB_INSPECT_MARKER", marker)

	source, err := Inspect(binary, "signed-index-version", Custom)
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
		t.Fatalf("passive inspection executed candidate: stat marker err=%v", err)
	}

	textFile := filepath.Join(root, "not-a-go-binary")
	if err := os.WriteFile(textFile, []byte("not executable"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(textFile, "signed-index-version", Custom); err == nil {
		t.Fatal("non-Go file accepted as a Paperboat executable")
	}
}

// buildInspectFixture builds a tiny native executable whose only behaviour is writing the
// PB_INSPECT_MARKER file when run, so a test can prove inspection never executed it.
func buildInspectFixture(t *testing.T, root, name string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "cmd", "pb"), 0700); err != nil {
		t.Fatal(err)
	}
	writeFixture := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture("go.mod", "module fixture\n\ngo 1.27.1\n")
	writeFixture(filepath.Join("cmd", "pb", "main.go"), `package main

import "os"

func main() {
	if marker := os.Getenv("PB_INSPECT_MARKER"); marker != "" {
		_ = os.WriteFile(marker, []byte("executed"), 0600)
	}
}
`)
	if runtime.GOOS == "windows" && filepath.Ext(name) == "" {
		name += ".exe"
	}
	binary := filepath.Join(root, name)
	command := exec.Command("go", "build", "-trimpath", "-o", binary, "./cmd/pb")
	command.Dir = root
	command.Env = append(os.Environ(), "GOWORK=off", "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build %s/%s inspection fixture: %v: %s", runtime.GOOS, runtime.GOARCH, err, output)
	}
	return binary
}
