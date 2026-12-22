package main

import (
	"context"
	"errors"
	"flag"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
)

func parentTestMachine() api.UserMachine {
	return api.UserMachine{ID: "machine_b", EnvironmentID: "environment_b", WorkspaceRoot: "/home/deploy", Alias: "box", Platform: "linux", InstallationGeneration: 3, SSHUser: "deploy", SSHPort: 2222, SSHHostKeys: []string{"ssh-ed25519 AAAA"}}
}

// countingSnapshots counts every daemon snapshot read; each one failing sends a lookup on to the server.
func countingSnapshots(t *testing.T, reads *int) context.Context {
	return withHostDependencies(t.Context(), func(d *hostDependencies) {
		read := func(context.Context) (localapi.Snapshot, error) {
			*reads++
			return localapi.Snapshot{}, errors.New("no daemon in this test")
		}
		d.readSnapshot, d.warmSnapshot = read, read
	})
}

// P-15: each `pb __ssh-proxy` OpenSSH started for pb ssh read the daemon's snapshot twice more for the target pb ssh had
// just resolved. Given pb ssh's values for its host, the proxy reads none; for any other host it resolves as before.
func TestSSHProxyTakesItsTargetFromPbSSHWithoutASnapshotRead(t *testing.T) {
	entry := sshParentTargetEntry("box.machines.example.test", "machines.example.test", parentTestMachine())
	name, value, _ := strings.Cut(entry, "=")
	t.Setenv(name, value)
	reads := 0
	ctx := &command.Context{Context: countingSnapshots(t, &reads)}
	names, alias, machine, target, client, err := sshProxyTarget(ctx, "box.machines.example.test")
	if err != nil || reads != 0 || client != nil {
		t.Fatalf("err=%v snapshot reads=%d client=%v, want the parent's target and no read", err, reads, client)
	}
	if names.Canonical() != "machines.example.test" || alias != "box" || machine.ID != "machine_b" || !machine.Online || machine.State != "ready" || len(machine.SSHHostKeys) != 1 ||
		target != (api.ManagedSSHTarget{MachineID: "machine_b", MachineGeneration: 3, OSUser: "deploy", Port: 2222}) {
		t.Fatalf("domain=%q alias=%q machine=%+v target=%+v", names.Canonical(), alias, machine, target)
	}
	if _, _, _, _, _, err := sshProxyTarget(ctx, "other.machines.example.test"); err == nil || reads == 0 {
		t.Fatalf("another host: err=%v reads=%d, want its own lookup", err, reads)
	}
}

// The parent's values are taken only for exactly the host OpenSSH hands the helper, and only when complete.
func TestSSHParentTargetIsTakenOnlyForItsHost(t *testing.T) {
	set := func(machine api.UserMachine, host, domain string) {
		name, value, _ := strings.Cut(sshParentTargetEntry(host, domain, machine), "=")
		t.Setenv(name, value)
	}
	set(parentTestMachine(), "box.machines.example.test", "machines.example.test")
	if _, _, ok := parentSSHTarget("BOX.machines.example.test"); !ok {
		t.Fatal("the same host in another case was refused")
	}
	if _, _, ok := parentSSHTarget("box2.machines.example.test"); ok {
		t.Fatal("a value for another host was taken (ProxyJump inherits the environment)")
	}
	renamed := parentTestMachine()
	renamed.Alias = "other"
	set(renamed, "box.machines.example.test", "machines.example.test")
	if _, _, ok := parentSSHTarget("box.machines.example.test"); ok {
		t.Fatal("a machine whose alias is not the host's was taken")
	}
	incomplete := parentTestMachine()
	incomplete.InstallationGeneration = 0
	set(incomplete, "box.machines.example.test", "machines.example.test")
	if _, _, ok := parentSSHTarget("box.machines.example.test"); ok {
		t.Fatal("a machine without a generation was taken")
	}
	t.Setenv(sshParentTargetEnv, "{not json")
	if _, _, ok := parentSSHTarget("box.machines.example.test"); ok {
		t.Fatal("a malformed value was taken")
	}
}

