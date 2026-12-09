//go:build windows

package hostinstall

import (
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

const testSID = "S-1-5-21-1111111111-2222222222-3333333333-1001"

func TestPaperboatServiceCommandLineIsAlwaysQuoted(t *testing.T) {
	for _, executable := range []string{`C:\Program Files\Paperboat\bin\pb.exe`, `C:\pb\pb.exe`} {
		got := windowsServiceCommandLine(executable)
		if got != `"`+executable+`" daemon` {
			t.Fatalf("command line = %q", got)
		}
	}
}

func TestPaperboatServiceConfig(t *testing.T) {
	config := windowsServiceConfig(`C:\Program Files\Paperboat\bin\pb.exe`)
	if config.ServiceStartName != "LocalSystem" || config.StartType != mgr.StartAutomatic || config.ServiceType != windows.SERVICE_WIN32_OWN_PROCESS {
		t.Fatalf("config = %+v", config)
	}
	if config.BinaryPathName != `"C:\Program Files\Paperboat\bin\pb.exe" daemon` {
		t.Fatalf("binary path = %q", config.BinaryPathName)
	}
	if WindowsServiceName != "Paperboat" {
		t.Fatalf("service name = %q", WindowsServiceName)
	}
}

func TestPaperboatServiceRecoveryRestartsEveryTime(t *testing.T) {
	actions := windowsServiceRecovery()
	if len(actions) != 3 {
		t.Fatalf("actions = %v", actions)
	}
	for _, action := range actions {
		if action.Type != mgr.ServiceRestart || action.Delay <= 0 || action.Delay > time.Minute {
			t.Fatalf("action = %+v", action)
		}
	}
}

func TestPaperboatServiceDACL(t *testing.T) {
	// SYSTEM and Administrators full; interactive users query + start only (no stop, change, delete, write DAC).
	want := "D:(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;SY)(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;BA)(A;;CCLCSWLORPRC;;;IU)"
	if windowsServiceSDDL != want {
		t.Fatalf("service DACL = %q", windowsServiceSDDL)
	}
	interactive := windowsServiceSDDL[strings.LastIndex(windowsServiceSDDL, "(A;;"):]
	for _, right := range []string{"WP", "DT", "SD", "WD", "WO", "DC"} {
		if strings.Contains(interactive, right) {
			t.Fatalf("interactive users get %s: %s", right, interactive)
		}
	}
	if _, err := windows.SecurityDescriptorFromString(windowsServiceSDDL); err != nil {
		t.Fatalf("DACL does not parse: %v", err)
	}
}

func TestStateDirectoryDACLs(t *testing.T) {
	if got := windowsRootDACL(); got != "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)" {
		t.Fatalf("root DACL = %q", got)
	}
	user := windowsUserDACL(testSID)
	if user != "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;"+testSID+")" {
		t.Fatalf("user DACL = %q", user)
	}
	base := windowsBaseDACL(testSID)
	if strings.Contains(base, "OICI;FA;;;"+testSID) || !strings.Contains(base, testSID) {
		t.Fatalf("base DACL must let the login user traverse, not own: %q", base)
	}
	for _, sddl := range []string{windowsRootDACL(), user, base} {
		if _, err := windows.SecurityDescriptorFromString(sddl); err != nil {
			t.Fatalf("%q does not parse: %v", sddl, err)
		}
	}
}

func TestInstallRecordNamesTheElevatingUser(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	record := installRecord(InstallRequest{User: `DESKTOP\ana`, UserSID: testSID, Home: `C:\Users\ana`, ControlURL: "https://control.example"}, now)
	if record.LoginUser != `DESKTOP\ana` || record.SID != testSID || record.UID != -1 || record.GID != -1 || record.Home != `C:\Users\ana` || record.ControlURL != "https://control.example" || !record.Installed.Equal(now) {
		t.Fatalf("record = %+v", record)
	}
}

func TestInstallRequestValidation(t *testing.T) {
	good := InstallRequest{User: "ana", UserSID: testSID, Home: `C:\Users\ana`, ControlURL: "https://control.example"}
	if err := validateInstallRequest(good); err != nil {
		t.Fatalf("good request refused: %v", err)
	}
	for name, mutate := range map[string]func(*InstallRequest){
		"bad sid":       func(r *InstallRequest) { r.UserSID = "S-1-bogus" },
		"no user":       func(r *InstallRequest) { r.User = "" },
		"newline user":  func(r *InstallRequest) { r.User = "ana\nroot" },
		"relative home": func(r *InstallRequest) { r.Home = `Users\ana` },
		"bad url":       func(r *InstallRequest) { r.ControlURL = "file:///c:/x" },
	} {
		request := good
		mutate(&request)
		if err := validateInstallRequest(request); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}
