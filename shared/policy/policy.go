// Package policy is the workspace access policy (PLAN F18): the file format, its validation
// with stable path+code errors, compilation against a workspace inventory into explicit
// grants, API token scopes, recipe reach, and the explain and test evaluation. The server stores and enforces the compiled
// grants; the CLI uses this package to parse and format files locally. Reference:
// README.md in this directory; JSON Schema: schema.json.
package policy

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Machine actions are exactly the server's machine capabilities plus the tunnel
// inspector actions. ENV actions apply only to the env:team target.
const (
	ActionTerminal      = "terminal"
	ActionExec          = "exec"
	ActionManagedSSH    = "managed_ssh"
	ActionFiles         = "files"
	ActionTunnelManage  = "tunnel_manage"
	ActionPrivateAccess = "private_access"
	ActionInspect       = "inspect"
	ActionReplay        = "replay"
	ActionENVRead       = "env_read"
	ActionENVWrite      = "env_write"
	// ActionRecord: the subject's Paperboat terminals and pb exec commands on the target are recorded (Teams).
	ActionRecord = "record"
	// ActionRecordingView: the subject may replay recordings made on the target (Teams).
	ActionRecordingView = "recording_view"
	// ActionPublishService: publish services on the machine. Its managers may by default; a deny in the machine's
	// home policy takes it away, and an allow rule cannot give it.
	ActionPublishService = "publish_service"
	// ActionExitNode: use the machine as an exit node. The owner of a personal machine may; others need an allow
	// rule, and a deny rule cannot name it.
	ActionExitNode = "exit_node"
	// ActionPublicTunnel: open a tunnel on the machine to everyone. Who has tunnel_manage there may; a deny in the
	// workspace's policy, or in the personal policy of the machine's owner, takes it away and stops the running ones.
	ActionPublicTunnel = "public_tunnel"
	// ActionTerminalWatch: watch a terminal somebody shared. Whoever it is shared with may; a deny takes it, and typing.
	ActionTerminalWatch = "terminal_watch"
	// ActionTerminalControl: type in a terminal somebody shared. Its opener says who may; an allow gives it in every
	// terminal shared with the team, a deny takes it whatever the opener says.
	ActionTerminalControl = "terminal_control"
	// ActionMachineManage: look after a machine the team owns (name, icon, keep awake, updates, SSH port, renaming
	// and unpublishing its own ports, front desk, exit node, config sync conflicts). It gives no access and no say in who has it.
	ActionMachineManage = "machine_manage"
)

// MachineCapabilities are the actions that are machine capabilities on the server
// (teams.MachineCapabilities); TestMachineCapabilitiesMatchServer keeps them equal.
var MachineCapabilities = []string{ActionTerminal, ActionExec, ActionManagedSSH, ActionFiles, ActionTunnelManage, ActionPrivateAccess}

// MachineActions is what "*" expands to: every action on a machine target.
var MachineActions = append(slices.Clone(MachineCapabilities), ActionInspect, ActionReplay)

// ResourceActions apply to one tunnel target.
var ResourceActions = []string{ActionInspect, ActionReplay}

// RecordingActions apply to machine targets in a team workspace. "*" does not include them and
// no role or owner guardrail implies them: recording and replay need an explicit rule.
var RecordingActions = []string{ActionRecord, ActionRecordingView}

// NetworkActions apply to machine targets and are not part of "*": publish_service and public_tunnel are
// deny-only and exit_node allow-only.
var NetworkActions = []string{ActionPublishService, ActionPublicTunnel, ActionExitNode}

// SharedTerminalActions apply to machine targets and are not part of "*": they are about terminals other people opened there.
var SharedTerminalActions = []string{ActionTerminalWatch, ActionTerminalControl}

// UpkeepActions apply to machines the team owns and are not part of "*".
var UpkeepActions = []string{ActionMachineManage}

// expandAction is what one entry of a rule's allow or deny stands for: "*", and a deny of watching, which takes typing too.
func expandAction(a string, deny bool) []string {
	switch {
	case a == "*":
		return MachineActions
	case a == ActionTerminalWatch && deny:
		return SharedTerminalActions
	}
	return []string{a}
}

// ServiceActions apply to service targets: private_access reaches the service.
var ServiceActions = []string{ActionPrivateAccess}

// ENVActions apply to the env:team target.
var ENVActions = []string{ActionENVRead, ActionENVWrite}

