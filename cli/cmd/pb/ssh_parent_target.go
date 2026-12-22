package main

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// sshParentTargetEnv carries the target `pb ssh` resolved from the daemon's snapshot to the pb helpers its OpenSSH
// starts for it (__ssh-proxy), so the proxy reads no snapshot again (P-15: each read repeated the parent's). It is the
// same user's own environment and is taken only for the exact host OpenSSH hands the proxy.
// Nothing else trusts it: the daemon still checks the machine generation on dial, and OpenSSH still checks the host
// key against the daemon's own known-hosts file. A plain ssh has no parent and resolves as before.
const sshParentTargetEnv = "PAPERBOAT_SSH_TARGET"

type sshParentTarget struct {
	Host          string   `json:"host"`
	Domain        string   `json:"domain"`
	MachineID     string   `json:"machine_id"`
	EnvironmentID string   `json:"environment_id"`
	WorkspaceRoot string   `json:"workspace_root"`
	Alias         string   `json:"alias"`
	Platform      string   `json:"platform"`
	Generation    int64    `json:"generation"`
	SSHUser       string   `json:"ssh_user"`
	SSHPort       uint16   `json:"ssh_port"`
	SSHHostKeys   []string `json:"ssh_host_keys"`
}

// sshParentTargetEntry is the environment entry pb ssh passes for a machine it resolved from the daemon's snapshot.
func sshParentTargetEntry(host, domain string, machine api.UserMachine) string {
	value, _ := json.Marshal(sshParentTarget{Host: host, Domain: domain, MachineID: machine.ID, EnvironmentID: machine.EnvironmentID, WorkspaceRoot: machine.WorkspaceRoot, Alias: machine.Alias, Platform: machine.Platform, Generation: machine.InstallationGeneration, SSHUser: machine.SSHUser, SSHPort: machine.SSHPort, SSHHostKeys: machine.SSHHostKeys})
	return sshParentTargetEnv + "=" + string(value)
}

// parentSSHTarget is the canonical ending and machine pb ssh passed for host, as resolveSSHCommandTargetWarm builds a machine from
// the snapshot. ok is false without a parent value for exactly this host, or with one that is incomplete.
func parentSSHTarget(host string) (names sshnames.Endings, machine api.UserMachine, ok bool) {
	raw := os.Getenv(sshParentTargetEnv)
	if raw == "" {
		return sshnames.Endings{}, api.UserMachine{}, false
	}
	var parent sshParentTarget
	if json.Unmarshal([]byte(raw), &parent) != nil || !strings.EqualFold(parent.Host, host) {
		return sshnames.Endings{}, api.UserMachine{}, false
	}
	names, err := sshnames.New(parent.Domain, []string{parent.Domain})
	if err != nil {
		return sshnames.Endings{}, api.UserMachine{}, false
	}
	alias, err := managedssh.ParseAliasHost(host, names)
	if err != nil || !strings.EqualFold(alias, parent.Alias) || parent.MachineID == "" || parent.Generation < 1 || parent.SSHUser == "" || parent.SSHPort == 0 {
		return sshnames.Endings{}, api.UserMachine{}, false
	}
	return names, api.UserMachine{ID: parent.MachineID, EnvironmentID: parent.EnvironmentID, WorkspaceRoot: parent.WorkspaceRoot, Alias: parent.Alias, Platform: parent.Platform, State: "ready", Online: true, InstallationGeneration: parent.Generation, SSHUser: parent.SSHUser, SSHPort: parent.SSHPort, SSHHostKeys: parent.SSHHostKeys}, true
}
