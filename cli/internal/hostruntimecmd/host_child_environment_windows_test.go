//go:build windows

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"golang.org/x/sys/windows"
)

// The host child (hostd and its worker) runs with paperboatd's environment for the installed machine: the login
// user and server from the install record, no retired setup mode and no shell from the user's profile; hostd then
// pins the system cmd.exe as the machine shell.
func TestWindowsHostdWorkerEnvironmentCarriesInstalledMachine(t *testing.T) {
	install := statedir.Install{LoginUser: "ana", SID: "S-1-5-21-1-2-3-1001", ControlURL: "https://api.example.test"}
	profile := []string{`USERPROFILE=C:\Users\ana`, "PAPERBOAT_SETUP_MODE=1", `PAPERBOAT_SHELL=C:\Users\ana\shell.exe`}
	environment, err := service.UserChildEnvironment(profile, windowsChildEnvironment(install))
	if err != nil {
		t.Fatal(err)
	}
	joined := "\n" + strings.Join(environment, "\n") + "\n"
	for _, present := range []string{"\nPAPERBOAT_LOGIN_USER=ana\n", "\nPAPERBOAT_CONTROL_URL=https://api.example.test\n"} {
		if !strings.Contains(joined, present) {
			t.Fatalf("environment lacks %q:%s", strings.TrimSpace(present), joined)
		}
	}
	for _, absent := range []string{"PAPERBOAT_SETUP_MODE", "PAPERBOAT_SHELL"} {
		if strings.Contains(joined, absent) {
			t.Fatalf("environment carries %s:%s", absent, joined)
		}
	}
	t.Setenv("PAPERBOAT_SHELL", "")
	if err := pinWindowsHostdShell(); err != nil {
		t.Fatal(err)
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(system, "cmd.exe"); os.Getenv("PAPERBOAT_SHELL") != want {
		t.Fatalf("shell=%q, want %q", os.Getenv("PAPERBOAT_SHELL"), want)
	}
}