// PolicyActions lists every action the engine decides for each target kind, in display order.
type PolicyActions struct {
	Machine []string `json:"machine"`
	Tunnel  []string `json:"tunnel"`
	Service []string `json:"service"`
	ENV     []string `json:"env"`
}

// ActionsByTarget returns the actions the engine decides for each target kind in a personal or team workspace.
func ActionsByTarget(team bool) PolicyActions {
	machine := slices.Concat(MachineActions, NetworkActions, SharedTerminalActions)
	env := []string{}
	if team {
		machine = slices.Concat(MachineActions, RecordingActions, NetworkActions, SharedTerminalActions, UpkeepActions)
		env = slices.Clone(ENVActions)
	}
	return PolicyActions{
		Machine: machine,
		Tunnel:  slices.Clone(ResourceActions),
		Service: slices.Clone(ServiceActions),
		ENV:     env,
	}
}

// DefaultPrivatePorts are the ports private_access covers when a rule names no ports: the server's
// automatic private access (80, 443 and 1024 and above; shared/machineservices.AutomaticPort). A rule on services
// covers every port of the service's host or range when it names none.
var DefaultPrivatePorts = []PortRange{{From: 80, To: 80}, {From: 443, To: 443}, {From: 1024, To: 65535}}

// Document is one parsed policy file. Order of rules carries no meaning; it is kept so that
// errors and explanations can name a rule by its index.
type Document struct {
	Schema             string              `json:"$schema,omitempty" doc:"The address of this file's JSON Schema, so editors check and complete it; Paperboat ignores it." examples:"[\"https://example.test/policy.schema.json\"]"`
	AllowPrivateAccess *bool               `json:"allow_private_access,omitempty" doc:"Whether rules may give private_access in a team workspace; a personal workspace always has it on and refuses this key." default:"false" examples:"[true]"`
	HoldFiles          string              `json:"hold_files,omitempty" pattern:"^(off|own|team|any)$" doc:"Which machines may hold files for this team while the machine they go to is offline and no storage is connected: own (machines of the sender), team (also machines the team owns), any (also a machine of another member) or off (none, so the send is refused); a personal workspace refuses this key." default:"\"team\"" examples:"[\"own\"]"`
	DefaultAccess      *DefaultAccess      `json:"default_access,omitempty" doc:"Who can open a new tunnel when the person creating it does not choose; an explicit choice wins, and it changes nothing that exists already." examples:"[{\"tunnels\": \"team\"}]"`
	ApproveNewMachines *ApproveNewMachines `json:"approve_new_machines,omitempty" doc:"Whether machines that members add to the team wait until an owner or admin accepts them, or {\"except\": [...]} for everyone but the people and groups listed, whose machines join at once; a personal workspace refuses this key." default:"true" examples:"[false, {\"except\": [\"group:platform\"]}]"`
	RecordingSharing   string              `json:"recording_sharing,omitempty" pattern:"^(anyone|emails|off)$" doc:"Who a recording may be shared with by link: anyone, only people who sign in (chosen by email, or the team), or off; it applies to the shares that exist too." default:"\"anyone\"" examples:"[\"emails\"]"`
	RecordingStart     string              `json:"recording_start,omitempty" pattern:"^(anyone|admins)$" doc:"Who may start recording a team terminal by hand: anyone in it, or only owners and admins; rules with record do not need it, and a personal workspace refuses this key." default:"\"anyone\"" examples:"[\"admins\"]"`
	TerminalSharing    string              `json:"terminal_sharing,omitempty" pattern:"^(anyone|emails|off)$" doc:"Who a terminal may be shared with: anyone, only people who sign in (chosen by email, or the team), or off; it applies to the shares that exist too." default:"\"anyone\"" examples:"[\"emails\"]"`
	Groups             map[string][]string `json:"groups,omitempty" ref:"user" keys:"^group:[a-z0-9][a-z0-9._-]{0,62}$" doc:"Named sets of team members, used as group:<name> in a rule's src, each listing members as user:<email>; a personal workspace refuses this key." examples:"[{\"group:platform\": [\"user:ana@example.test\", \"user:bo@example.test\"]}]"`
	Tags               map[string][]string `json:"tags,omitempty" pattern:"^machine:[^*]+$" keys:"^tag:[a-z0-9][a-z0-9._-]{0,62}$" doc:"Machine tags, used as tag:<name> in a rule's dst, each listing machines as machine:<alias> (in a personal workspace also apps, by name or ID)." examples:"[{\"tag:ci\": [\"machine:ci-1\", \"machine:ci-2\"]}]"`
	Rules              []Rule              `json:"rules,omitempty" doc:"Who may do what on which targets; a deny wins over an allow, what no rule allows is denied, and the order carries no meaning." examples:"[[{\"src\": [\"user:ana@example.test\"], \"dst\": [\"tag:ci\"], \"allow\": [\"terminal\", \"exec\"]}]]"`
	Tests              []Test              `json:"tests,omitempty" doc:"Expectations checked each time the policy is saved; a failing test refuses the save." examples:"[[{\"src\": \"user:ana@example.test\", \"dst\": \"machine:ci-1\", \"allow\": [\"exec\"]}]]"`
	ConfigSync         []ConfigSyncRule    `json:"config_sync,omitempty" doc:"Which config sync repository machines use, chosen by tag; the first matching rule wins, an explicit per-machine choice comes before it, and the machine owner still applies it." examples:"[[{\"dst\": [\"tag:ci\"], \"repository\": \"acme/ci-config\", \"branch\": \"main\"}]]"`
}

