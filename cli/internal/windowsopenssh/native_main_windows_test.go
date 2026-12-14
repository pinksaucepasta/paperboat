//go:build windows

package windowsopenssh

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// The native tests install the Paperboat service cleanly without enrollment:
// service name, the service SID, a state root under ProgramData, a test port. Production's
// service entry point (`pb daemon __windows-sshd-service`) reads an enrolled install; here the test
// binary is the service executable and answers that command line from nativeFixture, so no enrollment is needed.
type nativeFixture struct{ OwnerSID, StateRoot string }

func nativeFixturePath() string {
	programData := os.Getenv("ProgramData")
	if programData == "" {
		programData = `C:\ProgramData`
	}
	return filepath.Join(programData, "Paperboat", "native-ssh-test", "fixture.json")
}

func nativeConfig(t *testing.T) Config {
	t.Helper()
	config := DefaultConfig(nil)
	config.ServiceName = ServiceName
	config.ServiceSID = ServiceSID(config.ServiceName)
	programData := filepath.Dir(filepath.Dir(nativeFixturePath()))
	config.StateRoot = filepath.Join(programData, "Paperboat", "ssh")
	config.Port = 40000
	var err error
	if config.ServiceExecutable, err = os.Executable(); err != nil {
		t.Fatal(err)
	}
	installedFor(t, config.OwnerSID)
	data, err := json.Marshal(nativeFixture{OwnerSID: config.OwnerSID, StateRoot: config.StateRoot})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(nativeFixturePath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nativeFixturePath(), data, 0o644); err != nil {
		t.Fatal(err)
	}
	// The service runs this test binary: stop and delete it when the test ends, or go test cannot remove the binary
	// (unlinkat: Access is denied) and exits 1 after every test passed.
	t.Cleanup(func() {
		manager, err := mgr.Connect()
		if err != nil {
			return
		}
		defer manager.Disconnect()
		service, err := manager.OpenService(config.ServiceName)
		if err != nil {
			return
		}
		defer service.Close()
		status, err := service.Control(svc.Stop)
		for deadline := time.Now().Add(30 * time.Second); err == nil && status.State != svc.Stopped && time.Now().Before(deadline); {
			time.Sleep(200 * time.Millisecond)
			status, err = service.Query()
		}
		_ = service.Delete()
	})
	return config
}

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "daemon" && os.Args[2] == "__windows-sshd-service" {
		os.Exit(runNativeServiceChild())
	}
	os.Exit(m.Run())
}

func runNativeServiceChild() int {
	data, err := os.ReadFile(nativeFixturePath())
	var fixture nativeFixture
	if err != nil || json.Unmarshal(data, &fixture) != nil {
		return 1
	}
	config := DefaultConfig(nil)
	// The service child is a test fixture with no install record: the fixture names the installed account.
	installedOwnerSID = func() (string, error) { return fixture.OwnerSID, nil }
	if RunServiceHost(ServiceName, filepath.Join(config.InstallRoot, "sshd.exe"), filepath.Join(fixture.StateRoot, "sshd_config"), fixture.OwnerSID) != nil {
		return 1
	}
	return 0
}

// installedFor makes sid the account the install record names, for this test.
func installedFor(t *testing.T, sid string) {
	t.Helper()
	previous := installedOwnerSID
	installedOwnerSID = func() (string, error) { return sid, nil }
	t.Cleanup(func() { installedOwnerSID = previous })
}
