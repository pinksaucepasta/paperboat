// Package tray is the Paperboat menu bar / system tray app's shared part: the menu for each state (Build), its icons
// and the JSON-lines protocol between the app (cmd/pb-tray, which draws the OS's own menu) and the feed (pb
// __tray-feed, which reads the state and runs the actions). Nothing here touches a window system, so every state is
// tested as text.
package tray

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
)

// Service is how far the local Paperboat service answers.
type Service int

const (
	ServiceMissing  Service = iota // paperboatd does not answer: not installed, or stopped by the OS
	ServiceOff                     // paperboatd answers, the host runtime is turned off (pb daemon stop / Disconnect)
	ServiceStarting                // turned on, the host runtime is not ready yet
	ServiceReady                   // the host runtime answers its local API
)

// Workspace is one entry of `pb switch --json`.
type Workspace struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Active bool   `json:"active"`
	// NeedsSignIn: the team wants a company sign-in the account does not have.
	NeedsSignIn bool `json:"needs_sign_in,omitempty"`
	// SignedInUntil is when the one it has runs out.
	SignedInUntil *time.Time `json:"signed_in_until,omitempty"`
}

// Update is the part of paperboatd's update state (adminapi OpUpdateState, rootupdate.Status) the menu shows.
type Update struct {
	Version   string `json:"version"`
	Available string `json:"available,omitempty"`
	// State is how this computer stands to the version its server names (ServerVersion): "" (nothing to say),
	// "waiting", "available", "held", "needed", "updating", "newer", "withdrawn" or "unknown". Held says what a
	// "held" update waits for.
	State         string `json:"state,omitempty"`
	Held          string `json:"held,omitempty"`
	ServerVersion string `json:"server_version,omitempty"`
	Pending       *struct {
		To string `json:"to"`
	} `json:"pending,omitempty"`
	Last *struct {
		Result string `json:"result"`
		To     string `json:"to,omitempty"`
	} `json:"last,omitempty"`
	Automatic bool `json:"automatic"`
	Supported bool `json:"supported"`
}

// State is everything the menu is built from. The feed fills it; Build reads it.
type State struct {
	Service   Service
	Snapshot  localapi.Snapshot // the daemon's live snapshot (zero when not ready)
	SignedIn  bool
	Account   string      // signed-in email (or name)
	Workspace []Workspace // Personal and each team, one Active
	Machines  []localapi.MachineStatus
	// MachinesKnown is false until the active workspace's machines were read once.
	MachinesKnown bool
	ThisMachine   string // this computer's machine name
	Update        *Update
	Updating      bool // an Update now call runs
	Inbox         int  // incoming files waiting in the active workspace
	Exit          Exit // the exit node this account chose; the ones it may use are in Snapshot.Account
	// TrustPending: the machine guard serves browser HTTPS but its certificate was not approved (pb trust).
	TrustPending bool
	// Controls is false for a local account that is not the installation's login user: paperboatd lets it read
	// status only, so the menu hides Connect, Update and the update setting.
	Controls bool
	// Owner is the installation's login user, named while Controls is false.
	Owner       string
	OpenAtLogin bool
	Report      Report // the last "Report a Problem" run
	Switch      Switch // the last click on the connection switch
	Version     string // this app's version
	Now         time.Time
}

// Exit is this account's exit node choice (exitnode.Load, what pb exit use saves) and this computer's system proxy
// setting (privateproxyconfig.Browser), read only while one is chosen.
type Exit struct {
	Selection exitnode.Selection
	Selected  bool
	Browser   string
}

// Switch is the last click on the connection switch, while it is not done yet or after it failed.
type Switch struct {
	Pending bool   // On is asked for and not reached: the menu shows it instead of Service
	On      bool   // what the click asked for
	Error   string // why it failed, "" when it did not
	Click   int    // its number (Request.Click), so the app knows a menu older than its last click
}