// ApproveNewMachines is true, false or {"except": [...]}: everybody's machines wait but those of the members listed.
type ApproveNewMachines struct {
	Off    bool
	Except []string // user:<email> and group:<name>
}

// Who can open a tunnel (its access_mode).
const (
	AccessPublic  = "public"
	AccessPrivate = "private"
	AccessTeam    = "team"
)

// Who a recording may be shared with by link (recording_sharing), and a terminal (terminal_sharing).
const (
	RecordingSharingAnyone = "anyone" // people with the link, chosen people, or the team
	RecordingSharingEmails = "emails" // people who sign in only: chosen by verified email, or the team
	RecordingSharingOff    = "off"
)

// Who may start a recording by hand (recording_start).
const (
	RecordingStartAnyone = "anyone" // anyone attached to the terminal
	RecordingStartAdmins = "admins"
)

// DefaultAccess is who can open what is created without a choice: public when the file does not say.
type DefaultAccess struct {
	Tunnels string `json:"tunnels,omitempty" ref:"accessMode" doc:"Access of new tunnels; a TCP tunnel that would get team is private." default:"\"public\"" examples:"[\"team\"]"`
}

// Defaults returns the default access of new tunnels, public when unset.
func (d Document) Defaults() DefaultAccess {
	if d.DefaultAccess != nil && d.DefaultAccess.Tunnels != "" {
		return *d.DefaultAccess
	}
	return DefaultAccess{Tunnels: AccessPublic}
}

// RecordingShares is who a recording may be shared with; anyone when the file does not say.
func (d Document) RecordingShares() string { return cmp.Or(d.RecordingSharing, RecordingSharingAnyone) }

// TerminalShares is who a terminal may be shared with; anyone when the file does not say.
func (d Document) TerminalShares() string { return cmp.Or(d.TerminalSharing, RecordingSharingAnyone) }

// Which machines may hold files for an offline one (hold_files).
const (
	HoldFilesOff  = "off"
	HoldFilesOwn  = "own"  // machines of the sender
	HoldFilesTeam = "team" // and machines the team owns
	HoldFilesAny  = "any"  // and machines of other members
)

// holdFiles are hold_files' values, each allowing what the one before it does.
var holdFiles = []string{HoldFilesOff, HoldFilesOwn, HoldFilesTeam, HoldFilesAny}

// HoldsFiles is which machines may hold files; the sender's and the team's when the file does not say.
func (d Document) HoldsFiles() string { return cmp.Or(d.HoldFiles, HoldFilesTeam) }

// MayHoldFiles is whether a machine of kind (HoldFilesOwn, HoldFilesTeam or HoldFilesAny) may hold files.
func (d Document) MayHoldFiles(kind string) bool {
	i := slices.Index(holdFiles, kind)
	return i > 0 && i <= slices.Index(holdFiles, d.HoldsFiles())
}