// P-15: pb ssh read the daemon's SSH health before every connection. It now asks only after a failed connection;
// a remote command's own exit status is not one.
func TestSSHAsksForTargetHealthOnlyAfterAFailedConnection(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{managedssh.NativeExitError{Code: 1}, false},
		{exitCodeError{code: 255}, false},
		{managedssh.NativeExitError{Code: 255}, true},
		{errors.New("peer transport unavailable"), true},
	} {
		if got := sshConnectionFailed(c.err); got != c.want {
			t.Errorf("sshConnectionFailed(%#v) = %v, want %v", c.err, got, c.want)
		}
	}
}

// P-15 finding 5: the proxy's 15 s budget started only when OpenSSH ran it, on top of what pb ssh had already spent, and
// its 7 s attempts and 30 s dial bound sat inside it. The proxy now spends what is left of pb ssh's one deadline, never
// more than a whole budget; a plain ssh's proxy (no parent) gets a whole budget.
func TestSSHProxySharesPbSSHsConnectionDeadline(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name, parent string
		want         time.Time
	}{
		{"plain ssh", "", now.Add(sshConnectBudget)},
		{"pb ssh", now.Add(4 * time.Second).Format(time.RFC3339Nano), now.Add(4 * time.Second)},
		{"spent", now.Add(-time.Second).Format(time.RFC3339Nano), now.Add(-time.Second)},
		{"later than a budget", now.Add(time.Hour).Format(time.RFC3339Nano), now.Add(sshConnectBudget)},
		{"malformed", "soon", now.Add(sshConnectBudget)},
	} {
		t.Setenv(sshConnectDeadlineEnv, c.parent)
		if got := sshConnectDeadline(now); !got.Equal(c.want) {
			t.Errorf("%s: deadline %s, want %s", c.name, got, c.want)
		}
	}
}

// OpenSSH hands the proxy the name the user typed: every ending resolves to the one machine and canonical name.
func TestSSHProxyResolvesEveryEndingToOneMachine(t *testing.T) {
	machine := localapi.MachineStatus{ID: "machine_b", Alias: "box", Eligible: true, RuntimeState: "ready", Generation: 3, SSHUser: "deploy", SSHPort: 2222}
	root := commandRuntimeTestRoot(t)
	covR2SSHCertHome(t, nil)
	configPath := filepath.Join(root, "config.json")
	covR2SSHCertWriteConfig(t, root, configPath, "https://api.example.test", true, covR2SSHCertSession)
	set := flag.NewFlagSet("test", flag.ContinueOnError)
	set.String("config", configPath, "")
	set.String("server", "", "")
	ctx := command.NewContext(set, strings.NewReader(""))
	ctx.Context = withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.warmSnapshot = func(context.Context) (localapi.Snapshot, error) {
			return localapi.Snapshot{SSHDomain: managedToolTestDomain, SSHEndings: managedToolTestNames.All(), Machines: []localapi.MachineStatus{machine}}, nil
		}
	})
	for _, host := range managedToolTestNames.Hosts("box") {
		names, alias, got, target, _, err := sshProxyTarget(ctx, host)
		if err != nil || names.Canonical() != managedToolTestDomain || alias != "box" || got.ID != "machine_b" || target.Port != 2222 {
			t.Errorf("%s: names=%q alias=%q machine=%+v err=%v", host, names.All(), alias, got, err)
		}
		if named, ok := resolveWarmUserMachine(ctx.Context, host); !ok || named.ID != "machine_b" {
			t.Errorf("a pb command does not take %s: %+v %v", host, named, ok)
		}
	}
	for _, host := range []string{"box.evil.test", "box.box.test.evil.test"} {
		if _, _, _, _, _, err := sshProxyTarget(ctx, host); !errors.Is(err, managedssh.ErrSSHAliasInvalid) {
			t.Errorf("%s: err=%v", host, err)
		}
	}
}
