//go:build darwin || linux

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// failingInstall makes pb install fail inside hostruntimecmd.InstallRunningBinary on a verified copy of this
// executable: the server address is refused before any privileged step, so the failure carries a real cause.
func failingInstall(t *testing.T) context.Context {
	t.Helper()
	shorttemp.LocalRoot(t)
	home := shorttemp.Dir(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("XDG_RUNTIME_DIR", home)
	current, _, err := installsource.Current()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(current)
	if err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(home, "pb-copy")
	if err := os.WriteFile(executable, body, 0o700); err != nil { // owner-only: the installer refuses a group-writable one
		t.Fatal(err)
	}
	source, err := installsource.Inspect(executable, buildinfo.Version, buildinfo.Distribution)
	if err != nil {
		t.Fatal(err)
	}
	noSystemd := hostruntimecmd.NoSystemd
	t.Cleanup(func() { hostruntimecmd.NoSystemd = noSystemd })
	hostruntimecmd.NoSystemd = func() bool { return false } // the service path, never the binary-only install
	return withInstallDependencies(t.Context(), func(d *installDependencies) {
		d.runningSource = func() (string, installsource.Source, error) { return executable, source, nil }
		d.installExecutable = func(ctx context.Context, path string, source installsource.Source, _ string) (string, error) {
			return hostruntimecmd.InstallRunningBinary(ctx, path, source, "http://refused.example.test")
		}
	})
}

// installCauseText is what the refused server address leaves in the cause.
const installCauseText = `control URL "http://refused.example.test"`

// Three different install failures read the same "installing the Paperboat service failed" (2026-12-11 e2e): the
// cause must reach the JSON error and the terminal.
func TestFailedInstallShowsItsCause(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(failingInstall(t), []string{"--no-customization", "install", "--json"}, &stdout, &stderr); code == 0 {
		t.Fatal("the failed install exited 0")
	}
	var result cliJSONEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || result.Error == nil {
		t.Fatalf("no JSON error: %q", stdout.String())
	}
	if !strings.Contains(result.Error.Cause, installCauseText) {
		t.Fatalf("JSON cause = %q, want the install's cause", result.Error.Cause)
	}
	if strings.Contains(result.Error.Message, "refused.example.test") {
		t.Fatalf("the cause leaked into the fixed message: %q", result.Error.Message)
	}
	stdout.Reset()
	stderr.Reset()
	run(failingInstall(t), []string{"--no-customization", "install"}, &stdout, &stderr)
	if !strings.Contains(stderr.String(), "pb: cause: ") || !strings.Contains(stderr.String(), installCauseText) {
		t.Fatalf("stderr has no cause line: %q", stderr.String())
	}
}

// A failed install reaches the error tracker with its cause (2026-12-11: none of the three failures had an event).
func TestFailedInstallIsReportedWithItsCause(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var reader io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			gz, err := gzip.NewReader(r.Body)
			if err != nil {
				http.Error(w, "invalid compression", http.StatusBadRequest)
				return
			}
			defer gz.Close()
			reader = gz
		}
		body, _ := io.ReadAll(io.LimitReader(reader, 1<<20))
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	roots := filepath.Join(t.TempDir(), "sdk-test-roots.pem")
	if err := os.WriteFile(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: receiver.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, executable, "-test.run=^TestFailedInstallReporterChild$", "-test.timeout=15s")
	child.Env = append(os.Environ(), "PB_INSTALL_REPORTER_CHILD=1", "SSL_CERT_FILE="+roots, "SSL_CERT_DIR="+filepath.Dir(roots),
		"PB_SENTRY_ENABLED=true", "PB_SENTRY_DSN=https://public@"+strings.TrimPrefix(receiver.URL, "https://")+"/1",
		"PB_SENTRY_RELEASE=install-failure-test", "PB_SENTRY_LOGS_ENABLED=false", "PB_SENTRY_METRICS_ENABLED=false",
		"PB_SENTRY_TRACES_SAMPLE_RATE=0")
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("install reporter fixture failed: %s", output)
	}
	mu.Lock()
	defer mu.Unlock()
	all := strings.Join(bodies, "\n")
	if !strings.Contains(all, `"type":"event"`) {
		t.Fatal("the failed install sent no event to the tracker")
	}
	if !strings.Contains(all, "control URL") {
		t.Fatalf("the tracker event does not carry the install's cause: %s", all)
	}
}

func TestFailedInstallReporterChild(t *testing.T) {
	if os.Getenv("PB_INSTALL_REPORTER_CHILD") != "1" {
		t.Skip("isolated subprocess fixture")
	}
	reporter := errorreport.FromEnvironment()
	if !reporter.Enabled() {
		t.Fatal("production reporter did not enable")
	}
	restore := errorreport.Install(reporter)
	defer restore()
	var stdout, stderr bytes.Buffer
	if code := runWithReporter(failingInstall(t), []string{"--no-customization", "install", "--json"}, &stdout, &stderr, reporter); code == 0 {
		t.Fatal("the failed install exited 0")
	}
	reporter.Flush(t.Context())
}
