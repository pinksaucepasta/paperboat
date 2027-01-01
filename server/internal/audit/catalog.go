package audit

import (
	"slices"
	"strings"
)

// Kind is what the activity log shows for an event type: the area it is filed under and what happened, as the
// middle of a sentence ("<actor> <phrase> <target>").
type Kind struct {
	Area   string `json:"area"`
	Phrase string `json:"phrase"`
}

// Areas is the closed set of activity areas a customer can choose. "other" holds every event type the catalog does not name.
var Areas = []string{"account", "machines", "sessions", "network", "files", "environment", "recipes", "team", "agents", "billing", "support", "other", Automatic}

// Automatic is the area that lists what the other lists leave out (read.go); an event's own area stays the one it is filed under.
const Automatic = "automatic"

// Operators is the area of what only Paperboat's own staff and servers do. No customer's log offers it.
const Operators = "operators"

// catalog names every event type the server writes: the thing it is about, a dot, and what happened to it in the past tense.
// audit.Writer refuses an unknown type under test, and TestCatalogMatchesSource checks the writers, so a new
// event type must be added here.
var catalog = map[string]Kind{}

func init() {
	for area, kinds := range map[string]map[string]string{
		"account": {
			"user.signed_in":               "signed in",
			"user.signed_out":              "signed out",
			"user.registered":              "made an account",
			"user.sign_in_failed":          "failed to sign in",
			"user.password_changed":        "changed their password",
			"user.password_reset":          "set a new password through a link",
			"user.second_factor_on":        "turned on the second factor",
			"user.second_factor_off":       "turned off the second factor",
			"user.recovery_code_used":      "signed in with a recovery code",
			"user.recovery_codes_replaced": "made new recovery codes",
			"user.provider_connected":      "connected a sign-in provider",
			"user.passkey_added":           "added the passkey",
			"user.passkey_renamed":         "renamed the passkey",
			"user.passkey_removed":         "removed the passkey",
			"user.provider_disconnected":   "disconnected a sign-in provider",
			"user.signed_out_elsewhere":    "signed out everywhere else",
			"user.signed_out_by_provider":  "was signed out by a sign-in provider",
			"cli.approved":                 "approved a CLI sign-in",
			"cli.signed_out":               "signed out a CLI",
			"api_token.signed_in":          "signed in with an API token",
			"device_sign_in.requested":     "asked to add a computer",
			"device_sign_in.completed":     "signed in on a machine",
			"device_sign_in.approved":      "approved a machine sign-in",
			"device_sign_in.denied":        "denied a machine sign-in",
			"api_token.created":            "created an API token",
			"api_token.revoked":            "revoked an API token",
			"api_token.approved":           "approved an API token for the team",
			"api_token.refused":            "was refused with the API token",
			"user.encryption_keys_created": "set up end-to-end encryption keys",
			"github.connected":             "connected GitHub",
			"github.disconnected":          "disconnected GitHub",
			"user.banned":                  "banned",
			"user.unbanned":                "lifted the ban of",
			"user.signed_out_everywhere":   "signed out every device of",
			"user.session_ended":           "ended one sign-in of",
		},
		// "agents" is the person's AI agents (hosted MCP clients and `pb mcp`): connecting, what they may change,
		// and every tool call they make. Tool calls would drown the account events.
		"agents": {
			"agent.connected":           "connected an AI agent",
			"agent.sign_in_expired":     "an AI agent's sign-in expired",
			"agent.disconnected":        "disconnected an AI agent",
			"agent.approved":            "approved an AI agent for the team",
			"agent.confirmed":           "approved an AI agent",
			"agent.removed":             "removed an AI agent from the team",
			"agent.permissions_changed": "changed what an AI agent may do",
			"agent.tool_called":         "an AI agent called a tool",
			"agent.refused":             "refused to connect an AI agent",
			"agent.signed_out":          "an AI agent signed itself out",
			"agent.token_reused":        "an AI agent was signed out because a used token came back",
		},
		"machines": {
			"machine.set_up":                 "set up the machine",
			"machine.setup_resumed":          "resumed setting up the machine",
			"machine.installation_resumed":   "resumed installing",
			"machine.installation_prepared":  "prepared the installation of",
			"machine.enrollment_started":     "started adding a machine",
			"machine.added":                  "added the machine",
			"machine.enrollment_cancelled":   "cancelled adding a machine",
			"machine.enrollment_restarted":   "restarted adding a machine",
			"machine.installation_failed":    "couldn't finish installing",
			"machine.installation_retried":   "retried installing",
			"machine.renamed":                "renamed the machine",
			"machine.type_changed":           "set the type of the machine",
			"machine.removed":                "removed the machine",
			"machine.disconnected":           "disconnected",
			"machine.denied":                 "denied the machine",
			"machine.replaced":               "replaced the machine",
			"machine.revoked":                "revoked",
			"machine.deleted":                "finished removing",
			"machine.sleep_settings_changed": "changed sleep settings on",
			"machine.update_requested":       "asked to update",
			"machine.update_answered":        "answered an update request for",
			"ssh.host_keys_seen":             "saw new SSH host keys on",
			"ssh.host_keys_accepted":         "accepted new SSH host keys on",
			"ssh.registered":                 "registered SSH on",
			"ssh.registered_again":           "registered SSH again on",
			"ssh.port_changed":               "changed the SSH port on",
			"ssh.user_key_rotated":           "rotated the key that signs SSH logins of",
			"network_identity.requested":     "asked to enroll a machine",
			"network_identity.renewed":       "renewed a machine enrollment",
			"network_certificate.registered": "registered a machine certificate",
			"network_certificate.revoked":    "revoked a machine certificate",
			"network_keys.registered":        "registered network keys",
			"network_keys.rotated":           "rotated network keys",
			"network_certificate.renewed":    "renewed the network certificate",
			"machine.shared":                 "shared a machine with the team",
			"machine.unshared":               "stopped sharing a machine with the team",
			"machine.team_requested":         "asked to add a machine to the team",
			"machine.team_accepted":          "accepted a machine into the team",
			"machine.team_declined":          "declined a machine for the team",
			"machine.team_removed":           "removed a machine from",
			"machine.moved_to_team":          "moved a machine into",
			"machine.moved_to_personal":      "moved a machine out of",
			"machine.access_granted":         "gave a member access to a machine",
		},
		"sessions": {
			"machine.access_started":          "opened access to",
			"machine.access_denied":           "was refused access to",
			"machine.access_ended":            "closed access to",
			"recording.started":               "started recording on",
			"recording.stopped":               "stopped recording on",
			"recording.deleted":               "deleted a recording on",
			"sdk.authorized":                  "authorized an SDK call on",
			"sdk.operation_ended":             "finished an SDK operation on",
			"terminal.browser_access_changed": "changed browser access to",
			"terminal.code_access_changed":    "changed join-code access to",
			"terminal.shared":                 "shared a terminal with the team",
			"terminal.share_ended":            "ended a terminal shared with the team",
			"terminal.renamed":                "renamed the terminal",
			"terminal.started":                "started the terminal",
			"terminal.ended":                  "ended the terminal",
			"terminal.deleted":                "deleted the terminal",
			"terminal.join_authorized":        "joined a terminal shared with the team",
			"terminal.joined":                 "joined a terminal shared with the team",
			"recording.key_created":           "set up the recording key of",
			"recording.key_rotated":           "rotated the recording key of",
			"recording.key_reset":             "reset the recording key of",
			"recording.access_granted":        "gave members access to the recordings of",
			"recording.replayed":              "replayed a recording from",
			"recording.renamed":               "renamed a recording from",
			"recording.shared":                "shared a recording from",
			"recording.share_changed":         "changed who can open a shared recording from",
			"recording.share_stopped":         "stopped sharing a recording from",
			"recording.share_opened":          "opened a shared recording from",
			"recording.commands_listed":       "looked up the command lines of recordings from",
		},
		"network": {
			"tunnel.started":                 "started the tunnel",
			"tunnel.stopped":                 "stopped the tunnel",
			"tunnel.access_changed":          "changed who can open the tunnel",
			"inspector.opened":               "opened the inspector of",
			"access_key.created":             "created an access key for",
			"access_key.deleted":             "deleted an access key of",
			"tunnel.expired":                 "let the tunnel expire:",
			"tunnel.owner_lost":              "lost the session that owns the tunnel",
			"domain.added":                   "added the domain",
			"domain.removed":                 "removed the domain",
			"tunnel.domain_created":          "added a domain to",
			"tunnel.domain_deleted":          "removed a domain from",
			"tunnel.created":                 "created the tunnel",
			"tunnel.updated":                 "updated the tunnel",
			"tunnel.paused":                  "paused the tunnel",
			"tunnel.resumed":                 "resumed the tunnel",
			"tunnel.deleted":                 "deleted the tunnel",
			"tunnel.address_changed":         "changed the address of the tunnel",
			"tunnel.address_change_started":  "started changing the address of the tunnel",
			"tunnel.address_change_failed":   "could not change the address of the tunnel",
			"tunnel.route_created":           "added a route to",
			"tunnel.route_updated":           "changed a route on",
			"tunnel.route_deleted":           "removed a route from",
			"tunnel.operation_cancelled":     "cancelled an operation on",
			"private_access.used":            "used private access to",
			"private_access.denied":          "was refused private access to",
			"private_access.granted":         "got private access to",
			"private_access.edge_refused":    "was refused by an edge for",
			"server.removed":                 "removed a self-hosted server",
			"server.enrollment_issued":       "issued a self-hosted server enrollment",
			"server.update_requested":        "asked to update the self-hosted server",
			"server.enrolled":                "enrolled a self-hosted server",
			"server.replaced":                "replaced a self-hosted server",
			"server.line_created":            "made a command that adds a node to",
			"server.changed":                 "changed the node",
			"server.shared_added":            "started using a self-hosted server with a code",
			"team.tunnels_changed":           "changed which tunnels belong to",
			"team.private_access_changed":    "changed whether members may use private access",
			"service.published":              "published the service",
			"service.changed":                "changed the service",
			"service.address_changed":        "changed the address of",
			"service.followed":               "followed",
			"service.unpublished":            "unpublished the service",
			"service.host_added":             "gave a device its own address on",
			"service.device_woken":           "sent a wake-up to",
			"machine.exit_node_offered":      "started offering an exit node on",
			"machine.exit_node_withdrawn":    "stopped offering an exit node on",
			"machine.private_access_changed": "changed private access to",
			"machine.front_desk_changed":     "changed the front desk of",
			"machine.browser_access_changed": "changed browser access to a port on",
			"machine.browser_access_removed": "removed browser access to a port on",
			"server.region_added":            "added the server region",
			"server.edges_changed":           "changed the edge servers of",
			"server.pool_changed":            "changed which servers are used by",
			"server.region_renamed":          "renamed the server region to",
			"server.region_removed":          "removed the server region",
			"server.share_code_created":      "made a code that shares the server",
		},
		"files": {
			"inbox.folder_changed":         "changed the Inbox folder on",
			"inbox.folder_reset":           "reset the Inbox folder on",
			"inbox.session_folder_changed": "changed the Inbox folder for a session on",
			"inbox.session_folder_reset":   "reset the Inbox folder for a session on",
			"inbox.acceptance_changed":     "changed how files from teammates are accepted",
			"file.requested":               "asked to send files",
			"file.answered":                "answered a file request",
			"file.received":                "received a file",
			"file.canceled":                "canceled a file transfer",
			"file.completed":               "finished a file transfer",
			"bucket.configured":            "set up their own bucket",
			"bucket.removed":               "removed their own bucket",
		},
		"environment": {
			"vault.created":                       "created an environment vault",
			"vault.deleted":                       "deleted an environment vault",
			"vault.rekeyed":                       "re-keyed an environment vault",
			"vault.values_changed":                "changed the variables in the environment vault",
			"vault.password_changed":              "changed the password or recovery key of their environment vault",
			"vault.passkey_added":                 "added the vault passkey",
			"vault.passkey_renamed":               "renamed the vault passkey",
			"vault.passkey_removed":               "removed the vault passkey",
			"environment.changed":                 "changed environment variables",
			"environment.key_rotated":             "rotated the environment key",
			"environment.reset":                   "reset the environment",
			"environment.set_up":                  "set up the team's environment",
			"environment.access_granted":          "gave a member access to the team's environment",
			"environment.names_setting_changed":   "changed whether machines can list ENV names",
			"config.assigned":                     "assigned config to",
			"config.unassigned":                   "removed config from",
			"config.conflict_answered":            "chose how to resolve a config conflict on",
			"config.conflict_resolved":            "resolved a config conflict",
			"config.sync_allowed":                 "allowed config sync on",
			"config.sync_stopped":                 "stopped config sync on",
			"config.update_approved":              "approved a config update on",
			"config.repository_connected":         "connected the config repository",
			"config.repository_disconnected":      "disconnected the config repository",
			"config.warning_replaced":             "replaced a config warning on",
			"config.lease_acquired":               "took the config lock of",
			"config.lease_busy":                   "found the config lock taken on",
			"config.lease_renewed":                "renewed the config lock of",
			"config.lease_released":               "released the config lock of",
			"config.lease_lost":                   "lost the config lock of",
			"config.repository_created":           "created the config repository",
			"config.team_repository_connected":    "gave a config repository to",
			"config.team_repository_disconnected": "removed a config repository from",
		},
		"recipes": {
			"recipe.created":         "created the recipe",
			"recipe.updated":         "changed the recipe",
			"recipe.rotated":         "rotated the secret of the recipe",
			"recipe.revoked":         "revoked the recipe",
			"recipe.session_started": "started a recipe session",
		},
		"team": {
			"team.created":                      "created the team",
			"team.renamed":                      "renamed the team",
			"team.deleted":                      "deleted the team",
			"invitation.sent":                   "invited someone to the team",
			"invitation.cancelled":              "cancelled a team invitation",
			"invitation.resent":                 "resent a team invitation",
			"invitation.declined":               "declined an invitation to the team",
			"member.joined":                     "joined the team",
			"member.role_changed":               "changed a member's role",
			"member.removed":                    "removed someone from the team",
			"member.left":                       "left the team",
			"team.ownership_transferred":        "transferred ownership of the team",
			"team.access_granted":               "granted team access",
			"policy.updated":                    "changed the access policy of",
			"policy.restored":                   "restored an earlier access policy of",
			"policy.rewritten":                  "rewrote the access policy of",
			"member.joined_by_registration":     "joined the team with a new account",
			"member.joined_by_sso":              "joined the team through SSO",
			"directory.member_added":            "added a member from the company directory to",
			"directory.member_removed":          "removed a member through the company directory from",
			"directory.member_role_changed":     "changed a member's role through the company directory in",
			"directory.owner_kept":              "kept the owner the company directory removed in",
			"directory.member_invited":          "invited someone through the company directory to",
			"directory.invitation_role_changed": "changed an invitation's role through the company directory in",
			"directory.settings_changed":        "changed the company directory settings of",
			"directory.scim_on":                 "turned on people and groups from the company for",
			"directory.scim_off":                "turned off people and groups from the company for",
			"directory.google_on":               "turned on reading people and groups from Google for",
			"directory.google_key_changed":      "changed the Google key of",
			"directory.removals_confirmed":      "confirmed that Google removes many people from",
			"directory.token_created":           "created a SCIM token for",
			"directory.token_removed":           "removed a SCIM token of",
			"directory.group_role_changed":      "changed which role a directory group gets in",
			"sso.settings_changed":              "changed the SSO settings of",
			"sso.exemption_changed":             "changed who is exempt from SSO",
			"sso.bypassed":                      "used the team without SSO (owner or exempt member)",
			"sso.signed_in":                     "signed in through SSO to",
			"sso.signed_out":                    "ended an SSO sign-in to",
			"sso.domain_added":                  "started to prove a company domain for",
			"sso.domain_verified":               "proved a company domain for",
			"sso.domain_removed":                "removed a company domain of",
			"sso.provider_saved":                "saved a sign-in provider, not yet tested, for",
			"sso.provider_live":                 "tested and turned on the company sign-in of",
			"sso.provider_removed":              "removed the company sign-in of",
			"sso.account_connected":             "connected a company account in",
			"sso.setup_opened":                  "opened the SSO setup portal of",
			"sso.setup_link_created":            "made a setup link for",
			"sso.setup_link_cancelled":          "cancelled the setup link of",
			"sso.setup_link_opened":             "opened the setup link of",
			"sso.setup_link_finished":           "finished the company setup of",
			"audit_log.exported":                "exported the audit log",
			"flow_log.exported":                 "exported the network flow log",
			"audit_stream.configured":           "set up audit log streaming for",
			"audit_stream.removed":              "removed audit log streaming from",
			"audit_stream.failing":              "could not stream the audit log of",
			"team_bucket.configured":            "set up the team bucket of",
			"team_bucket.removed":               "removed the team bucket of",
			"team.banned":                       "banned the team",
			"team.unbanned":                     "lifted the ban of the team",
		},
		"billing": {
			"plan.changed":            "changed the plan",
			"plan.addons_changed":     "changed add-ons",
			"plan.topup_added":        "added extra traffic to",
			"plan.seats_changed":      "asked to change the number of seats of",
			"bandwidth.limit_reached": "reached the bandwidth limit on",
			"payment.recovered":       "finished a payment change for",
			"payment.not_applied":     "found a payment change that did not happen for",
			"payment.portal_replaced": "replaced a payment page for",
			"plan.granted":            "gave a plan to",
			"plan.grant_ended":        "ended the plan given to",
			"allowance.granted":       "gave an allowance to",
			"allowance.ended":         "ended an allowance of",
		},
		"support": {
			"support_reference.looked_up": "looked up a support reference",
			"diagnostics.allowed":         "allowed a diagnostics upload from",
			"diagnostics.uploaded":        "uploaded diagnostics from",
		},
		Operators: {
			"account.deleted":                  "deleted their account",
			"plan_settings.changed":            "changed the plan",
			"abuse_report.answered":            "answered an abuse report about",
			"oldest_version.changed":           "changed the oldest version that still works",
			"job.retried":                      "ran a job again",
			"signing_key.revoked":              "revoked the signing key",
			"node.went_silent":                 "stopped hearing from the server",
			"node.drained":                     "finished emptying the server",
			"emergency.keys_added":             "made new keys for this server",
			"emergency.keys_removed":           "removed the old keys of this server",
			"emergency.started":                "started an emergency run",
			"emergency.cancelled":              "cancelled an emergency run",
			"emergency.finished":               "finished an emergency run",
			"emergency.stage_started":          "started an emergency step",
			"emergency.stage_finished":         "finished an emergency step",
			"notice.sent":                      "sent a notice to",
			"maintenance.started":              "switched on",
			"maintenance.changed":              "changed the text or the expected end of",
			"maintenance.ended":                "switched off",
			"announcement.created":             "announced",
			"announcement.changed":             "changed the announcement",
			"announcement.retracted":           "took back the announcement",
			"ip.blocked":                       "blocked",
			"ip.unblocked":                     "unblocked",
			"hostname.blocked":                 "blocked the address",
			"hostname.unblocked":               "unblocked the address",
			"sign_in.rules_changed":            "changed the sign-in rules",
			"team.created_for":                 "made a team for someone",
			"sign_in.provider_added":           "added the sign-in provider",
			"sign_in.provider_changed":         "changed the sign-in provider",
			"sign_in.provider_removed":         "removed the sign-in provider",
			"github_app.connected":             "made the GitHub App",
			"github_app.removed":               "removed the GitHub App",
			"mail_server.changed":              "changed the mail server",
			"mail_server.removed":              "removed the mail server",
			"analytics.changed":                "changed the analytics project",
			"analytics.removed":                "removed the analytics project",
			"backup_plan.changed":              "changed when backups run",
			"file_storage.changed":             "changed where files are stored",
			"links.changed":                    "changed the links",
			"log_days.changed":                 "changed how long logs are kept",
			"sign_in.admin_link_created":       "made a sign-in link for an admin on the server",
			"user.invited":                     "invited to the server",
			"user.invitation_revoked":          "revoked an invitation to the server",
			"user.reset_link_created":          "made a link for a new password of",
			"user.address_confirmed":           "confirmed the email address of",
			"user.approved":                    "approved the account of",
			"user.declined":                    "declined and deleted the account of",
			"operator.invited":                 "added the operator",
			"operator.disabled":                "disabled the operator",
			"operator.enabled":                 "enabled the operator",
			"operator.authenticator_reset":     "reset the authenticator of",
			"operator.signed_out":              "signed out every session of",
			"operator.authenticator_added":     "set up an authenticator",
			"operator.authenticator_failed":    "could not set up an authenticator",
			"operator.signed_in":               "signed in to the admin panel",
			"operator.sign_in_failed":          "failed to sign in to the admin panel",
			"operator.recovery_code_used":      "signed in with a recovery code",
			"operator.recovery_codes_replaced": "made new recovery codes",
			"operator.recovery_codes_failed":   "could not make new recovery codes",
			"operator.authenticator_replaced":  "replaced their authenticator",
			"operator.renamed":                 "changed their own name",
			"operator.passkey_added":           "added the passkey",
			"operator.passkey_renamed":         "renamed the passkey",
			"operator.passkey_removed":         "removed the passkey",
			"operator.passkey_failed":          "could not add a passkey",
			"operator.password_changed":        "changed their admin password",
			"operator.password_failed":         "could not change their admin password",
			"private_domain.added":             "added the private access domain",
			"private_domain.removed":           "removed the private access domain",
			"private_domain.default_changed":   "changed the default private access domain to",
			"region.created":                   "added the region",
			"region.changed":                   "changed the region",
			"region.enabled":                   "turned on the region",
			"region.disabled":                  "turned off the region",
			"region.emptied":                   "emptied the region",
			"region.deleted":                   "removed the region",
			"node.address_checked":             "checked the public address of",
			"node.draining":                    "started emptying",
			"node.emptied":                     "moved everything off",
			"node.resumed":                     "used again",
			"node.removed":                     "removed the server",
			"test_fixture.dns_created":         "created a test DNS record",
			"test_fixture.dns_deleted":         "deleted a test DNS record",
			"test_fixture.team_created":        "created a test team",
			"test_fixture.team_removed":        "removed a test team",
			"customer_record.opened":           "opened the record of",
			"diagnostic_bundle.downloaded":     "downloaded the diagnostic bundle of",
			"mail.retried":                     "sent held mail again",
			"node.enrolled":                    "added the server",
			"update.started":                   "started the update to",
			"update.retried":                   "tried again the update to",
			"update.continued":                 "went on with the update to",
			"update.region_started":            "updated one region to",
			"update.settings_changed":          "changed when updates run",
			"main_server.line_created":         "made a command that adds a machine with",
			"main_server.joined":               "added the machine",
			"main_server.page_moved":           "moved a page to the machine",
			"main_server.removed":              "removed the machine",
			"problem.muted":                    "muted the problem",
			"problem.unmuted":                  "unmuted the problem",
		},
	} {
		for eventType, phrase := range kinds {
			if _, dup := catalog[eventType]; dup {
				panic("audit catalog names " + eventType + " twice")
			}
			catalog[eventType] = Kind{Area: area, Phrase: phrase}
		}
	}
}

