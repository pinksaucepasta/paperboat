//go:build windows

package runtime

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"golang.org/x/sys/windows/registry"
)

func covR3win06ManagedSSHHost(t *testing.T) *managedssh.Host {
	t.Helper()
	host, err := managedssh.NewHost(managedssh.HostConfig{ProbeTimeout: time.Second, DialTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return host
}

// covR3win06ListenLoopback listens on a free loopback port; the caller closes the listener.
func covR3win06ListenLoopback(t *testing.T) (net.Listener, uint16) {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	return listener, uint16(listener.Addr().(*net.TCPAddr).Port)
}

// covR3win06ReservePort returns a loopback port that was free and is now closed (nothing listens on it).
func covR3win06ReservePort(t *testing.T) uint16 {
	t.Helper()
	listener, port := covR3win06ListenLoopback(t)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// covR3win06SetBase points statedir at a fresh temp base (restored by Cleanup) with an ssh/hostkeys
// directory, writing a host key there when withHostKey. It returns the written key line ("" when none).
func covR3win06SetBase(t *testing.T, withHostKey bool) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	restore := statedir.SetBaseForTest(base, filepath.Join(base, "run"))
	t.Cleanup(restore)
	hostKeys := filepath.Join(base, "ssh", "hostkeys")
	if err := os.MkdirAll(hostKeys, 0o700); err != nil {
		t.Fatal(err)
	}
	if !withHostKey {
		return ""
	}
	return writeHostKey(t, hostKeys)
}

func covR3win06Registration(port uint16) runtimeidentity.Registration {
	return runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 1, SSHUser: "owner", SSHPort: port}
}

func TestCovR3Win06ProductionManagedSSHRefusesIncompleteRegistration(t *testing.T) {
	// A listening port and a written host key, so every subtest would succeed if its guard were dropped.
	listener, port := covR3win06ListenLoopback(t)
	defer listener.Close()
	covR3win06SetBase(t, true)
	cases := []struct {
		name            string
		reg             runtimeidentity.Registration
		identity        managedSSHIdentitySource
		wantUnavailable bool
	}{
		{name: "empty machine id", reg: runtimeidentity.Registration{InstallationGeneration: 1, SSHUser: "owner", SSHPort: port}, identity: revocationTestAuth{}, wantUnavailable: true},
		{name: "zero installation generation", reg: runtimeidentity.Registration{MachineID: "machine_1", SSHUser: "owner", SSHPort: port}, identity: revocationTestAuth{}, wantUnavailable: true},
		{name: "nil identity", reg: covR3win06Registration(port), identity: nil, wantUnavailable: true},
		{name: "no ssh port and no ssh user", reg: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 1}, identity: revocationTestAuth{}, wantUnavailable: false},
		{name: "port without user", reg: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 1, SSHPort: port}, identity: revocationTestAuth{}, wantUnavailable: true},
		{name: "user without port", reg: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 1, SSHUser: "owner"}, identity: revocationTestAuth{}, wantUnavailable: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, err := initializeProductionManagedSSH(context.Background(), covR3win06ManagedSSHHost(t), "https://example.test", http.DefaultTransport, tc.reg, tc.identity, nil, 1, 0, nil)
			if svc != nil {
				t.Fatalf("service=%T, want nil", svc)
			}
			if tc.wantUnavailable {
				if !errors.Is(err, ErrManagedSSHUnavailable) {
					t.Fatalf("err=%v, want ErrManagedSSHUnavailable", err)
				}
			} else if err != nil {
				t.Fatalf("err=%v, want nil (managed SSH not configured)", err)
			}
		})
	}
}

