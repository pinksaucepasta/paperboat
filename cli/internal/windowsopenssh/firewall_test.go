package windowsopenssh

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// The installer's own rule is Private-only (openssh-portable server.wxs Profile="private"); it is claimed like any other
// profile, while the administrator's rule that was there before and a disabled or foreign rule are not.
func TestFirewallOwnershipPlanClaimsEveryNewOpenSSHAllowRuleOnAnyProfile(t *testing.T) {
	admin := FirewallRule{Name: "OpenSSH-Server-In-TCP", DisplayName: "OpenSSH SSH Server (sshd)", Direction: "Inbound", Action: "Allow", Enabled: true, Profiles: "Any", Program: `C:\Windows\System32\OpenSSH\sshd.exe`}
	private := FirewallRule{Name: "{ABE0DCEE-593C-4174-A11C-3402E66AF8A9}", DisplayName: "OpenSSH SSH Server Preview (sshd)", Direction: "Inbound", Action: "Allow", Enabled: true, Profiles: "Private", Program: `C:\Program Files\OpenSSH\sshd.exe`, Protocol: "TCP", LocalPort: "22"}
	public := FirewallRule{Name: "OpenSSH-Preview-Public", DisplayName: "OpenSSH SSH Server Preview (sshd)", Direction: "Inbound", Action: "Allow", Enabled: true, Profiles: "Domain, Public", Program: `C:\Program Files\OpenSSH\sshd.exe`}
	disabled := FirewallRule{Name: "OpenSSH-Disabled", DisplayName: "OpenSSH SSH Server", Direction: "Inbound", Action: "Allow", Enabled: false, Profiles: "Any", Program: `C:\Program Files\OpenSSH\sshd.exe`}
	foreign := FirewallRule{Name: "Other-Server", Direction: "Inbound", Action: "Allow", Enabled: true, Profiles: "Public", Program: `C:\Program Files\Other\server.exe`}
	block := FirewallRule{Name: "OpenSSH-Block", DisplayName: "OpenSSH SSH Server", Direction: "Inbound", Action: "Block", Enabled: true, Profiles: "Any", Program: `C:\Program Files\OpenSSH\sshd.exe`}
	before := FirewallSnapshot{CapturedAt: time.Now().UTC(), OpenSSHInbound: []FirewallRule{admin}}
	after := FirewallSnapshot{CapturedAt: time.Now().UTC(), OpenSSHInbound: []FirewallRule{admin, private, public, disabled, foreign, block}}
	owned := firewallOwnershipPlan(before, after)
	if len(owned) != 2 || owned[0].Rule.Name != public.Name || owned[1].Rule.Name != private.Name {
		t.Fatalf("owned=%+v", owned)
	}
	if err := validateFirewallState(FirewallState{Schema: firewallStateSchema, Before: before, After: after, Owned: owned}); err != nil {
		t.Fatalf("a claimed Private-only rule failed validation: %v", err)
	}
}

func TestFirewallStateRoundTripRejectsUnsafeOwnership(t *testing.T) {
	config := Config{Platform: "windows", InstallRoot: filepath.Join(t.TempDir(), "OpenSSH"), StateRoot: filepath.Join(t.TempDir(), "state"), ApprovedVersion: ApprovedVersion, ExpectedPublisher: "Microsoft", Port: 38222, Runner: &fakeRunner{}}
	rule := FirewallRule{Name: "OpenSSH-Server-In-TCP", DisplayName: "OpenSSH SSH Server", Direction: "Inbound", Action: "Allow", Enabled: true, Profiles: "Public", Program: `C:\Program Files\OpenSSH\sshd.exe`}
	state := FirewallState{Schema: firewallStateSchema, Before: FirewallSnapshot{CapturedAt: time.Now().UTC()}, After: FirewallSnapshot{CapturedAt: time.Now().UTC(), OpenSSHInbound: []FirewallRule{rule}}, Owned: []OwnedFirewallRule{{Rule: rule}}}
	if err := writeFirewallState(config, state); err != nil {
		t.Fatal(err)
	}
	loaded, exists, err := readFirewallState(config)
	if err != nil || !exists || len(loaded.Owned) != 1 {
		t.Fatalf("state=%+v exists=%t err=%v", loaded, exists, err)
	}
	loaded.Owned[0].Rule.Program = `C:\Other\server.exe`
	if err := validateFirewallState(loaded); err == nil {
		t.Fatal("unsafe firewall ownership was accepted")
	}
}

// A forced re-install (repair) sees the rule the first install claimed in its before snapshot; ownership stays, so
// uninstall still removes it.
func TestPersistFirewallOwnershipKeepsRulesAnEarlierInstallClaimed(t *testing.T) {
	config := Config{StateRoot: t.TempDir(), Runner: &fakeRunner{}}
	installer := FirewallRule{Name: "{ABE0DCEE-593C-4174-A11C-3402E66AF8A9}", DisplayName: "OpenSSH SSH Server Preview (sshd)", Direction: "Inbound", Action: "Allow", Enabled: true, Profiles: "Private", Program: `C:\Program Files\OpenSSH\sshd.exe`, Protocol: "TCP", LocalPort: "22"}
	empty := FirewallSnapshot{CapturedAt: time.Now().UTC()}
	if err := persistFirewallOwnership(context.Background(), config, empty, FirewallSnapshot{CapturedAt: time.Now().UTC(), OpenSSHInbound: []FirewallRule{installer}}); err != nil {
		t.Fatal(err)
	}
	disabled := installer
	disabled.Enabled = false
	repaired := FirewallSnapshot{CapturedAt: time.Now().UTC(), OpenSSHInbound: []FirewallRule{disabled}}
	if err := persistFirewallOwnership(context.Background(), config, repaired, repaired); err != nil {
		t.Fatal(err)
	}
	state, exists, err := readFirewallState(config)
	if err != nil || !exists || len(state.Owned) != 1 || state.Owned[0].Rule.Name != installer.Name {
		t.Fatalf("owned after the repair=%+v exists=%t err=%v", state.Owned, exists, err)
	}
	gone := FirewallSnapshot{CapturedAt: time.Now().UTC()}
	if err := persistFirewallOwnership(context.Background(), config, gone, gone); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := readFirewallState(config); len(state.Owned) != 0 {
		t.Fatalf("a rule that is gone stayed owned: %+v", state.Owned)
	}
}
