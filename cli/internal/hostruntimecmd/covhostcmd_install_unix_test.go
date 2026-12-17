//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
)

// TestCovHostCmdInstallServiceAsRootPropagatesInstallErrorAndSwallowsManualsError pins the root
// step's contract: an install failure is returned and the manuals are not attempted; a manuals
// failure after a successful install is reported on stderr but swallowed (the service is already
// installed); the step runs under umask 022.
func TestCovHostCmdInstallServiceAsRootPropagatesInstallErrorAndSwallowsManualsError(t *testing.T) {
	for _, scenario := range []string{"install-error", "manuals-error-swallowed", "success"} {
		t.Run(scenario, func(t *testing.T) {
			rec := &covHostCmdInstallRecorder{}
			installErr := errors.New("covhostcmd: install step failed")
			manualsErr := errors.New("covhostcmd: manuals step failed")
			switch scenario {
			case "install-error":
				rec.installErr = installErr
			case "manuals-error-swallowed":
				rec.manualsErr = manualsErr
			}
			covHostCmdSwapInstallSeams(t, rec)
			previousUmask := syscall.Umask(0o077)
			t.Cleanup(func() { syscall.Umask(previousUmask) })

			var err error
			stderr := covHostCmdCaptureStderr(t, func() {
				err = installServiceAsRoot(context.Background(), hostinstall.ServiceRequest{Executable: "/tmp/pb", ControlURL: "https://control.example.test"})
			})
			if got := syscall.Umask(0o077); got != 0o022 {
				t.Fatalf("installServiceAsRoot left umask %#o, want 022", got)
			}
			switch scenario {
			case "install-error":
				if !errors.Is(err, installErr) {
					t.Fatalf("install error not propagated: %v", err)
				}
				if rec.manualsCalls != 0 || strings.Join(rec.order, ",") != "install" {
					t.Fatalf("manuals attempted after failed install: order=%v", rec.order)
				}
				if stderr != "" {
					t.Fatalf("failed install wrote to stderr: %q", stderr)
				}
			case "manuals-error-swallowed":
				if err != nil {
					t.Fatalf("manuals error escaped a successful install: %v", err)
				}
				if rec.manualsCalls != 1 || rec.manualDir != hostinstall.ManualDirectory || strings.Join(rec.order, ",") != "install,manuals,trust" {
					t.Fatalf("manuals not attempted after install: calls=%d dir=%q order=%v", rec.manualsCalls, rec.manualDir, rec.order)
				}
				if !strings.Contains(stderr, "manuals could not be installed") || !strings.Contains(stderr, manualsErr.Error()) {
					t.Fatalf("swallowed manuals error not reported on stderr: %q", stderr)
				}
			case "success":
				if err != nil {
					t.Fatalf("successful install refused: %v", err)
				}
				if rec.installCalls != 1 || rec.manualsCalls != 1 || rec.request.Executable != "/tmp/pb" || stderr != "" {
					t.Fatalf("install dispatch lost: %+v stderr=%q", rec, stderr)
				}
			}
		})
	}
}

// TestCovHostCmdRunServiceCommandBadArgCount: anything but exactly one operation argument is a
// usage error, checked before the privilege gate, and dispatches nothing at any uid.
func TestCovHostCmdRunServiceCommandBadArgCount(t *testing.T) {
	rec := &covHostCmdInstallRecorder{}
	covHostCmdSwapInstallSeams(t, rec)
	for _, args := range [][]string{nil, {}, {"install", "extra"}} {
		err := runServiceCommand(context.Background(), args, strings.NewReader(covHostCmdValidServiceRequestJSON()), io.Discard, io.Discard)
		if _, usage := err.(serviceUsageError); !usage || err.Error() != "usage: __runtime-service install|uninstall|browser-domain|reload" {
			t.Fatalf("args %v: err=%v, want the usage error", args, err)
		}
	}
	if rec.installCalls != 0 || rec.manualsCalls != 0 || rec.uninstallCalls != 0 {
		t.Fatalf("bad argument count dispatched a step: %+v", rec)
	}
}