// Report is where a problem report stands: running, sent (its support reference) or failed (why). The zero value is
// "none yet". The menu shows it as a row, because an OS notification can be switched off.
type Report struct {
	Sending   bool
	Reference string
	Next      string // what to do with the reference
	Error     string
}

// Item is one menu row. ID names the action the feed runs; an empty ID is a label. Separator rows have no title.
type Item struct {
	ID       string `json:"id,omitempty"`
	Title    string `json:"title,omitempty"`
	Tooltip  string `json:"tooltip,omitempty"`
	Key      string `json:"key,omitempty"` // macOS key equivalent (Command + Key)
	Disabled bool   `json:"disabled,omitempty"`
	Checkbox bool   `json:"checkbox,omitempty"`
	// Switch is the connection row: Title is the app, Subtitle its status, Checked on or off. macOS draws a switch in
	// the row; a Windows or Linux menu has no switch, so there it is a checkable row (see PlainTitle).
	Switch    bool   `json:"switch,omitempty"`
	Subtitle  string `json:"subtitle,omitempty"`
	Checked   bool   `json:"checked,omitempty"`
	Separator bool   `json:"separator,omitempty"`
	Children  []Item `json:"children,omitempty"`
}

// PlainTitle is the row's one-line title for a menu that cannot draw a switch: "Paperboat: Connected".
func (i Item) PlainTitle() string {
	if i.Switch && i.Subtitle != "" {
		return i.Title + ": " + i.Subtitle
	}
	return i.Title
}

// Menu is the whole tray: its icon, tooltip and rows.
type Menu struct {
	Icon    Icon   `json:"icon"`
	Tooltip string `json:"tooltip"`
	Items   []Item `json:"items"`
	Click   int    `json:"click,omitempty"` // the last switch click this menu knows of (Latch)
}

// MaxMachines is how many machines the submenu lists before "Show all in Console…": a native menu stays usable
// with hundreds of machines that way, and the Console has search and paging for the rest.
const MaxMachines = 15

// Action IDs. Per-item IDs carry their target after a colon (ActionWorkspace + ":" + workspace id).
const (
	ActionConnect     = "connect"
	ActionDisconnect  = "disconnect"
	ActionSignIn      = "sign-in"
	ActionSignOut     = "sign-out"
	ActionAccount     = "account"
	ActionWorkspace   = "workspace"
	ActionCopyMachine = "copy-machine"
	ActionTerminal    = "terminal"
	ActionCopySSH     = "copy-ssh"
	ActionMachinePage = "machine-page"
	ActionMachines    = "machines"
	ActionInbox       = "inbox"
	ActionExitNode    = "exit-node" // + ":" + machine id; nothing after the colon is None
	ActionUpdate      = "update"
	ActionTrust       = "trust"
	ActionOpenAtLogin = "open-at-login"
	ActionAutoUpdate  = "auto-update"
	ActionReport      = "report"
	ActionCopyReport  = "copy-report"
	ActionHide        = "hide"
	ActionConsole     = "console"
	ActionQuit        = "quit"
)

func sep() Item { return Item{Separator: true} }

