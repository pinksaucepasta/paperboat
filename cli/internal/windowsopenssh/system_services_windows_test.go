//go:build windows

package windowsopenssh

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

func requireElevated(t *testing.T) {
	t.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("elevated Windows runner required")
	}
}

// The OpenSSH installer re-points an existing sshd at its own binary and changes start types (Azure Windows Server
// 2022, 2026-12-14); keepServices puts the recorded image and start type back through the real service manager.
func TestKeepServicesPutsBackAServiceTheInstallerRepointed(t *testing.T) {
	requireElevated(t)
	manager, err := mgr.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Disconnect()
	name := fmt.Sprintf("PaperboatKeepTest%d", os.Getpid())
	system := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	service, err := manager.CreateService(name, system, mgr.Config{StartType: mgr.StartManual, DisplayName: name})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Delete(); service.Close() })
	restore, err := keepServices([]string{name, name + "Missing"})
	if err != nil {
		t.Fatal(err)
	}
	changed, err := service.Config()
	if err != nil {
		t.Fatal(err)
	}
	changed.BinaryPathName, changed.StartType, changed.DelayedAutoStart = `"C:\Program Files\OpenSSH\sshd.exe"`, mgr.StartAutomatic, true
	if err := service.UpdateConfig(changed); err != nil {
		t.Fatal(err)
	}
	if err := restore(context.Background()); err != nil {
		t.Fatal(err)
	}
	restored, err := service.Config()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(restored.BinaryPathName, system) || restored.StartType != mgr.StartManual || restored.DelayedAutoStart {
		t.Fatalf("restored image=%q start=%d delayed=%t", restored.BinaryPathName, restored.StartType, restored.DelayedAutoStart)
	}
	if err := restore(context.Background()); err != nil {
		t.Fatalf("an unchanged service failed to restore: %v", err)
	}
}

// The installer's rule is Private-only (server.wxs Profile="private"); Paperboat claims and disables it through the
// firewall API, and uninstall's removal deletes exactly that rule.
func TestPersistFirewallOwnershipDisablesThePrivateOnlyInstallerRule(t *testing.T) {
	requireElevated(t)
	config := Config{StateRoot: t.TempDir(), Runner: CommandRunner{}}
	ctx := context.Background()
	before, err := snapshotFirewall(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("PaperboatOpenSSHTest%d", os.Getpid())
	program := filepath.Join(t.TempDir(), "sshd.exe")
	powershell := func(script string) string {
		t.Helper()
		output, err := config.Runner.Run(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "$ErrorActionPreference='Stop';"+script)
		if err != nil {
			t.Fatalf("%s: %v %s", script, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	powershell("New-NetFirewallRule -Name " + quotePowerShell(name) + " -DisplayName 'OpenSSH SSH Server Preview (sshd) test' -Direction Inbound -Action Allow -Profile Private -Protocol TCP -LocalPort 22 -Program " + quotePowerShell(program) + "|Out-Null")
	t.Cleanup(func() {
		config.Runner.Run(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "Remove-NetFirewallRule -Name "+quotePowerShell(name)+" -ErrorAction SilentlyContinue")
	})
	after, err := snapshotFirewall(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if err := persistFirewallOwnership(ctx, config, before, after); err != nil {
		t.Fatal(err)
	}
	state, exists, err := readFirewallState(config)
	if err != nil || !exists || len(state.Owned) != 1 || state.Owned[0].Rule.Name != name || state.Owned[0].Rule.Profiles != "Private" {
		t.Fatalf("owned=%+v exists=%t err=%v", state.Owned, exists, err)
	}
	if got := powershell("$r=Get-NetFirewallRule -Name " + quotePowerShell(name) + ";\"$($r.Enabled) $($r.Profile) $(($r|Get-NetFirewallApplicationFilter).Program)\""); !strings.EqualFold(got, "False Private "+program) {
		t.Fatalf("rule after install = %q", got)
	}
	if err := removeOwnedFirewallRule(ctx, config, name); err != nil {
		t.Fatal(err)
	}
	if got := powershell("@(Get-NetFirewallRule -Name " + quotePowerShell(name) + " -ErrorAction SilentlyContinue).Count"); got != "0" {
		t.Fatalf("rules left after uninstall = %s", got)
	}
}