// Describe returns the area and phrase of an event type; a type the catalog does not name is filed under "other"
// with its name as words.
func Describe(eventType string) Kind {
	if kind, ok := catalog[eventType]; ok {
		return kind
	}
	return Kind{Area: "other", Phrase: strings.NewReplacer(".", " ", "_", " ").Replace(eventType)}
}

// Known reports whether the catalog names the event type.
func Known(eventType string) bool {
	_, ok := catalog[eventType]
	return ok
}

// TypesUnder lists the event types action selects: the one of that name, or every one that starts with it and a dot.
func TypesUnder(action string) []string {
	var out []string
	for eventType := range catalog {
		if eventType == action || strings.HasPrefix(eventType, action+".") {
			out = append(out, eventType)
		}
	}
	slices.Sort(out)
	return out
}

// TypesSaying lists the event types whose name or phrase holds word, sorted: "access policy" finds what changed one.
func TypesSaying(word string) []string {
	var out []string
	word = strings.ToLower(strings.TrimSpace(word))
	for eventType, kind := range catalog {
		if len(word) >= 3 && (strings.Contains(eventType, word) || strings.Contains(strings.ToLower(kind.Phrase), word)) {
			out = append(out, eventType)
		}
	}
	slices.Sort(out)
	return out
}

// TypesIn lists the event types filed under area, sorted; for "other", every type the catalog names (the reader
// excludes them).
func TypesIn(area string) []string {
	if area == Automatic {
		return slices.Clone(background)
	}
	var out []string
	for eventType, kind := range catalog {
		if area == "other" || kind.Area == area {
			out = append(out, eventType)
		}
	}
	slices.Sort(out)
	return out
}