// Build turns a state into the menu. It is a pure function: same state, same menu.
func Build(s State) Menu {
	status, icon := headline(s)
	m := Menu{Icon: icon, Tooltip: "Paperboat: " + status + exitTooltip(s), Click: s.Switch.Click}
	add := func(items ...Item) { m.Items = append(m.Items, items...) }
	// One switch row: the app name, its status underneath and a switch that connects or disconnects. Where there is
	// nothing to switch the status is a plain label.
	switched := s.Service != ServiceMissing && s.Controls && (s.SignedIn || s.Service != ServiceReady)
	if switched {
		on := s.Service != ServiceOff
		if s.Switch.Pending {
			on = s.Switch.On
		}
		add(Item{ID: SwitchAction(!on), Title: "Paperboat", Subtitle: status, Switch: true, Checked: on})
		if s.Switch.Error != "" {
			add(note(s.Switch.Error))
		}
	} else {
		add(Item{Title: status, Disabled: true})
	}
	for _, line := range healthLines(s) {
		add(note(line))
	}
	if warning := exitWarning(s); warning.Title != "" {
		add(warning)
	}

	switch {
	case s.Service == ServiceMissing:
		add(sep())
	case !s.Controls:
		add(Item{Title: "Set up for " + s.Owner + " on this computer", Disabled: true}, sep())
	case !s.SignedIn && s.Service == ServiceReady:
		add(Item{ID: ActionSignIn, Title: "Sign In…"}, sep())
	default:
		add(sep())
		if s.SignedIn {
			add(accountItems(s)...)
			add(sep())
		}
		add(machineItems(s)...)
		if s.SignedIn && s.Service == ServiceReady {
			add(exitNodeItem(s))
		}
		if s.Inbox > 0 {
			add(Item{ID: ActionInbox, Title: fmt.Sprintf("Inbox: %d waiting", s.Inbox)})
		}
		add(sep())
	}

	if items := maintenanceItems(s); len(items) > 0 {
		add(items...)
		add(sep())
	}
	add(settingsItem(s), Item{ID: ActionConsole, Title: "Open Console"}, sep(), Item{ID: ActionQuit, Title: "Quit Paperboat", Key: "q"})
	return m
}

// SwitchAction is the action that turns the connection on or off.
func SwitchAction(on bool) string {
	if on {
		return ActionConnect
	}
	return ActionDisconnect
}

// switching is the status line from a click on the switch until its state is reached.
func switching(on bool) string {
	if on {
		return "Connecting…"
	}
	return "Disconnecting…"
}

// note is a label row, cut to keep the menu narrow, whole in its tooltip.
func note(line string) Item {
	item := Item{Title: shorten(line, maxHealthLine), Disabled: true}
	if item.Title != line {
		item.Tooltip = line
	}
	return item
}

// headline is the first row and the icon. Order: what blocks use first, then what needs attention, then updates.
func headline(s State) (string, Icon) {
	switch {
	case s.Service == ServiceMissing:
		return "Paperboat isn't running", IconOff
	case s.Switch.Pending:
		return switching(s.Switch.On), IconConnecting
	case s.Controls && s.Switch.Error != "" && s.Switch.On:
		return "Couldn't connect", IconAttention
	case s.Controls && s.Switch.Error != "":
		return "Couldn't disconnect", IconAttention
	case s.Service == ServiceOff:
		return "Disconnected", IconOff
	case s.Service == ServiceStarting:
		return "Connecting…", IconConnecting
	case !s.Controls:
		return "Connected", IconConnected
	case !s.SignedIn:
		return "Signed out", IconAttention
	}
	status, icon := "Connected", IconConnected
	if s.Snapshot.OfflineOnly() {
		status, icon = "Reconnecting…", IconConnecting
	}
	if _, on := maintenanceTitle(s.Snapshot); on { // expected and nothing to do: not an error
		status, icon = underMaintenance, IconConnecting
	}
	// Blocked web browsing comes first; an exit node in use hides only news the menu itself tells, so the user always
	// knows where their browsing goes.
	switch {
	case exitBlocked(s):
		icon = IconExitBlocked
	case hasError(s.Snapshot) || rolledBack(s.Update) || exitUnused(s):
		icon = IconAttention
	case exitStatus(s).State == exitnode.Active:
		icon = IconExit
	case s.Updating || pendingUpdate(s.Update) != "" || availableUpdate(s) != "":
		icon = IconUpdate
	case s.Inbox > 0 && icon == IconConnected:
		icon = IconInbox
	}
	return status, icon
}

// underMaintenance is the sentence without its end; the end has a row of its own, so the menu stays narrow.
var underMaintenance = maintenance.Notice{}.Sentence(time.Time{})

// maintenanceTitle is the service's sentence while the server is in maintenance.
func maintenanceTitle(snapshot localapi.Snapshot) (string, bool) {
	for _, item := range snapshot.Health {
		if item.Code == maintenance.Code {
			return item.Title, true
		}
	}
	return "", false
}