// ConfigSyncFor returns the first config_sync rule whose targets include machine:* or one of
// the machine's tags (added-by: targets among them), and the target that matched.
func (d Document) ConfigSyncFor(machineTags []string) (ConfigSyncRule, string, bool) {
	for _, r := range d.ConfigSync {
		for _, t := range r.Dst {
			if t == "machine:*" || slices.Contains(machineTags, t) {
				label, _, _ := strings.Cut(t, ":#") // added-by:user, without the account's ID
				if _, text := providerRef(strings.TrimPrefix(t, addedBy)); text != "" {
					label += ":" + text
				}
				return r, label, true
			}
		}
	}
	return ConfigSyncRule{}, "", false
}

// ConfigSyncRule picks the config sync repository for the machines in Dst (tag:<name>, machine:* or
// added-by:<user or group>). The first matching rule wins. Without Start it only chooses the repository: the machine
// owner still applies it, and an explicit per-machine choice comes first.
type ConfigSyncRule struct {
	Dst        []string `json:"dst" required:"true" ref:"configSyncTarget" minItems:"1" doc:"The machines the rule covers: machine:*, a tag:<name> defined in tags, added-by:user:<email> or added-by:group:<name>." examples:"[[\"tag:ci\"], [\"machine:*\"]]"`
	Repository string   `json:"repository" required:"true" minLength:"1" maxLength:"512" doc:"The name of a config sync repository this workspace connected: a team's own, or yours in a personal workspace." examples:"[\"acme/config\", \"dotfiles\"]"`
	Branch     string   `json:"branch,omitempty" doc:"The Git branch to sync; in a personal policy, left out, the one the repository is connected with." default:"\"main\"" examples:"[\"main\", \"machines\"]"`
	// AllowOtherRepository nil is the default, true.
	AllowOtherRepository *bool `json:"allow_other_repository,omitempty" doc:"Whether the owner of a machine may choose another repository for it: false refuses that; a team setting." default:"true" examples:"[false]"`
	// Start empty: a machine's owner starts config sync.
	Start string `json:"start,omitempty" pattern:"^automatic$" doc:"With automatic, config sync starts by itself: on machines the team owns at once, on a member's own machine after that member accepts; left out, the machine's owner starts it; a team setting for a GitHub repository the team connected, from which machines only take files." examples:"[\"automatic\"]"`
	Note  string `json:"note,omitempty" doc:"A reminder for people reading the file, which Paperboat ignores." examples:"[\"CI machines share one config repository\"]"`
}

// ConfigSyncStartAutomatic is ConfigSyncRule.Start's one value.
const ConfigSyncStartAutomatic = "automatic"

// Rule allows or denies actions: it has exactly one of Allow and Deny. A deny always wins
// over an allow, so rule order never matters.
type Rule struct {
	Src   []string    `json:"src" required:"true" ref:"subject" minItems:"1" doc:"Who the rule covers: user:<email>, group:<name> (only in a team), group:<name>@<domain> (a group of the team's identity provider), role:owner, role:admin, role:billing, role:auditor, role:member or * for every member." examples:"[[\"user:bo@example.test\"], [\"user:ana@example.test\", \"role:admin\"]]"`
	Dst   []string    `json:"dst" required:"true" ref:"target" minItems:"1" doc:"What the rule covers: machine:<alias>, machine:*, tag:<name>, added-by:user:<email> or added-by:group:<name> (the machines these people added), tunnel:<name>, service:<machine>/<name>, service:<machine>/<network>/<IP or range>, service:<machine>/*, service:* or env:team; one rule names only machines (also by tag or who added them), only tunnels, only services, or only env:team." examples:"[[\"tag:ci\"], [\"machine:web\", \"machine:db\"]]"`
	Allow []string    `json:"allow,omitempty" ref:"action" minItems:"1" doc:"The actions the rule gives, with exactly one of allow and deny per rule; * means every machine action but not record, recording_view, publish_service, public_tunnel, exit_node, terminal_watch, terminal_control or machine_manage." examples:"[[\"terminal\", \"exec\"], [\"*\"]]"`
	Deny  []string    `json:"deny,omitempty" ref:"action" minItems:"1" doc:"The actions the rule takes away, with exactly one of allow and deny per rule; a deny wins over every allow." examples:"[[\"private_access\"]]"`
	Ports []PortRange `json:"ports,omitempty" minItems:"1" doc:"The ports the rule covers, only when allow or deny is exactly [\"private_access\"]; without it an allow on machines covers 80, 443 and 1024-65535, and an allow on services and every deny cover every port." examples:"[[5432, \"8000-8100\"]]"`
	Note  string      `json:"note,omitempty" doc:"A reminder for people reading the file, which Paperboat ignores." examples:"[\"Platform team runs CI\"]"`
}

