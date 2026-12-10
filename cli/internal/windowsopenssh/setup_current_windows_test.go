//go:build windows

package windowsopenssh

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// P-08 (main's TestOpenSSHSetupLeavesAnActiveGenerationAlone, for the one PaperboatSshd): rerunning pb setup or
// pb install over a healthy PaperboatSshd with this build's configuration changes nothing; a stopped or damaged one
// goes on to repair; a service whose health cannot be read is refused without writing anything.
func TestOpenSSHSetupLeavesAHealthyServiceAlone(t *testing.T) {
	runner := &inventoryRunner{}
	config := inventoryTestConfig(t, runner)
	config.OwnerSID = platformOwnerSID()
	config.InstallRoot = filepath.Join(t.TempDir(), "OpenSSH") // empty: a repair attempt fails verifying it
	result := resultForConfig(config)
	serviceConfig, err := managedServiceConfig(config, result)
	if err != nil {
		t.Fatal(err)
	}
	configPath, content, err := renderServiceConfig(serviceConfig)
	if err != nil {
		t.Fatal(err)
	}
	running := ServiceRecord{Name: ServiceName, Exists: true, State: "Running", ProcessID: 41,
		PathName: `"` + testSlot + `" daemon __windows-sshd-service`, StartName: "LocalSystem"}
	var health ServiceHealth
	var healthErr error
	restore := func() {
		runner.record = InventoryRecord{PaperboatService: running, ProgramFilesSSHD: BinaryRecord{
			Path: result.SSHDPath, Exists: true, Regular: true, SignatureValid: true, Publisher: "CN=Microsoft Corporation",
			Version: ApprovedVersion, Architecture: config.Architecture}}
		health = ServiceHealth{Service: running, Listeners: []ListenerRecord{
			{Address: "127.0.0.1", Port: config.Port, ProcessID: 41, ExecutablePath: result.SSHDPath},
			{Address: "::1", Port: config.Port, ProcessID: 41, ExecutablePath: result.SSHDPath},
		}}
		healthErr = nil
		for path, data := range map[string][]byte{configPath: content, serviceConfig.HostKey: []byte("host key")} {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	previous := loopbackHealth
	t.Cleanup(func() { loopbackHealth = previous })
	loopbackHealth = func(context.Context, Config, Result) (ServiceHealth, error) { return health, healthErr }
	setup := func() error {
		runner.calls = nil
		_, err := Setup(context.Background(), config)
		return err
	}

	restore()
	before := stateFiles(t, config.StateRoot)
	if err := setup(); err != nil {
		t.Fatalf("setup over a healthy service failed: %v", err)
	}
	if after := stateFiles(t, config.StateRoot); !maps.Equal(before, after) {
		t.Fatalf("setup over a healthy service changed its state:\nbefore %v\nafter  %v", before, after)
	}
	for _, call := range runner.calls {
		if !strings.EqualFold(call, "powershell.exe") {
			t.Fatalf("setup over a healthy service ran %s", call)
		}
	}

	for name, damage := range map[string]func(){
		"stopped":                   func() { runner.record.PaperboatService.State = "Stopped" },
		"missing a loopback family": func() { health.Listeners = health.Listeners[:1] },
		"config of another build":   func() { _ = os.WriteFile(configPath, []byte("# Managed by Paperboat.\nPort 22\n"), 0o600) },
		"host key deleted":          func() { _ = os.Remove(serviceConfig.HostKey) },
	} {
		restore()
		damage()
		// Repair starts by verifying the installed package, which the empty install root fails.
		if err := setup(); !errors.Is(err, ErrUntrustedBinary) {
			t.Errorf("%s: setup did not go on to repair: %v", name, err)
		}
	}

	restore()
	healthErr = errors.New("service manager unavailable")
	before = stateFiles(t, config.StateRoot)
	if err := setup(); !errors.Is(err, healthErr) || errors.Is(err, ErrUntrustedBinary) || !strings.Contains(err.Error(), "pb doctor --repair") {
		t.Fatalf("an unreadable service was not refused before repair: %v", err)
	}
	if after := stateFiles(t, config.StateRoot); !maps.Equal(before, after) {
		t.Fatalf("a refused setup changed state:\nbefore %v\nafter  %v", before, after)
	}
}

// stateFiles maps every file under root to its content and modification time.
func stateFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = string(data) + "@" + info.ModTime().String()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
