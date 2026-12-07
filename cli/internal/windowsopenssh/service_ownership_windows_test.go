//go:build windows

package windowsopenssh

import (
	"strings"
	"testing"
)

func TestOwnedServiceCommandRequiresExactPaperboatExecutable(t *testing.T) {
	config := DefaultConfig(nil)
	config.ServiceName = ServiceName
	config.StateRoot = `C:\ProgramData\Paperboat\ssh`
	expected := `C:\Program Files\Paperboat\bin\pb.exe`
	command := `"` + expected + `" daemon __windows-sshd-service`
	if !sameServiceCommand(command, expected) {
		t.Fatal("exact Paperboat service command was rejected")
	}
	for _, invalid := range []string{
		strings.Replace(command, " daemon ", " ", 1),
		strings.Replace(command, " daemon ", " run ", 1),
		command + " --unexpected",
	} {
		if sameServiceCommand(invalid, expected) {
			t.Fatal("invalid daemon invocation was accepted as Paperboat-owned")
		}
	}
	foreign := `"C:\Program Files\Foreign\service.exe" daemon __windows-sshd-service --sshd "C:\Program Files\OpenSSH\sshd.exe" --config C:\ProgramData\Paperboat\ssh\sshd_config`
	if sameServiceCommand(foreign, expected) {
		t.Fatal("foreign service executable was accepted as Paperboat-owned")
	}
}

func TestInventoryRequiresExactCurrentOwnedServiceCommand(t *testing.T) {
	config := DefaultConfig(nil)
	config.ServiceName = ServiceName
	config.ServiceExecutable = `C:\Program Files\Paperboat\bin\pb.exe`
	command := `"` + config.ServiceExecutable + `" daemon __windows-sshd-service`
	if paperboatServiceConflicts(ServiceRecord{Exists: true, PathName: command}, config) {
		t.Fatal("current owned service was classified conflicting")
	}
	for _, invalid := range []string{command + " --instance u0123456789abcdef01234567", strings.Replace(command, "pb.exe", "foreign.exe", 1), command + " --unexpected"} {
		if !paperboatServiceConflicts(ServiceRecord{Exists: true, PathName: invalid}, config) {
			t.Fatal("foreign or changed service command was accepted")
		}
	}
}
