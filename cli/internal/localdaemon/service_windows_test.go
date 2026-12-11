//go:build windows

package localdaemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// The daemon lock's owner record (lock_windows.go) is this process's exact identity, written under the owner's ACL.
func TestWindowsDaemonOwnerRecordWritesThisProcess(t *testing.T) {
	ownerSID, err := currentWindowsUserSID()
	if err != nil {
		t.Fatal(err)
	}
	record, err := currentWindowsDaemonOwnerRecord()
	if err != nil {
		t.Fatal(err)
	}
	if record.PID != uint32(os.Getpid()) {
		t.Fatalf("record PID %d, want %d", record.PID, os.Getpid())
	}
	path := filepath.Join(shorttemp.Dir(t), "daemon.lock.owner.json")
	if err := writeWindowsDaemonOwnerRecord(path, ownerSID, record); err != nil {
		t.Fatal(err)
	}
	if err := verifyWindowsLockACL(path, ownerSID); err != nil {
		t.Fatalf("owner record ACL: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var loaded windowsDaemonOwnerRecord
	if err := json.Unmarshal(data, &loaded); err != nil || loaded != record || validateWindowsDaemonOwnerRecord(loaded) != nil {
		t.Fatalf("owner record=%+v want=%+v error=%v", loaded, record, err)
	}
	record.Schema = "other"
	if err := writeWindowsDaemonOwnerRecord(path, ownerSID, record); err == nil {
		t.Fatal("wrote an owner record with another schema")
	}
}
