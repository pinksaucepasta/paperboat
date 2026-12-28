//go:build windows

package hostruntimecmd

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// The host child (hostd and its worker) runs with paperboatd's environment for the installed machine: the login
// user and server from the install record, no retired setup mode and no shell from the user's profile.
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
}