// Actions returns the rule's action list and whether it is a deny rule.
func (r Rule) Actions() ([]string, bool) {
	if r.Deny != nil {
		return r.Deny, true
	}
	return r.Allow, false
}

type Test struct {
	Src   string   `json:"src" required:"true" ref:"user" doc:"The member to test, as user:<email>." examples:"[\"user:ana@example.test\"]"`
	Dst   string   `json:"dst" required:"true" pattern:"^(machine:[^*]+|tunnel:.+|service:[^*]+/[^/*]+|env:team)$" doc:"The one target to test: machine:<alias>, tunnel:<name>, service:<machine>/<name>, service:<machine>/<network>/<IP or range> or env:team." examples:"[\"machine:ci-1\"]"`
	Allow []string `json:"allow,omitempty" doc:"The actions that must be allowed, each an action name or private_access:<port>; a test has allow, deny or both." examples:"[[\"exec\", \"private_access:5432\"]]"`
	Deny  []string `json:"deny,omitempty" doc:"The actions that must be denied, each an action name or private_access:<port>." examples:"[[\"files\"]]"`
}

// PortRange is inclusive. In the file it is a number (5432) or a string ("8000-8100").
type PortRange struct{ From, To int }

func (p PortRange) String() string {
	if p.From == p.To {
		return fmt.Sprint(p.From)
	}
	return fmt.Sprintf("%d-%d", p.From, p.To)
}

func (p PortRange) MarshalJSON() ([]byte, error) {
	if p.From == p.To {
		return []byte(fmt.Sprint(p.From)), nil
	}
	return []byte(`"` + p.String() + `"`), nil
}

// UnmarshalJSON reads a port (5432) or a range ("8000-8100"), as in a policy file.
func (p *PortRange) UnmarshalJSON(b []byte) error {
	var n int
	if err := json.Unmarshal(b, &n); err == nil {
		*p = PortRange{From: n, To: n}
	} else {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return errors.New("a port is a number or a range like \"8000-8100\"")
		}
		r, ok := parsePortRange(s)
		if !ok {
			return errors.New("a port is a number or a range like \"8000-8100\"")
		}
		*p = r
	}
	if p.From < 1 || p.To > 65535 || p.From > p.To {
		return errors.New("ports are from 1 to 65535")
	}
	return nil
}

func (p PortRange) contains(port int) bool { return port >= p.From && port <= p.To }

// Error is one validation or test failure. Path is a JSON Pointer into the file ("" is the
// whole file); Code is stable and documented in README.md; Message is for people.
type Error struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Errors is sorted by path, then code, then message, so the same input always gives the
// same list.
type Errors []Error

func (e Errors) Error() string {
	if len(e) == 0 {
		return "policy is valid"
	}
	parts := make([]string, 0, min(len(e), 5))
	for i, x := range e {
		if i == 5 {
			parts = append(parts, fmt.Sprintf("and %d more", len(e)-5))
			break
		}
		parts = append(parts, x.String())
	}
	return strings.Join(parts, "; ")
}

func (e Error) String() string {
	where := e.Path
	if where == "" {
		where = "/"
	}
	return where + ": " + e.Code + ": " + e.Message
}

func (e Errors) sorted() Errors {
	sort.SliceStable(e, func(i, j int) bool {
		if e[i].Path != e[j].Path {
			return e[i].Path < e[j].Path
		}
		if e[i].Code != e[j].Code {
			return e[i].Code < e[j].Code
		}
		return e[i].Message < e[j].Message
	})
	return e
}

type collector struct{ errs Errors }

func (c *collector) add(path, code, format string, args ...any) {
	c.errs = append(c.errs, Error{Path: path, Code: code, Message: fmt.Sprintf(format, args...)})
}

func pointer(base string, parts ...any) string {
	var b strings.Builder
	b.WriteString(base)
	for _, p := range parts {
		b.WriteByte('/')
		s := fmt.Sprint(p)
		s = strings.ReplaceAll(s, "~", "~0")
		b.WriteString(strings.ReplaceAll(s, "/", "~1"))
	}
	return b.String()
}