// TestCovHostCmdRunServiceCommandRefusesNonRoot: without root every operation — install, uninstall
// and even an unknown one — is refused with ErrNotPrivileged and nothing is dispatched. The root
// half below covers what root gets instead.
func TestCovHostCmdRunServiceCommandRefusesNonRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a non-root user: the privileged dispatch is covered by the root test")
	}
	rec := &covHostCmdInstallRecorder{}
	covHostCmdSwapInstallSeams(t, rec)
	for _, op := range []string{"install", "uninstall", "bogus"} {
		err := runServiceCommand(context.Background(), []string{op}, strings.NewReader(covHostCmdValidServiceRequestJSON()), io.Discard, io.Discard)
		if !errors.Is(err, hostinstall.ErrNotPrivileged) {
			t.Fatalf("op %q as non-root: err=%v, want ErrNotPrivileged", op, err)
		}
	}
	if rec.installCalls != 0 || rec.manualsCalls != 0 || rec.uninstallCalls != 0 {
		t.Fatalf("non-root invocation dispatched a step: %+v", rec)
	}
}

// TestCovHostCmdRunServiceCommandRootDispatch covers the reachable-as-root refusals and dispatch:
// unknown operation, malformed install request (nothing installed), a valid install request decoded
// and passed through, an install failure propagated without manuals, and uninstall result
// propagation.
func TestCovHostCmdRunServiceCommandRootDispatch(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: privileged service dispatch")
	}
	previousUmask := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(previousUmask) })

	t.Run("unknown-op", func(t *testing.T) {
		rec := &covHostCmdInstallRecorder{}
		covHostCmdSwapInstallSeams(t, rec)
		err := runServiceCommand(context.Background(), []string{"bogus"}, strings.NewReader(""), io.Discard, io.Discard)
		if _, usage := err.(serviceUsageError); !usage || err.Error() != `unknown service operation "bogus"` {
			t.Fatalf("unknown op: err=%v, want the unknown-operation usage error", err)
		}
		if rec.installCalls != 0 || rec.manualsCalls != 0 || rec.uninstallCalls != 0 {
			t.Fatalf("unknown op dispatched a step: %+v", rec)
		}
	})
	t.Run("install-bad-json", func(t *testing.T) {
		rec := &covHostCmdInstallRecorder{}
		covHostCmdSwapInstallSeams(t, rec)
		err := runServiceCommand(context.Background(), []string{"install"}, strings.NewReader("{not-json"), io.Discard, io.Discard)
		if !errors.Is(err, hostinstall.ErrInvalidRequest) {
			t.Fatalf("malformed install request: err=%v, want ErrInvalidRequest", err)
		}
		if rec.installCalls != 0 || rec.manualsCalls != 0 || rec.uninstallCalls != 0 {
			t.Fatalf("malformed request dispatched a step: %+v", rec)
		}
	})
	t.Run("install-valid", func(t *testing.T) {
		rec := &covHostCmdInstallRecorder{}
		covHostCmdSwapInstallSeams(t, rec)
		err := runServiceCommand(context.Background(), []string{"install"}, strings.NewReader(covHostCmdValidServiceRequestJSON()), io.Discard, io.Discard)
		if err != nil {
			t.Fatalf("valid install request refused: %v", err)
		}
		if rec.installCalls != 1 || rec.uninstallCalls != 0 || rec.manualsCalls != 1 || rec.manualDir != hostinstall.ManualDirectory || strings.Join(rec.order, ",") != "install,manuals,trust" {
			t.Fatalf("install dispatch wrong: %+v order=%v", rec, rec.order)
		}
		if rec.request.Executable != "/tmp/pb" || rec.request.ControlURL != "https://control.example.test" || rec.request.Source.Platform != runtime.GOOS || rec.request.Source.Architecture != runtime.GOARCH {
			t.Fatalf("decoded request not passed to the install step: %+v", rec.request)
		}
	})
	t.Run("install-service-error", func(t *testing.T) {
		rec := &covHostCmdInstallRecorder{installErr: errors.New("covhostcmd: install step failed")}
		covHostCmdSwapInstallSeams(t, rec)
		err := runServiceCommand(context.Background(), []string{"install"}, strings.NewReader(covHostCmdValidServiceRequestJSON()), io.Discard, io.Discard)
		if !errors.Is(err, rec.installErr) {
			t.Fatalf("install error not propagated: %v", err)
		}
		if rec.manualsCalls != 0 {
			t.Fatalf("manuals attempted after failed install: %+v", rec)
		}
	})
	t.Run("uninstall-error", func(t *testing.T) {
		rec := &covHostCmdInstallRecorder{uninstallErr: errors.New("covhostcmd: uninstall step failed")}
		covHostCmdSwapInstallSeams(t, rec)
		err := runServiceCommand(context.Background(), []string{"uninstall"}, strings.NewReader(""), io.Discard, io.Discard)
		if !errors.Is(err, rec.uninstallErr) {
			t.Fatalf("uninstall error not propagated: %v", err)
		}
		if rec.uninstallCalls != 1 || rec.installCalls != 0 || rec.manualsCalls != 0 {
			t.Fatalf("uninstall dispatch wrong: %+v", rec)
		}
	})
	t.Run("uninstall-success", func(t *testing.T) {
		rec := &covHostCmdInstallRecorder{}
		covHostCmdSwapInstallSeams(t, rec)
		if err := runServiceCommand(context.Background(), []string{"uninstall"}, strings.NewReader(""), io.Discard, io.Discard); err != nil {
			t.Fatalf("uninstall refused: %v", err)
		}
		if rec.uninstallCalls != 1 || rec.installCalls != 0 {
			t.Fatalf("uninstall dispatch wrong: %+v", rec)
		}
	})
}

