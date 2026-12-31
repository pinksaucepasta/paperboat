package api

import (
	"encoding/json"
	"fmt"
	hostconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// ResponseDecodeError preserves the protocol cause without displaying response
// keys, values, paths or JSON decoder text, which may contain private data.
type ResponseDecodeError struct{ Err error }

func (*ResponseDecodeError) Error() string { return "paperboat-server returned an invalid response" }
func (e *ResponseDecodeError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func safeRequiredProtocol(value string) string {
	if len(value) == 0 || len(value) > 16 {
		return ""
	}
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != value {
		return ""
	}
	return value
}

// Messages are authored recovery advice, never arbitrary response text. The
// protocol code/status remain available independently for machine decisions.
func apiErrorMessage(code string, status int) string {
	if message, ok := publicAPIMessages[code]; ok {
		return message
	}
	switch status {
	case http.StatusUnauthorized:
		return "The server rejected the credential. Run `pb login` and try again."
	case http.StatusForbidden:
		return "The server denied access to this resource. Check your permissions."
	case http.StatusNotFound:
		return "The requested resource was not found. Check the resource and try again."
	case http.StatusConflict:
		return "The resource state changed. Refresh it and try again."
	case http.StatusRequestTimeout:
		return "The server request timed out. Try again."
	case http.StatusTooManyRequests:
		return "The server rate limit was reached. Wait before trying again."
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "The server rejected the request. Check the supplied values."
	case http.StatusServiceUnavailable:
		return "The service is unavailable. Try again shortly."
	}
	if status >= 500 && status <= 599 {
		return "The server could not complete the request. Try again shortly."
	}
	return "The server rejected the request."
}

// apiErrorMessageFor is apiErrorMessage plus the one server-provided detail a recovery message
// may carry: the plan limit and the console Billing page for the plan-limit refusals.
var updateFloorVersion = lazyre.New(`^[0-9]{4}\.[0-9]{1,2}\.[0-9]{1,2}\.[0-9]{1,6}$`)

func apiErrorMessageFor(code string, status int, details map[string]any) string {
	if message, ok := recipeErrorMessage(code, details); ok {
		return message
	}
	billing := billingURL(details)
	switch code {
	case "machine_limit_reached", "tunnel_limit_reached", "browser_terminal_limit_reached", "raw_tunnels_limit_reached", "tunnel_names_limit_reached":
		return planLimitMessage(code, details, billing)
	case "update_required":
		// The server's own refusal names the floor like the CLI's cached-policy check does (cmd/pb/update_policy.go):
		// the cached policy can be an hour stale, and until then the server's 426 is the only thing the user sees.
		if minimum, _ := details["minimum_version"].(string); updateFloorVersion.MatchString(minimum) {
			return "Update required: Paperboat " + minimum + " or newer. " + apiErrorMessage(code, status)
		}
	case "browser_public_needs_pro":
		if billing != "" {
			return BrowserPublicNeedsPro + " Upgrade: " + billing
		}
		return BrowserPublicNeedsPro
	case "account_deletion_console_only":
		if console := consoleURL(details); console != "" {
			return "Deleting an account is done in the Paperboat console: " + console
		}
	case maintenance.Code:
		encoded, _ := json.Marshal(details)
		return maintenance.FromDetails(encoded).Message(time.Now())
	case "team_limit":
		kind, _ := details["kind"].(string)
		used, _ := details["used"].(float64)
		limit, _ := details["limit"].(float64)
		if noun, ok := teamLimitNouns[kind]; ok && limit >= 1 && used == float64(int64(used)) && limit == float64(int64(limit)) {
			return fmt.Sprintf("Team limit reached: %d of %d %s. Remove one the team no longer uses, then retry.", int64(used), int64(limit), noun)
		}
	case TeamSSORequiredCode:
		if team, _ := details["team_id"].(string); team != "personal" && clientapi.ValidWorkspaceSelector(team) {
			return "Your company sign-in for " + team + " has run out. Run `pb switch " + team + "` to sign in again."
		}
	case ConfirmEmailFirstCode:
		address, _ := details["email"].(string)
		if parsed, err := mail.ParseAddress(address); err != nil || parsed.Address != address || strings.ContainsFunc(address, unicode.IsControl) {
			break
		}
		message := "Confirm your email first: sign in once with " + address + "."
		if link := consoleURL(details); link != "" {
			return message + " Sign in at " + link + " and try again."
		}
		return message + " Do it in the Paperboat console, then try again."
	case "transfer_too_large":
		total, _ := details["total_bytes"].(float64)
		limit, _ := details["max_bytes"].(float64)
		if total > 0 && limit > 0 {
			return "This transfer is " + transferBytes(int64(total)) + ". Automatic sends up to " + transferBytes(int64(limit)) + ". Send less than " + transferBytes(int64(limit)) + "."
		}
	}
	return apiErrorMessage(code, status)
}

// transferBytes is a size for a person: whole MB for the binary caps (500 MB = 524,288,000 bytes), else GB.
func transferBytes(bytes int64) string {
	const mib = 1 << 20
	if bytes%mib == 0 && bytes < 1<<30 {
		return fmt.Sprintf("%d MB", bytes/mib)
	}
	value := fmt.Sprintf("%.1f", float64(bytes)/1e9)
	return strings.TrimSuffix(value, ".0") + " GB"
}

// RawTunnelsNeedPro and BrowserPublicNeedsPro are the server's Free-plan refusals (server httpapi, same text): each
// names Pro, the self-hosted edge that lifts the limit, and the private way.
const (
	RawTunnelsNeedPro     = "Public TCP and UDP tunnels need Pro or your own edge (`pb edge --help`). Privately it works already, with nothing to create: `pb resolve <machine>` shows the address, add the port."
	BrowserPublicNeedsPro = "On the free plan, a link is open only to you and the people you add. Upgrade to Pro to open it to anyone. Or run it on your own edge: self-hosted edges have no plan limits (`pb edge --help`)."
)

// AuthoredRefusal is a refusal that has a sentence of its own for the person (a plan limit, ConfirmEmailFirstCode) as an APIError with its authored message, for clients outside this
// package that decode the server's error envelope themselves (machine bootstrap). Other codes: nil.
func AuthoredRefusal(status int, code string, details map[string]any) *APIError {
	switch code {
	case "machine_limit_reached", "tunnel_limit_reached", "browser_terminal_limit_reached", "raw_tunnels_limit_reached", "tunnel_names_limit_reached", ConfirmEmailFirstCode:
		return &APIError{Status: status, Code: code, Message: apiErrorMessageFor(code, status, details), Details: details}
	}
	return nil
}

// planLimitMessage names the plan's limit and the two ways out: free one up, or upgrade.
func planLimitMessage(code string, details map[string]any, billing string) string {
	limit, _ := details["limit"].(float64)
	message := apiErrorMessage(code, http.StatusConflict)
	if code == "tunnel_names_limit_reached" {
		if used, _ := details["used"].(float64); used >= 1 && used == float64(int64(used)) {
			return fmt.Sprintf("You have %d names reserved. Remove a tunnel or an extra name to add another.", int64(used))
		}
		return message
	}
	plan, _ := details["plan"].(string)
	if plan == "none" { // a server without billing: its safety ceiling, nothing to upgrade
		if code == "tunnel_limit_reached" {
			return fmt.Sprintf("This server allows %d running tunnels in one workspace; each extra name on our domain counts as one. Remove one you no longer use.", int64(limit))
		}
		noun := map[string]string{"machine_limit_reached": "machines", "raw_tunnels_limit_reached": "TCP and UDP tunnels", "browser_terminal_limit_reached": "open browser terminals"}[code]
		return fmt.Sprintf("This server allows %d %s in one workspace. Remove one you no longer use.", int64(limit), noun)
	}
	if plan == "free" && limit == 0 {
		if _, ok := details["limit"]; ok && code == "raw_tunnels_limit_reached" {
			message = RawTunnelsNeedPro
		}
	}
	if limit >= 1 && limit == float64(int64(limit)) {
		switch code {
		case "machine_limit_reached":
			message = fmt.Sprintf("This workspace's plan allows %d machines. Remove machines you no longer use (`pb machine revoke <machine>`) or upgrade.", int64(limit))
		case "tunnel_limit_reached":
			message = fmt.Sprintf("This workspace's plan allows %d running tunnels; each extra name on our domain counts as one. Pause or stop one you no longer need, or upgrade.", int64(limit))
		case "raw_tunnels_limit_reached":
			message = fmt.Sprintf("This workspace's plan allows %d TCP and UDP tunnels. Stop one you no longer need, upgrade, or run your own tunnel edge (self-hosted tunnels are not limited).", int64(limit))
		default:
			message = fmt.Sprintf("This workspace's plan allows %d open browser terminals. Close one you no longer need, or upgrade.", int64(limit))
		}
	}
	if message == RawTunnelsNeedPro && billing != "" {
		message += " Upgrade: " + billing
	} else if billing != "" {
		message = strings.TrimSuffix(message, ".") + ": " + billing
	}
	return message
}

// FreeBrowserGateLine is the one line pb prints for a public temporary tunnel or HTTP tunnel the server marked
// signin_required_free: who can open it, and where to lift it. "" for any other effective access.
func FreeBrowserGateLine(effectiveAccess, upgradeURL string) string {
	if effectiveAccess != "signin_required_free" {
		return ""
	}
	line := "On Free, only you and the people you add can open it, after signing in. Open it to anyone on Pro"
	if upgrade := httpURL(upgradeURL); upgrade != "" {
		return line + ": " + upgrade
	}
	return line + "."
}

// consoleURL is the console page a console-only refusal names, when it is an http(s) URL.
func consoleURL(details map[string]any) string {
	return httpURL(details["console_url"])
}

// billingURL is the console Billing link a plan-limit refusal may carry, when it is an http(s) URL.
func billingURL(details map[string]any) string {
	return httpURL(details["billing_url"])
}

func httpURL(value any) string {
	raw, _ := value.(string)
	if parsed, err := url.Parse(raw); raw != "" && err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != "" && parsed.User == nil {
		return parsed.String()
	}
	return ""
}

// PublicMessage is the authored recovery advice for an audited protocol code, or "".
// teamLimitNouns names what each team_limit kind counts (server teams.LimitError.Noun).
var teamLimitNouns = map[string]string{
	"machine": "machines", "tunnel": "tunnels", "lazy_policy": "tunnels",
	"terminal_session": "shared terminal sessions", "member": "members", "invitation": "pending invitations", "team": "teams for this account",
}

// TeamSSORequiredCode is the server's refusal while only the team's company sign-in is missing.
const TeamSSORequiredCode = "team_sso_required"

// ConfirmEmailFirstCode refuses a computer to an account that a company's sign-in made and whose person has not signed in
// themselves yet.
const ConfirmEmailFirstCode = "confirm_email_first"

// TeamApprovalRequiredCode is its refusal of an API token whose person has not approved it for the team.
const TeamApprovalRequiredCode = "team_approval_required"

func PublicMessage(code string) string { return publicAPIMessages[code] }

// PublicCode projects only audited protocol codes. The raw Code remains
// available for internal branching and is never made safe by identifier syntax.
func (e *APIError) PublicCode() string {
	if e == nil {
		return "api_error"
	}
	if _, ok := publicAPIMessages[e.Code]; ok {
		return e.Code
	}
	return "api_error"
}

var publicAPIMessages = map[string]string{
	"peer_network_too_large":          "This account has more computers than one peer network configuration can carry, so direct and relayed peer connections are off on this computer; exec, terminals and tunnels keep working through Paperboat. Remove computers you no longer use (`pb ls`, then `pb machine revoke`).",
	"peer_network_conflict":           "This computer's peer network key changed while it was registering. Paperboat retries automatically.",
	"clock_skew":                      "This computer's clock is off by more than a minute. Paperboat corrects for it and retries. Turn on automatic time (NTP) in the system settings; a clock set back by minutes can keep other machines from connecting to this one until it catches up.",
	serverfeature.MissingCode:         "This server does not have this yet. It may be older than this pb, or its admin left it out.",
	"update_required":                 "This Paperboat version is no longer supported. Run `pb update` to continue.",
	"access_denied":                   "Access was denied. Sign in with an authorized account.",
	"repository_unreachable":          "The config repository is gone, or GitHub no longer gives Paperboat access to it. Reconnect GitHub in the console, or choose another repository with `pb config sync apply --repository <repository>`.",
	"repository_not_allowed":          "Your team's access policy chooses this machine's config repository. Run `pb config sync apply` without --repository and without pull or push in this machine's config-sync.jsonc.",
	"repository_read_only":            "Machines only read a team's config repository. Set \"mode\": \"pull_only\" in this machine's config-sync.jsonc, or leave mode out, then run `pb config sync apply`.",
	"ip_blocked":                      "Sign-in from this network is blocked. Contact Paperboat support and quote the reference shown with this error.",
	"team_creation_admins_only":       "Only an admin of this server can make a team. Ask them to make one for you.",
	WaitingForApprovalCode:            "Waiting for approval. An admin of this server has to let you in.",
	"address_not_allowed":             "This server does not allow signing in from this network. Use an allowed network, or ask the server's admin.",
	"authorization_pending":           "Authorization is pending. Complete sign-in in the browser.",
	"account_deletion_console_only":   "Deleting an account is done in the Paperboat console. Run `pb account delete` for the link.",
	"machine_team_limit":              "This machine already runs tunnels for as many teams as it can. Delete or pause the tunnels of one of them, or use another machine.",
	"team_limit":                      "Team capacity reached. Remove an entry the team no longer uses, then retry.",
	"machine_limit_reached":           "This workspace's plan machine limit is reached. Remove machines you no longer use (`pb machine revoke <machine>`) or upgrade under Billing in the Paperboat console.",
	"browser_terminal_limit_reached":  "This workspace's plan limit for open browser terminals is reached. Close one you no longer need, or upgrade under Billing in the Paperboat console.",
	"raw_tunnels_limit_reached":       "This workspace's plan limit for TCP and UDP tunnels is reached. Stop one you no longer need, upgrade under Billing in the Paperboat console, or run your own tunnel edge (self-hosted tunnels are not limited).",
	"tunnel_names_limit_reached":      "This workspace has too many names reserved. Remove a tunnel or an extra name to add another.",
	"tunnel_limit_reached":            "This workspace's plan limit for running tunnels is reached; each extra name on our domain counts as one. Pause or stop one you no longer need, or upgrade under Billing in the Paperboat console.",
	"tunnel_ended":                    "This tunnel has ended. Create a new one instead.",
	"tunnel_not_permanent":            "This one cannot be made permanent: a shared file or folder always ends, and a TCP tunnel has no list of people. Share the app itself with `pb tunnel create`.",
	"tunnel_temporary":                "This tunnel is temporary: its name, address and route go with it. Keep it with `pb tunnel make-permanent <tunnel>`, then change it.",
	"tunnel_name_conflict":            "A tunnel with this name already exists. Choose another name.",
	"conflict":                        "The resource state changed. Refresh it and try again.",
	"send_mode_changed":               "The recipient's team changed how it receives files during this send. Retry the transfer.",
	"enrollment_token_used":           "This install command was already used to add a machine. Create a new one with Add machine in the Paperboat console (or `pb machine add`).",
	"enrollment_token_expired":        "This install command expired. Create a new one with Add machine in the Paperboat console (or `pb machine add`).",
	"enrollment_token_invalid":        "This install command is not valid any more (cancelled, revoked or mistyped). Create a new one with Add machine in the Paperboat console (or `pb machine add`).",
	"route_conflict":                  "The route conflicts with an existing route on this hostname (one hostname serves either HTTP or TLS passthrough, and its TCP route once). Remove that route, or create a separate tunnel with `pb tunnel create <name> --from tcp://<host:port>`.",
	"config_compare_stale":            "The conflict changed before it could be compared. Run `pb config conflict list` and compare the current conflict.",
	"config_compare_host_unavailable": "The machine with the conflict is offline or not connected. Start Paperboat on it, then compare again.",
	"terminal_session_limit_reached":  hostconfig.TerminalCeilingMessage(),
	"credits_exhausted":               "Credits are exhausted. Top up credits before trying again.",
	"entitlement_lost":                "Your Paperboat plan is inactive. Restore billing access before trying again.",
	"expired_token":                   "The authorization token expired. Start sign-in again.",
	"favorite_limit_reached":          "The favorite limit was reached. Remove a favorite before adding another.",
	"forbidden":                       "The server denied access to this resource. Check your permissions.",
	"incompatible_client_version":     "This CLI is incompatible with the server; upgrade pb.",
	"internal":                        "The server could not complete the request. Try again shortly.",
	"invalid_server_response":         "The server returned an invalid response. Try again shortly.",
	"invalid_workspace":               "The selected workspace is unavailable. Run `pb switch personal` or choose another workspace.",
	"machine_capability_unavailable":  "This machine is not configured to host terminals.",
	"machine_not_ready":               "The machine is not ready yet. Wait and try again.",
	maintenance.Code:                  "Paperboat is under maintenance.",
	"machine_offline":                 "This terminal host is offline. Start Paperboat on the machine and try again.",
	"machine_revoked":                 "Machine access was revoked. Pair the machine again to restore access.",
	"not_found":                       "The requested resource was not found. Check the resource and try again.",
	"payment_required":                "Your Paperboat plan is inactive. Restore billing access before trying again.",
	"rate_limited":                    "The server rate limit was reached. Wait before trying again.",
	"service_unavailable":             "The service is unavailable. Try again shortly.",
	"slow_down":                       "Authorization polling is too frequent. Wait before trying again.",
	"team_subscription_active":        "This team still has an active subscription or a pending checkout. Cancel the subscription or resolve the checkout under Billing in the Paperboat console, then delete the team.",
	"team_subscription_required":      "An active team subscription is required. Check team billing before trying again.",
	"team_suspended":                  "This team is suspended. Contact support.",
	"tunnel_unavailable":              "The secure tunnel is not available yet. Try again shortly.",
	"unauthenticated":                 "The server rejected the credential. Run `pb login` and try again.",
	"workspace_unavailable":           "The selected workspace is unavailable. Run `pb switch personal` or choose another workspace.",
	"policy_version_conflict":         "The policy was changed by someone else since you read it. Run the command again to work from the latest version.",
	"policy_changes_unconfirmed":      "This save changes who has access and was not confirmed. Review the access changes and confirm them.",
	"invalid_policy":                  "The policy file is not valid. Fix the listed errors and try again.",
	"policy_refuses_change":           "The team's access policy refuses this change, so nothing changed. Change its rules or tests first with `pb policy set`, or ask an owner or admin.",
	"policy_edit_forbidden":           "You cannot save this policy change. Owners and admins edit the policy; members may only change rules for their own machines.",
	"policy_read_forbidden":           "Only owners, admins and auditors can see the access policy. Run `pb policy explain` to see what you can reach.",
	"policy_explain_forbidden":        "Only team owners and admins can explain another member's access.",
	"api_token_name_taken":            "You already have an API token with this name in this workspace. Choose another name or revoke the old token.",
	"invalid_api_token_scope":         "The API token scope is not valid. Fix the listed errors and try again.",
	"api_token_invalid":               "The API token expired or was revoked. Create a new one with `pb api-token create`.",
	"outside_recipe_reach":            "This machine's recipe does not reach that machine or action. Add it to the recipe's \"reach\" list and run `pb recipe update`.",
	"outside_token_scope":             "This API token's scope does not cover this. Use a token whose scope includes it, or sign in with `pb login`.",
	"viewer_policy_needs_person":      "Only a signed-in person can see or change the people who can open a tunnel. Sign in as yourself with `pb login`, or do it on the tunnel's page in the console.",
	"team_sso_required":               "Your company sign-in for a team has run out. Run `pb switch` to see which one and sign in again.",
	ConfirmEmailFirstCode:             "Confirm your email first: sign in once with your email address. Do it in the Paperboat console, then try again.",
	TeamApprovalRequiredCode:          "This team needs its company sign-in, and this API token is not approved for it. The person it belongs to signs in at the company and approves it in the console, under API tokens.",
	"directory_managed":               "This member is managed by your company directory. Change their membership or role in your identity provider.",
	"already_member":                  "Invite step: this person is already a member of the team, so no invitation was sent. Nothing to do; `pb team get <team>` lists the members.",
	"invitation_domain_not_verified":  "This team requires SSO, so invitations go only to its verified domains. Invite an address at a verified domain, or verify the domain with `pb team sso setup <team> --step domain`.",
}

// Operation errors are read projections, not HTTP errors. Keep typed machine
// fields but never treat arbitrary server prose as safe recovery guidance.
// The v1 operation producer owns this single repair action.
func projectOperationError(value *tunnelv1.APIError) {
	if value == nil {
		return
	}
	value.Message = "The operation did not complete."
	if message, ok := publicAPIMessages[value.Code]; ok {
		value.Message = message
	}
	if value.RepairAction != "inspect_operation" {
		value.RepairAction = ""
	}
}
