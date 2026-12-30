package exitnode

import "fmt"

// State is whether the selected exit node carries traffic now.
type State string

const (
	// Off: no exit node is selected.
	Off State = "off"
	// Active: browsers and apps that use the system proxy go through the exit node.
	Active State = "active"
	// Offline: selected but its machine is offline: what goes to it is refused, never sent directly.
	Offline State = "offline"
	// NotAllowed: selected but no longer offered to this user (exit_node policy or offer withdrawn); refused too.
	NotAllowed State = "not_allowed"
	// SignInDue: selected in a team whose SSO sign-in is due; refused too, until the person signs in.
	SignInDue State = "sign_in_due"
)

// Browser setting of this computer, as privateproxyconfig.Browser names it.
const (
	browserPaperboat = "paperboat"
	browserOther     = "other_proxy"
	browserNoDesktop = "no_desktop"
)

// Status is the selection evaluated against what the server says now, and what this computer sends to it.
type Status struct {
	State     State  `json:"state"`
	MachineID string `json:"machine_id,omitempty"`
	Machine   string `json:"machine,omitempty"`
	Line      string `json:"message"`
	// Browser is this computer's system proxy setting: paperboat, other_proxy, no_desktop or not_set.
	Browser string `json:"browser,omitempty"`
	// SOCKS5 is the local proxy's address, for apps that do not use the system proxy.
	SOCKS5 string `json:"socks5,omitempty"`
	// OtherApps says what every other app does and how to send one through the exit node.
	OtherApps string `json:"other_apps,omitempty"`
}

const blocked = " Web browsing and apps that use the system proxy are blocked, not sent directly. Run `pb exit off` to use your own network."

// WaitsForSignIn is the status of a selection while its team's SSO sign-in is due.
func WaitsForSignIn(selection Selection) Status {
	return Status{State: SignInDue, MachineID: selection.MachineID, Machine: selection.Alias,
		Line: "The team you use " + selection.Alias + " in requires single sign-on, and your sign-in is due. Run `pb login` and sign in through your company's identity provider." + blocked}
}

// Evaluate decides the state of a selection: allowed is the viewer snapshot's exit_node for the machine
// (offered and permitted), online whether the machine is connected.
func Evaluate(selection Selection, selected, allowed, online bool) Status {
	status := Status{State: Off, Line: "No exit node. All apps use your network."}
	if !selected {
		return status
	}
	status.MachineID, status.Machine = selection.MachineID, selection.Alias
	switch {
	case !allowed:
		status.State = NotAllowed
		status.Line = "You may no longer use " + selection.Alias + " as an exit node: its managers offer it with `pb exit offer`, and the policy action exit_node decides who may use it." + blocked
	case !online:
		status.State = Offline
		status.Line = selection.Alias + " is offline." + blocked
	default:
		status.State = Active
		status.Line = "Web browsing and apps that use the system proxy go through " + selection.Alias + "."
	}
	return status
}

// OnThisComputer adds what this computer's browser setting and local proxy make of a selected exit node.
func (s Status) OnThisComputer(browser, socks5 string) Status {
	if s.State == Off {
		return s
	}
	s.Browser, s.SOCKS5 = browser, socks5
	switch browser {
	case browserPaperboat:
	case browserOther:
		s.Line = "Web browsing does not go through " + s.Machine + ": this computer already uses another proxy setting (yours or your company's), and Paperboat leaves it in place. Turn that setting off to use the exit node."
	case browserNoDesktop:
		s.Line = "Web browsing does not go through " + s.Machine + " by itself: Paperboat found no desktop session whose proxy it can set (GNOME, Ubuntu and similar desktops)."
	default:
		s.Line = "Web browsing does not go through " + s.Machine + " yet: the system proxy is not set. If this lasts longer than a minute, run `pb daemon restart`."
	}
	if browser != browserPaperboat && s.State == Offline {
		s.Line += " " + s.Machine + " is offline."
	}
	if browser != browserPaperboat && s.State == NotAllowed {
		s.Line += " You may also no longer use " + s.Machine + " as an exit node."
	}
	if browser != browserPaperboat && s.State == SignInDue {
		s.Line += " Your team's single sign-on is also due: run `pb login`."
	}
	s.OtherApps = "Other apps use your own network."
	if socks5 != "" {
		s.OtherApps += fmt.Sprintf(" To send one through %[1]s, set its SOCKS5 proxy to %[2]s, for example:\n  curl -x socks5h://%[2]s <url>   or   git -c http.proxy=socks5h://%[2]s clone <url>", s.Machine, socks5)
	}
	return s
}