func hasError(snapshot localapi.Snapshot) bool {
	if snapshot.OfflineOnly() {
		return false
	}
	for _, item := range snapshot.Health {
		if item.Severity == "error" || item.Severity == "critical" {
			return true
		}
	}
	return false
}

// maxHealthLine keeps the menu narrow: a native menu grows as wide as its longest row.
const maxHealthLine = 52

// healthLines are the daemon's own health titles (at most three, the rest counted), shown under the headline.
func healthLines(s State) []string {
	if s.Service != ServiceReady || !s.SignedIn {
		return nil
	}
	if title, on := maintenanceTitle(s.Snapshot); on {
		if end := strings.TrimSpace(strings.TrimPrefix(title, underMaintenance)); end != "" {
			return []string{end}
		}
		return nil
	}
	if s.Snapshot.OfflineOnly() {
		return nil
	}
	var lines []string
	for _, item := range s.Snapshot.Health {
		if strings.TrimSpace(item.Title) != "" {
			lines = append(lines, item.Title)
		}
	}
	if len(lines) > 3 {
		lines = append(lines[:2], fmt.Sprintf("%d more issues: see Open Console", len(lines)-2))
	}
	return lines
}

func accountItems(s State) []Item {
	account := s.Account
	if account == "" {
		account = "Account"
	}
	items := []Item{{Title: account, Children: []Item{{ID: ActionAccount, Title: "Account Settings in Console"}, sep(), {ID: ActionSignOut, Title: "Sign Out"}}}}
	if len(s.Workspace) > 0 {
		var children []Item
		active := ""
		for _, w := range s.Workspace {
			name := w.Name
			if w.NeedsSignIn || w.SignedInUntil != nil && !s.Now.Before(*w.SignedInUntil) {
				name += " (needs company sign-in)"
			}
			children = append(children, Item{ID: ActionWorkspace + ":" + w.ID, Title: name, Checkbox: true, Checked: w.Active})
			if w.Active {
				active = w.Name
			}
		}
		title := "Workspace"
		if active != "" {
			title += ": " + active
		}
		items = append(items, Item{Title: title, Children: children})
	}
	return items
}

func machineItems(s State) []Item {
	var items []Item
	if s.ThisMachine != "" {
		items = append(items, Item{ID: ActionCopyMachine, Title: "This Machine: " + s.ThisMachine, Tooltip: "Copy the machine name"})
	}
	if !s.SignedIn {
		return items
	}
	machines := append([]localapi.MachineStatus(nil), s.Machines...)
	sort.SliceStable(machines, func(i, j int) bool {
		oi, oj := online(machines[i]), online(machines[j])
		if oi != oj {
			return oi
		}
		return strings.ToLower(machines[i].Alias) < strings.ToLower(machines[j].Alias)
	})
	var children []Item
	switch {
	case !s.MachinesKnown:
		children = []Item{{Title: "Loading…", Disabled: true}}
	case len(machines) == 0:
		children = []Item{{Title: "No machines in this workspace", Disabled: true}}
	}
	for i, machine := range machines {
		if i == MaxMachines {
			break
		}
		children = append(children, Item{Title: machine.Alias, Children: []Item{
			{Title: machineState(machine, s.Now), Disabled: true},
			sep(),
			{ID: ActionTerminal + ":" + machine.ID, Title: "Open Terminal"},
			{ID: ActionCopySSH + ":" + machine.ID, Title: "Copy SSH Command"},
			{ID: ActionMachinePage + ":" + machine.ID, Title: "Show in Console"},
		}})
	}
	title := "Machines"
	if s.MachinesKnown {
		title = fmt.Sprintf("Machines (%d online)", countOnline(machines))
	}
	if len(machines) > MaxMachines {
		children = append(children, sep(), Item{ID: ActionMachines, Title: fmt.Sprintf("Show All %d in Console…", len(machines))})
	} else if len(machines) > 0 {
		children = append(children, sep(), Item{ID: ActionMachines, Title: "Show in Console…"})
	}
	return append(items, Item{Title: title, Children: children})
}

