//go:build linux || darwin

package daemoncmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipeenroll"
)

// covDaemonCmdWriteSetupScript is a stand-in `pb setup --enroll-only`: it echoes its arguments and the given lines
// and exits with the given code. The lines must not contain a single quote.
func covDaemonCmdWriteSetupScript(t *testing.T, stdout, stderr string, exitCode int) string {
	t.Helper()
	var script strings.Builder
	script.WriteString("#!/bin/sh\nprintf 'args: %s\\n' \"$*\"\n")
	if stdout != "" {
		fmt.Fprintf(&script, "printf '%%s\\n' '%s'\n", stdout)
	}
	if stderr != "" {
		fmt.Fprintf(&script, "printf '%%s\\n' '%s' >&2\n", stderr)
	}
	fmt.Fprintf(&script, "exit %d\n", exitCode)
	path := filepath.Join(t.TempDir(), "pb-setup-cov")
	if err := os.WriteFile(path, []byte(script.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// The production setup runs this executable as `setup --enroll-only --state-root <root>` with its output in the logs.
// The server's final refusal (recipeenroll.SetupRefusedExit, the refusal JSON last) comes back as a NotKeptError
// carrying the server's sentence so root revokes the session; any other failure stays a generic "add this machine".
func TestCovDaemonCmdProductionRecipeEnrollStepsSetupMapsExitCodes(t *testing.T) {
	unusedLoader := func() (*config.Config, error) { return nil, errors.New("loadConfig is not used here") }
	refusal := "This machine is already registered in Paperboat; a recipe install only adds new machines. Run pb uninstall, then the recipe install again."
	refusalLine, err := json.Marshal(recipeenroll.SetupRefusal{Message: refusal})
	if err != nil {
		t.Fatal(err)
	}
	generalRefusal := "The server refused to add this machine; the Paperboat service log has its answer."
	for _, test := range []struct {
		name           string
		stdout, stderr string
		exit           int
		wantRefusal    string // non-empty: a NotKeptError{Refused: true} with this message
		wantGeneric    bool   // a generic failure: not a NotKeptError
	}{
		{"the refusal sentence is kept", "progress line\n" + string(refusalLine), "diagnostics on stderr", recipeenroll.SetupRefusedExit, refusal, false},
		{"a refusal without its sentence gets the general one", "progress line only", "", recipeenroll.SetupRefusedExit, generalRefusal, false},
		{"any other exit is a generic setup failure", "boom", "", 1, "", true},
		{"exit zero adds the machine", "machine added", "", 0, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			logs := &covDaemonCmdLogs{}
			runtimeRoot := filepath.Join(t.TempDir(), "runtime")
			steps := productionRecipeEnrollSteps(unusedLoader, covDaemonCmdWriteSetupScript(t, test.stdout, test.stderr, test.exit), runtimeRoot, logs)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			err := steps.setup(ctx, "web 1")
			if want := "args: setup --enroll-only --state-root " + runtimeRoot + " --name=web 1"; !strings.Contains(logs.String(), want) {
				t.Fatalf("setup ran without %q; logs = %q", want, logs.String())
			}
			if test.stderr != "" && !strings.Contains(logs.String(), test.stderr) {
				t.Fatalf("setup's stderr missing from the logs: %q", logs.String())
			}
			var notKept *recipeenv.NotKeptError
			switch {
			case test.wantRefusal != "":
				if !errors.As(err, &notKept) || !notKept.Refused || notKept.Message != test.wantRefusal {
					t.Fatalf("setup err = %v (%+v), want the refusal %q", err, notKept, test.wantRefusal)
				}
			case test.wantGeneric:
				if err == nil || errors.As(err, &notKept) || !strings.Contains(err.Error(), "add this machine (pb setup)") || !strings.Contains(err.Error(), "exit status 1") {
					t.Fatalf("setup err = %v, want a generic add-this-machine failure", err)
				}
			default:
				if err != nil {
					t.Fatalf("setup: %v", err)
				}
				if !strings.Contains(logs.String(), test.stdout) {
					t.Fatalf("setup's stdout missing from the logs: %q", logs.String())
				}
			}
		})
	}
}

// covDaemonCmdLogs is a log sink safe for the two copy goroutines exec starts when stdout and stderr differ.
type covDaemonCmdLogs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *covDaemonCmdLogs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *covDaemonCmdLogs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}