// covHostCmdInstallRecorder records the root install steps the service commands dispatch to.
type covHostCmdInstallRecorder struct {
	installErr     error
	manualsErr     error
	uninstallErr   error
	installCalls   int
	manualsCalls   int
	uninstallCalls int
	manualDir      string
	request        hostinstall.ServiceRequest
	order          []string
}

func covHostCmdSwapInstallSeams(t *testing.T, rec *covHostCmdInstallRecorder) {
	t.Helper()
	oldInstall, oldManuals, oldUninstall, oldTrust := installHostService, installSystemManuals, uninstallHostService, askBrowserTrust
	t.Cleanup(func() {
		installHostService, installSystemManuals, uninstallHostService, askBrowserTrust = oldInstall, oldManuals, oldUninstall, oldTrust
	})
	// The macOS install's certificate prompt (golden 2026-12-17: install never asked, then said it wasn't approved).
	askBrowserTrust = func(context.Context) { rec.order = append(rec.order, "trust") }
	installHostService = func(ctx context.Context, request hostinstall.ServiceRequest, progress func(string)) error {
		rec.installCalls++
		rec.order = append(rec.order, "install")
		rec.request = request
		return rec.installErr
	}
	installSystemManuals = func(directory string) error {
		rec.manualsCalls++
		rec.manualDir = directory
		rec.order = append(rec.order, "manuals")
		return rec.manualsErr
	}
	uninstallHostService = func(ctx context.Context) error {
		rec.uninstallCalls++
		rec.order = append(rec.order, "uninstall")
		return rec.uninstallErr
	}
}

// covHostCmdCaptureStderr runs fn with os.Stderr redirected to a pipe and returns what was written.
// The output is a single short line, well under the pipe buffer.
func covHostCmdCaptureStderr(t *testing.T, fn func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = writer
	defer func() { os.Stderr = old }()
	fn()
	os.Stderr = old
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func covHostCmdValidServiceRequestJSON() string {
	source := `{"version":"2026.12.9","platform":"` + runtime.GOOS + `","architecture":"` + runtime.GOARCH + `","distribution":"custom","sha256":"` + strings.Repeat("ab", 32) + `","length":10}`
	return `{"executable":"/tmp/pb","control_url":"https://control.example.test","source":` + source + `}`
}