func online(m localapi.MachineStatus) bool {
	return m.RuntimeState == "ready" || m.RuntimeState == "degraded"
}

func countOnline(machines []localapi.MachineStatus) int {
	n := 0
	for _, m := range machines {
		if online(m) {
			n++
		}
	}
	return n
}

// machineState is the machine's one-line status: platform, state and the path this computer uses to it.
func machineState(m localapi.MachineStatus, now time.Time) string {
	parts := []string{}
	if p := platformName(m.Platform); p != "" {
		parts = append(parts, p)
	}
	switch {
	case online(m):
		state := "Online"
		if m.RuntimeState == "degraded" {
			state = "Online, degraded"
		}
		switch m.SelectedPath {
		case "direct":
			state += " · direct"
		case "relay":
			state += " · relayed"
			if m.RelayRegion != "" {
				state += " (" + m.RelayRegion + ")"
			}
		}
		parts = append(parts, state)
	case m.RuntimeState == "failed":
		parts = append(parts, "Not working")
	default:
		state := "Offline"
		if m.LastObservedAt != nil && !now.IsZero() {
			state += " " + ago(now.Sub(*m.LastObservedAt))
		}
		parts = append(parts, state)
	}
	return strings.Join(parts, " · ")
}

func platformName(p string) string {
	switch {
	case strings.HasPrefix(p, "linux"):
		return "Linux"
	case strings.HasPrefix(p, "darwin"):
		return "macOS"
	case strings.HasPrefix(p, "windows"):
		return "Windows"
	}
	return ""
}