func TestCovR3Win06ProductionManagedSSHRetriesUntilSshdListens(t *testing.T) {
	t.Run("listener starts late", func(t *testing.T) {
		line := covR3win06SetBase(t, true)
		port := covR3win06ReservePort(t)
		host := covR3win06ManagedSSHHost(t)
		started := make(chan net.Listener, 1)
		release := make(chan struct{})
		go func() {
			// Past the first failed probe and its 250 ms retry wait, in sleeps of at most 100 ms.
			for range 6 {
				time.Sleep(100 * time.Millisecond)
			}
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: int(port)})
			if err != nil {
				t.Errorf("late listener: %v", err)
				close(started)
				return
			}
			started <- listener
			<-release
			_ = listener.Close()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		start := time.Now()
		svc, err := initializeProductionManagedSSH(ctx, host, "https://example.test", http.DefaultTransport, covR3win06Registration(port), revocationTestAuth{}, nil, 3, 7, nil)
		elapsed := time.Since(start)
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("late listener never started")
		}
		close(release)
		if err != nil {
			t.Fatalf("initialize before the late listener: %v", err)
		}
		if elapsed < 400*time.Millisecond {
			t.Fatalf("initialize returned in %s, before a retried probe could see the late listener", elapsed)
		}
		reconciler, ok := svc.(*managedSSHKeyReconciler)
		if !ok {
			t.Fatalf("service=%T, want *managedSSHKeyReconciler", svc)
		}
		if len(reconciler.publicKeys) != 1 || reconciler.publicKeys[0] != strings.TrimSpace(line) {
			t.Fatalf("publicKeys=%q, want the written host key", reconciler.publicKeys)
		}
		if reconciler.workerGeneration != 3 {
			t.Fatalf("workerGeneration=%d, want 3", reconciler.workerGeneration)
		}
		target, ok := host.Target()
		if !ok || target.Generation != 7 || target.Port != port {
			t.Fatalf("target=%+v ok=%t, want generation 7 (worker epoch) port %d", target, ok, port)
		}
	})

	t.Run("no listener respects the parent deadline", func(t *testing.T) {
		port := covR3win06ReservePort(t)
		host := covR3win06ManagedSSHHost(t)
		ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
		defer cancel()
		start := time.Now()
		svc, err := initializeProductionManagedSSH(ctx, host, "https://example.test", http.DefaultTransport, covR3win06Registration(port), revocationTestAuth{}, nil, 1, 0, nil)
		elapsed := time.Since(start)
		if svc != nil {
			t.Fatalf("service=%T, want nil", svc)
		}
		if !errors.Is(err, ErrManagedSSHUnavailable) {
			t.Fatalf("err=%v, want ErrManagedSSHUnavailable", err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err=%v, want the parent deadline preserved", err)
		}
		if elapsed >= 5*time.Second {
			t.Fatalf("took %s; the retry window must follow the parent context, not the full 30 s", elapsed)
		}
		if _, ok := host.Target(); ok {
			t.Fatal("a target was published for a port nobody listens on")
		}
	})

	t.Run("listener without host key", func(t *testing.T) {
		covR3win06SetBase(t, false)
		listener, port := covR3win06ListenLoopback(t)
		defer listener.Close()
		host := covR3win06ManagedSSHHost(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		svc, err := initializeProductionManagedSSH(ctx, host, "https://example.test", http.DefaultTransport, covR3win06Registration(port), revocationTestAuth{}, nil, 1, 0, nil)
		if svc != nil {
			t.Fatalf("service=%T, want nil", svc)
		}
		if !errors.Is(err, ErrManagedSSHUnavailable) {
			t.Fatalf("err=%v, want ErrManagedSSHUnavailable", err)
		}
		if target, ok := host.Target(); !ok || target.Port != port {
			t.Fatalf("target=%+v ok=%t, want the probed port %d (the refusal must be at host-key reading)", target, ok, port)
		}
	})

	t.Run("zero worker generation", func(t *testing.T) {
		covR3win06SetBase(t, true)
		listener, port := covR3win06ListenLoopback(t)
		defer listener.Close()
		host := covR3win06ManagedSSHHost(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		svc, err := initializeProductionManagedSSH(ctx, host, "https://example.test", http.DefaultTransport, covR3win06Registration(port), revocationTestAuth{}, nil, 0, 0, nil)
		if svc != nil {
			t.Fatalf("service=%T, want nil", svc)
		}
		if !errors.Is(err, ErrManagedSSHUnavailable) {
			t.Fatalf("err=%v, want ErrManagedSSHUnavailable", err)
		}
		if target, ok := host.Target(); !ok || target.Port != port {
			t.Fatalf("target=%+v ok=%t, want the probed port %d (the refusal must be the zero generation)", target, ok, port)
		}
	})
}

func TestCovR3Win06ValidatedMachineShell(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	shell := filepath.Join(dir, "shell.exe")
	if err := os.WriteFile(shell, []byte("shell"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := validatedMachineShell(shell); err != nil || got != shell {
		t.Fatalf("shell=%q err=%v, want the file unchanged", got, err)
	}
	t.Run("empty path is the machine's PowerShell", func(t *testing.T) {
		t.Setenv("ComSpec", shell) // no longer asked
		t.Setenv("ProgramFiles", dir)
		want, err := machineInteractiveShell()
		if err != nil {
			t.Fatal(err)
		}
		if base := strings.ToLower(filepath.Base(want)); base != "pwsh.exe" && base != "powershell.exe" {
			t.Fatalf("interactive shell %q, want PowerShell", want)
		}
		for _, blank := range []string{"", "  "} {
			if got, err := validatedMachineShell(blank); err != nil || got != want {
				t.Fatalf("path %q: shell=%q err=%v, want %q", blank, got, err, want)
			}
		}
	})
	t.Run("PowerShell 7, else Windows PowerShell, else cmd.exe", func(t *testing.T) {
		programFiles, system, custom := t.TempDir(), t.TempDir(), t.TempDir()
		record := `Software\Paperboat-test-` + rand.Text()
		t.Cleanup(func() { _ = registry.DeleteKey(registry.CURRENT_USER, record) }) // last, once its subkeys are gone
		for name, values := range map[string][2]string{"stable": {"7.4.0", custom + `\`}, "preview": {"7.5.0-preview.1", t.TempDir()}} {
			key, _, err := registry.CreateKey(registry.CURRENT_USER, record+`\`+name, registry.SET_VALUE)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = registry.DeleteKey(registry.CURRENT_USER, record+`\`+name) })
			if err := errors.Join(key.SetStringValue("SemanticVersion", values[0]), key.SetStringValue("InstallLocation", values[1]), key.Close()); err != nil {
				t.Fatal(err)
			}
		}
		installed := installedPowerShells(registry.CURRENT_USER, record)
		if len(installed) != 1 || installed[0] != custom {
			t.Fatalf("installed PowerShells %q, want %q", installed, custom)
		}
		place := func(path string) string {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("shell"), 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		}
		expect := func(want string) {
			t.Helper()
			if got := interactiveShell(programFiles, system, installed); got != want {
				t.Fatalf("shell=%q, want %q", got, want)
			}
		}
		expect(filepath.Join(system, "cmd.exe"))
		windowsPowerShell := place(filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"))
		expect(windowsPowerShell)
		expect(place(filepath.Join(custom, "pwsh.exe")))
		expect(place(filepath.Join(programFiles, "PowerShell", "7", "pwsh.exe")))
	})
	t.Run("symlink to a file", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "shell-link.exe")
		if err := os.Symlink(shell, link); err != nil {
			t.Skipf("cannot create a symlink on this runner: %v", err)
		}
		if _, err := validatedMachineShell(link); !errors.Is(err, ErrProductionInvalid) {
			t.Fatalf("symlink shell err=%v, want ErrProductionInvalid", err)
		}
	})
	for _, tc := range []struct {
		name, path string
	}{
		{name: "relative", path: "shell.exe"},
		{name: "non-canonical", path: shell + string(os.PathSeparator) + "."},
		{name: "missing", path: filepath.Join(dir, "missing.exe")},
		{name: "directory", path: dir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validatedMachineShell(tc.path); !errors.Is(err, ErrProductionInvalid) {
				t.Fatalf("path %q: err=%v, want ErrProductionInvalid", tc.path, err)
			}
		})
	}
}

func TestCovR3Win06ValidateMachineWorkspace(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := validateMachineWorkspace(root); err != nil {
		t.Fatalf("valid workspace: %v", err)
	}
	file := filepath.Join(root, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path string
	}{
		{name: "relative", path: "workspace"},
		{name: "non-canonical", path: root + string(os.PathSeparator) + "."},
		{name: "missing", path: filepath.Join(root, "missing")},
		{name: "file not directory", path: file},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateMachineWorkspace(tc.path); !errors.Is(err, ErrProductionInvalid) {
				t.Fatalf("path %q: err=%v, want ErrProductionInvalid", tc.path, err)
			}
		})
	}
	// A junction in a parent component is refused, like a symlink component on Unix (EvalSymlinks).
	t.Run("junction in a parent component", func(t *testing.T) {
		target := filepath.Join(root, "target")
		if err := os.Mkdir(filepath.Join(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(target, "workspace"), 0o755); err != nil {
			t.Fatal(err)
		}
		junction := filepath.Join(root, "junction")
		if output, err := exec.Command("cmd", "/c", "mklink", "/J", junction, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J: %v: %s", err, output)
		}
		if err := validateMachineWorkspace(filepath.Join(junction, "workspace")); !errors.Is(err, ErrProductionInvalid) {
			t.Fatalf("workspace under a junction err=%v, want ErrProductionInvalid", err)
		}
		if err := validateMachineWorkspace(junction); !errors.Is(err, ErrProductionInvalid) {
			t.Fatalf("junction workspace err=%v, want ErrProductionInvalid", err)
		}
		if err := validateMachineWorkspace(filepath.Join(target, "workspace")); err != nil {
			t.Fatalf("real workspace: %v", err)
		}
	})
	t.Run("symlink to a directory", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "workspace-link")
		if err := os.Symlink(root, link); err != nil {
			t.Skipf("cannot create a symlink on this runner: %v", err)
		}
		if err := validateMachineWorkspace(link); !errors.Is(err, ErrProductionInvalid) {
			t.Fatalf("symlink workspace err=%v, want ErrProductionInvalid", err)
		}
	})
}

func TestCovR3Win06CleanupProductionManagedSSH(t *testing.T) {
	covR3win06SetBase(t, false)
	previous := newWindowsAuthorizedKeysClient
	t.Cleanup(func() { newWindowsAuthorizedKeysClient = previous })
	recorder := &recordingWindowsAuthorizedKeysClient{}
	calls := 0
	newWindowsAuthorizedKeysClient = func(timeout time.Duration) (windowsAuthorizedKeysClient, error) {
		calls++
		if timeout != 5*time.Second {
			t.Errorf("client timeout=%s, want 5s", timeout)
		}
		return recorder, nil
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := cleanupProductionManagedSSH(cancelled, runtimeidentity.Registration{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled cleanup err=%v, want context.Canceled", err)
	}
	if calls != 0 {
		t.Fatalf("client factory calls=%d after a refused cleanup, want 0", calls)
	}

	recorder.signed = "preset"
	if err := cleanupProductionManagedSSH(context.Background(), runtimeidentity.Registration{}); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if calls != 1 {
		t.Fatalf("client factory calls=%d, want 1", calls)
	}
	if recorder.signed != "" {
		t.Fatalf("signed=%q, want \"\" (every managed CA removed)", recorder.signed)
	}
	if !recorder.deadline {
		t.Fatal("authorized-keys call carried no deadline")
	}

	covR3win06CleanupErr := errors.New("covR3win06 recorder failure")
	recorder.err = covR3win06CleanupErr
	if err := cleanupProductionManagedSSH(context.Background(), runtimeidentity.Registration{}); !errors.Is(err, covR3win06CleanupErr) {
		t.Fatalf("cleanup err=%v, want the recorder error propagated", err)
	}
}
