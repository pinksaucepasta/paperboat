package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// Signed out, every command's --json refusal is authentication_required with the sign-in step (G-54).
func TestSignedOutJSONRefusalIsAuthenticationRequired(t *testing.T) {
	for _, command := range [][]string{
		{"machine", "list"},
		{"machine", "rename", "target", "other"},
		{"session", "list"},
		{"inbox", "path"},
		{"inbox", "set", os.TempDir()},
		{"config", "sync", "validate"},
		{"config", "sync", "apply", "--yes"},
		{"approve", "pbx"},
		{"resolve", "pbx"},
		{"status"},
		{"wait", "pbx"},
		{"bugreport"},
		{"recordings", "start"},
		{"recordings", "stop"},
		{"config", "local-access", "domain", "set", "pbx.test"},
		{"access", "tunnel", "pbx"},
	} {
		t.Run(strings.Join(command, " "), func(t *testing.T) {
			if command[0] == "config" && command[1] == "sync" {
				t.Setenv(localtestroot.EnvName, shorttemp.Dir(t)) // each init needs its own statedir.ConfigDir()
			}
			_, configPath := localDaemonReadinessTestConfig(t, false)
			isolateCommandCredentialLocation(t, shorttemp.Dir(t)) // xdg caches its config home at start; config sync refuses a symlinked path (macOS /var)
			var stdout, stderr bytes.Buffer
			if command[0] == "config" && command[1] == "sync" {
				// the review commands read the machine's source file first
				if code := run(t.Context(), []string{"--config", configPath, "--no-customization", "config", "sync", "init"}, &stdout, &stderr); code != 0 {
					t.Fatalf("config sync init code=%d stderr=%q", code, stderr.String())
				}
				stdout.Reset()
				stderr.Reset()
			}
			code := run(noServiceStart(t), append(append([]string{"--config", configPath, "--no-customization"}, command...), "--json"), &stdout, &stderr)
			var document struct {
				OK    bool `json:"ok"`
				Error struct {
					Code     string `json:"code"`
					Category string `json:"category"`
					Message  string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &document); err != nil {
				t.Fatalf("code=%d stdout=%q stderr=%q: %v", code, stdout.String(), stderr.String(), err)
			}
			if code == 0 || document.OK || document.Error.Code != "authentication_required" || document.Error.Category != "authentication" || !strings.Contains(document.Error.Message, "`pb login`") {
				t.Fatalf("code=%d error=%+v", code, document.Error)
			}
		})
	}
}

// noServiceStart keeps a command that finds no local service from installing a real one.
func noServiceStart(t *testing.T) context.Context {
	return withInstallDependencies(t.Context(), func(d *installDependencies) {
		d.installService = func(context.Context, string, string, string) error {
			return errors.Join(localapi.ErrTransportUnavailable, os.ErrNotExist)
		}
	})
}

// A computer that was added but whose service does not answer is told to start it.
func TestStoppedLocalServiceNamesServiceStart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("starting a stopped Windows service needs an administrator: its commands keep pb doctor --repair")
	}
	for _, command := range [][]string{{"approve", "pbx"}, {"resolve", "pbx"}, {"status"}, {"access", "tunnel", "pbx"}} {
		t.Run(strings.Join(command, " "), func(t *testing.T) {
			_, configPath := localDaemonReadinessTestConfig(t, true)
			isolateCommandCredentialLocation(t, shorttemp.Dir(t))
			var stdout, stderr bytes.Buffer
			code := run(noServiceStart(t), append(append([]string{"--config", configPath, "--no-customization"}, command...), "--json"), &stdout, &stderr)
			if code == 0 || !strings.Contains(stdout.String(), `"code":"service_not_running"`) || !strings.Contains(stdout.String(), "`pb service start`") {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
			}
		})
	}
}

// Signed in but never added, the step is pb setup: not "could not access local files", and not a sign-in.
func TestSignedInUnaddedComputerNamesSetup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a Windows command that cannot reach its service keeps pb doctor --repair")
	}
	for _, command := range [][]string{{"approve", "pbx"}, {"resolve", "pbx"}, {"status"}, {"access", "tunnel", "pbx"}} {
		t.Run(strings.Join(command, " "), func(t *testing.T) {
			if command[0] == "config" && command[1] == "sync" {
				t.Setenv(localtestroot.EnvName, shorttemp.Dir(t)) // each init needs its own statedir.ConfigDir()
			}
			_, configPath := localDaemonReadinessTestConfig(t, false)
			writeTestProfile(t, shorttemp.Dir(t), configPath, "https://api.paperboat.test")
			var stdout, stderr bytes.Buffer
			code := run(noServiceStart(t), append(append([]string{"--config", configPath, "--no-customization"}, command...), "--json"), &stdout, &stderr)
			if code == 0 || !strings.Contains(stdout.String(), `"code":"computer_not_added"`) || !strings.Contains(stdout.String(), "`pb setup`") {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
			}
		})
	}
}
