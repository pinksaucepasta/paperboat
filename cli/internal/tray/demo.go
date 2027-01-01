package tray

import (
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
)

// DemoNames lists DemoStates in a stable order: the golden menu tests and the screenshot runs (pb-tray -demo) cover
// exactly these.
var DemoNames = []string{
	"connected", "connected-team", "team-sign-in", "many-machines", "loading-machines", "empty-workspace", "inbox", "update-available",
	"updating", "update-rolled-back", "trust-pending", "health-error", "reconnecting", "maintenance", "connecting", "disconnecting", "disconnected",
	"connect-failed", "disconnect-failed",
	"signed-out", "not-running", "other-account", "report-sending", "report-sent", "report-failed",
	"exit-node", "exit-node-offline", "exit-node-withdrawn", "exit-node-other-proxy", "exit-node-unreadable",
}

// demoNow is the clock of every demo state, so "offline for 3 h" is the same in each run.
var demoNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func demoMachine(id, alias, platform, state, path string, observedAgo time.Duration) localapi.MachineStatus {
	observed := demoNow.Add(-observedAgo)
	return localapi.MachineStatus{ID: id, Alias: alias, Platform: platform, RuntimeState: state, SelectedPath: path, RelayRegion: "fra", LastObservedAt: &observed, SSHUser: "ana"}
}

// DemoStates are the menu's states with realistic content, for tests and screenshots.
func DemoStates() map[string]State {
	machines := []localapi.MachineStatus{
		demoMachine("m_hermes", "hermes", "linux/amd64", "ready", "direct", 0),
		demoMachine("m_studio", "studio", "darwin/arm64", "ready", "relay", 0),
		demoMachine("m_win", "win-box", "windows/amd64", "offline", "", 3*time.Hour),
		demoMachine("m_pi", "pi", "linux/arm64", "degraded", "direct", 0),
	}
	workspaces := []Workspace{{ID: "personal", Name: "Personal", Kind: "personal", Active: true}, {ID: "acme", Name: "Acme", Kind: "team"}}
	connected := State{
		Service: ServiceReady, SignedIn: true, Account: "ana@example.test", Workspace: workspaces,
		Machines: machines, MachinesKnown: true, ThisMachine: "apple", Controls: true, OpenAtLogin: true,
		Update:  &Update{Version: "2026.12.17.0", Automatic: true, Supported: true},
		Version: "2026.12.17.0", Now: demoNow,
		Snapshot: localapi.Snapshot{DaemonState: "ready", SSHDomain: "ssh.example.test", SSHEndings: []string{"ssh.example.test"},
			Account: &localapi.AccountStatus{ExitNodes: []localapi.ExitNode{{ID: "m_win", Name: "win-box", Workspaces: []string{"personal", "acme"}}, {ID: "m_studio", Name: "studio", Online: true, Workspaces: []string{"personal", "acme"}}, {ID: "m_hermes", Name: "hermes", Online: true, Workspaces: []string{"personal", "acme"}}}}},
	}
	exit := func(id, name, browser string) Exit {
		return Exit{Selection: exitnode.Selection{MachineID: id, Alias: name, Workspace: "personal"}, Selected: true, Browser: browser}
	}
	with := func(change func(*State)) State {
		s := connected
		s.Workspace = append([]Workspace(nil), workspaces...)
		update := *connected.Update
		s.Update = &update
		change(&s)
		return s
	}
	var many []localapi.MachineStatus
	for i := 1; i <= 40; i++ {
		state := "ready"
		if i%3 == 0 {
			state = "offline"
		}
		many = append(many, demoMachine(fmt.Sprintf("m_%02d", i), fmt.Sprintf("build-%02d", i), "linux/amd64", state, "direct", 26*time.Hour))
	}
	return map[string]State{
		"connected": connected,
		"connected-team": with(func(s *State) {
			s.Workspace[0].Active, s.Workspace[1].Active = false, true
			s.Machines = machines[:2]
		}),
		"team-sign-in":     with(func(s *State) { s.Workspace[1].NeedsSignIn = true }),
		"many-machines":    with(func(s *State) { s.Machines = many }),
		"loading-machines": with(func(s *State) { s.Machines, s.MachinesKnown = nil, false }),
		"empty-workspace":  with(func(s *State) { s.Machines = nil }),
		"inbox":            with(func(s *State) { s.Inbox = 2 }),
		"update-available": with(func(s *State) { s.Update.Available, s.Update.State = "2026.12.18.0", "waiting" }),
		"updating": with(func(s *State) {
			s.Update.Available, s.Updating = "2026.12.18.0", true
		}),
		"update-rolled-back": with(func(s *State) {
			s.Update.Last = &struct {
				Result string `json:"result"`
				To     string `json:"to,omitempty"`
			}{Result: "rolled_back", To: "2026.12.18.0"}
		}),
		"trust-pending": with(func(s *State) { s.TrustPending = true }),
		"health-error": with(func(s *State) {
			s.Snapshot.Health = []localapi.HealthItem{{Code: "relay_unreachable", Severity: "error", Title: "No relay is reachable from this computer"}}
		}),
		"reconnecting": with(func(s *State) {
			s.Snapshot.Health = []localapi.HealthItem{{Code: "control_plane_unavailable", Severity: "warning", Title: "Can't reach the Paperboat server"}}
		}),
		"maintenance": with(func(s *State) {
			s.Snapshot.Health = []localapi.HealthItem{{Code: maintenance.Code, Severity: "warning", Title: "Paperboat is under maintenance. We expect to be back around 14:30."}}
		}),
		"connecting":    with(func(s *State) { s.Service = ServiceStarting }),
		"disconnected":  with(func(s *State) { s.Service = ServiceOff }),
		"disconnecting": with(func(s *State) { s.Switch = Switch{Pending: true} }),
		"connect-failed": with(func(s *State) {
			s.Service, s.Switch = ServiceOff, Switch{On: true, Error: "the Paperboat service did not answer"}
		}),
		"disconnect-failed": with(func(s *State) { s.Switch = Switch{Error: "the Paperboat service did not answer"} }),
		"signed-out": with(func(s *State) {
			s.SignedIn, s.Account, s.Workspace, s.Machines, s.MachinesKnown = false, "", nil, nil, false
			s.Snapshot.DaemonState = "awaiting_enrollment"
		}),
		"report-sending": with(func(s *State) { s.Report = Report{Sending: true} }),
		"report-sent": with(func(s *State) {
			s.Report = Report{Reference: "PB-7Q2-M9", Next: "Write to help@example.test, say what went wrong and include the reference."}
		}),
		"report-failed":         with(func(s *State) { s.Report = Report{Error: "the upload was refused"} }),
		"exit-node":             with(func(s *State) { s.Exit, s.Inbox = exit("m_hermes", "hermes", "paperboat"), 1 }),
		"exit-node-offline":     with(func(s *State) { s.Exit = exit("m_win", "win-box", "paperboat") }),
		"exit-node-withdrawn":   with(func(s *State) { s.Exit = exit("m_nas", "nas", "paperboat") }),
		"exit-node-other-proxy": with(func(s *State) { s.Exit = exit("m_hermes", "hermes", "other_proxy") }),
		"exit-node-unreadable":  with(func(s *State) { s.Exit = Exit{Selected: true} }),
		"not-running":           {Service: ServiceMissing, Version: "2026.12.17.0", OpenAtLogin: true, Controls: true, Now: demoNow},
		"other-account":         {Service: ServiceReady, Controls: false, Owner: "ana", Version: "2026.12.17.0", OpenAtLogin: true, Now: demoNow},
	}
}
