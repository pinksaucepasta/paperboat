//go:build windows

package windowsopenssh

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testSlot = `C:\Program Files\Paperboat\bin\pb.exe`

// P-08: one predicate decides whether PaperboatSshd is Paperboat's. The slot pb.exe with the exact shim arguments as
// LocalSystem is accepted (an older pb at the slot too: pb update replaces the file in place); every other image is not.
func TestPaperboatWindowsServiceImage(t *testing.T) {
	owned := `"` + testSlot + `" daemon __windows-sshd-service`
	config := DefaultConfig(nil)
	config.ServiceExecutable = testSlot
	for _, test := range []struct {
		name, command, account string
		want                   bool
	}{
		{"slot", owned, "LocalSystem", true},
		{"slot in other case", `"c:\program files\paperboat\BIN\PB.EXE" daemon __windows-sshd-service`, "localsystem", true},
		{"foreign path with pb arguments", `"C:\Program Files\Foreign\pb.exe" daemon __windows-sshd-service`, "LocalSystem", false},
		{"old generation pin", `"C:\Program Files\Paperboat\releases\versions\2026.12.08.3\pb.exe" daemon __windows-sshd-service`, "LocalSystem", false},
		{"dotted slot path", `"C:\Program Files\Paperboat\bin\..\bin\pb.exe" daemon __windows-sshd-service`, "LocalSystem", false},
		{"relative", `pb.exe daemon __windows-sshd-service`, "LocalSystem", false},
		{"sshd directly", `"C:\Program Files\OpenSSH\sshd.exe" -D -f C:\ProgramData\Paperboat\ssh\sshd_config`, "LocalSystem", false},
		{"missing argument", `"` + testSlot + `" __windows-sshd-service`, "LocalSystem", false},
		{"other argument", `"` + testSlot + `" run __windows-sshd-service`, "LocalSystem", false},
		{"extra argument", owned + " --instance u0123456789abcdef01234567", "LocalSystem", false},
		{"non-SYSTEM account", owned, `.\alice`, false},
		{"network service", owned, `NT AUTHORITY\NetworkService`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ownedServiceImage(test.command, test.account, testSlot); got != test.want {
				t.Fatalf("owned=%t, want %t", got, test.want)
			}
			record := ServiceRecord{Exists: true, PathName: test.command, StartName: test.account}
			if conflicts := paperboatServiceConflicts(record, config); conflicts == test.want {
				t.Fatalf("Inventory conflict=%t disagrees with the predicate", conflicts)
			}
			err := refuseForeignService(InstallationInventory{Record: InventoryRecord{PaperboatService: record}}, config)
			if test.want != (err == nil) {
				t.Fatalf("refusal=%v, want owned=%t", err, test.want)
			}
			if err != nil && (!errors.Is(err, ErrServiceOwnership) || !strings.Contains(err.Error(), test.command) || !strings.Contains(err.Error(), "administrator")) {
				t.Fatalf("refusal does not name the image and the remedy: %v", err)
			}
		})
	}
}

// inventoryRunner answers the inventory probe with record and fails every other command, so a test sees exactly
// which commands Setup ran.
type inventoryRunner struct {
	record InventoryRecord
	calls  []string
}

func (r *inventoryRunner) Run(_ context.Context, name string, arguments ...string) ([]byte, error) {
	r.calls = append(r.calls, filepath.Base(name))
	if strings.EqualFold(filepath.Base(name), "powershell.exe") && len(arguments) > 0 && strings.Contains(arguments[len(arguments)-1], "paperboat_service=") {
		return json.Marshal(r.record)
	}
	return nil, errors.New("not available in this test")
}

func inventoryTestConfig(t *testing.T, runner *inventoryRunner) Config {
	t.Helper()
	config := DefaultConfig(runner)
	config.ServiceExecutable = testSlot
	config.StateRoot = filepath.Join(t.TempDir(), "ssh")
	return config
}

func TestSetupRefusesAForeignServiceImageBeforeWritingAnything(t *testing.T) {
	runner := &inventoryRunner{record: InventoryRecord{PaperboatService: ServiceRecord{Name: ServiceName, Exists: true, State: "Running",
		PathName: `"C:\Program Files\Foreign\pb.exe" daemon __windows-sshd-service`, StartName: "LocalSystem"}}}
	config := inventoryTestConfig(t, runner)
	if _, err := Setup(context.Background(), config); !errors.Is(err, ErrServiceOwnership) || !strings.Contains(err.Error(), `C:\Program Files\Foreign\pb.exe`) {
		t.Fatalf("a foreign image was not refused by name: %v", err)
	}
	if _, err := Repair(context.Background(), config); !errors.Is(err, ErrServiceOwnership) {
		t.Fatalf("repair did not refuse a foreign image: %v", err)
	}
	if _, err := os.Lstat(config.StateRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused setup wrote state: %v", err)
	}
	for _, call := range runner.calls {
		if !strings.EqualFold(call, "powershell.exe") {
			t.Fatalf("refused setup ran %s", call)
		}
	}
}