// ago is a coarse age ("5 min", "3 h", "2 days"), coarse so the menu changes rarely.
func ago(d time.Duration) string {
	switch {
	case d < 2*time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("for %d min", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("for %d h", int(d/time.Hour))
	}
	return fmt.Sprintf("for %d days", int(d/(24*time.Hour)))
}

func pendingUpdate(u *Update) string {
	if u == nil || u.Pending == nil {
		return ""
	}
	return u.Pending.To
}

func rolledBack(u *Update) bool {
	return u != nil && u.Last != nil && u.Last.Result == "rolled_back" && u.Pending == nil
}

// availableUpdate is the version this computer's update to the server's version would install, while one waits.
func availableUpdate(s State) string {
	u := s.Update
	if u == nil || !u.Supported || u.Available == u.Version {
		return ""
	}
	switch u.State {
	case "waiting", "available", "held", "needed":
		return u.Available
	}
	return ""
}

// heldBy is what a held update waits for, by the service's name for it.
var heldBy = map[string]string{
	"ssh stream":    "Waiting for an open SSH session",
	"forward":       "Waiting for an open tunnel",
	"file transfer": "Waiting for a file transfer",
}

// updateItems is the waiting or running update, or why this computer's version stays.
func updateItems(s State) []Item {
	u := s.Update
	if u == nil {
		return nil
	}
	if s.Updating || u.State == "updating" || pendingUpdate(u) != "" {
		version := pendingUpdate(u)
		if version == "" {
			version = u.Available
		}
		return []Item{{Title: strings.TrimSpace("Updating to "+version) + "…", Disabled: true}}
	}
	stays := func(title, tooltip string) []Item { return []Item{{Title: title, Tooltip: tooltip, Disabled: true}} }
	switch u.State {
	case "newer":
		return stays("Newer than your server",
			"pb "+u.Version+" is newer than your server ("+u.ServerVersion+") and stays as it is.")
	case "withdrawn":
		return stays(u.ServerVersion+" was withdrawn: tell your admin",
			u.ServerVersion+" was withdrawn. Your admin must update the server.")
	case "unknown":
		return stays("Server names an unknown version: tell your admin",
			"This server names a version of pb that does not exist. Tell your admin.")
	}
	version := availableUpdate(s)
	if version == "" {
		return nil
	}
	title := "Update waiting: "
	switch u.State {
	case "available":
		title = "Update available: "
	case "needed":
		title = "Update needed: "
	}
	item := Item{Title: title + version, Disabled: !s.Controls}
	if s.Controls {
		item.ID = ActionUpdate
	}
	if why := heldBy[u.Held]; u.State == "held" && why != "" {
		if s.Controls {
			item.Title = "Update now: " + version
		}
		return []Item{{Title: why, Disabled: true}, item}
	}
	return []Item{item}
}

func maintenanceItems(s State) []Item {
	items := updateItems(s)
	if rolledBack(s.Update) {
		items = append(items, Item{Title: "Update to " + s.Update.Last.To + " failed and was undone", Disabled: true})
	}
	if s.Service == ServiceReady && s.TrustPending {
		items = append(items, Item{ID: ActionTrust, Title: "Set Up Browser HTTPS…", Tooltip: "Trust this computer's certificate so private addresses open over HTTPS"})
	}
	return append(items, reportItems(s.Report)...)
}

// reportItems is the problem report's progress or result: the reference copies on a click, a failure retries.
func reportItems(r Report) []Item {
	switch {
	case r.Sending:
		return []Item{{Title: "Sending problem report…", Disabled: true}}
	case r.Reference != "":
		return []Item{{ID: ActionCopyReport, Title: "Report sent: " + r.Reference + " (copy)", Tooltip: r.Next}}
	case r.Error != "":
		return []Item{{ID: ActionReport, Title: "Report failed: " + shorten(r.Error, 70) + " (click to retry)", Tooltip: r.Error}}
	}
	return nil
}

// shorten cuts text to at most n runes, ending in an ellipsis when it cut.
func shorten(text string, n int) string {
	if runes := []rune(text); len(runes) > n {
		return string(runes[:n-1]) + "…"
	}
	return text
}

func settingsItem(s State) Item {
	children := []Item{{ID: ActionOpenAtLogin, Title: "Open at Login", Checkbox: true, Checked: s.OpenAtLogin}}
	if s.Controls && s.Update != nil && s.Update.Supported {
		children = append(children, Item{ID: ActionAutoUpdate, Title: "Update Automatically", Checkbox: true, Checked: s.Update.Automatic})
	}
	report := Item{ID: ActionReport, Title: "Report a Problem…"}
	if s.Report.Sending {
		report = Item{Title: "Sending Problem Report…", Disabled: true}
	}
	children = append(children, sep(),
		Item{ID: ActionHide, Title: "Hide from Menu Bar", Tooltip: "Open the Paperboat app to bring it back"},
		report, sep(), Item{Title: "Paperboat " + s.Version, Disabled: true})
	return Item{Title: "Settings", Children: children}
}

// Text renders a menu as indented text, the form the golden tests compare.
func (m Menu) Text() string {
	var out strings.Builder
	fmt.Fprintf(&out, "[icon %s] %s\n", m.Icon, m.Tooltip)
	writeItems(&out, m.Items, 0)
	return out.String()
}

func writeItems(out *strings.Builder, items []Item, depth int) {
	for _, item := range items {
		indent := strings.Repeat("    ", depth)
		if item.Separator {
			fmt.Fprintf(out, "%s----\n", indent)
			continue
		}
		mark := ""
		if item.Switch {
			mark = "[switch off] "
			if item.Checked {
				mark = "[switch on] "
			}
		}
		if item.Checkbox {
			mark = "[ ] "
			if item.Checked {
				mark = "[x] "
			}
		}
		suffix := ""
		if item.Disabled {
			suffix = "  (disabled)"
		}
		if item.ID != "" {
			suffix += "  <" + item.ID + ">"
		}
		if len(item.Children) > 0 {
			suffix += "  >"
		}
		title := item.Title
		if item.Switch {
			title += "  (" + item.Subtitle + ")"
		}
		fmt.Fprintf(out, "%s%s%s%s\n", indent, mark, title, suffix)
		writeItems(out, item.Children, depth+1)
	}
}
