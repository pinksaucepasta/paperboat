// Package clientreport is the error report pb and the phone app send to a server that is not Paperboat's own, and the
// fixed words such a report may use. The clients build it and that server checks it against the same lists: nothing
// in it is free text, so a report cannot carry a name, an address, a path of the person's or anything they typed.
package clientreport

import (
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

const (
	// Path is the server's intake, offered while serverfeature.ClientReports is among its features.
	Path = "/v1/error-reports"
	// MaxBytes bounds one report's JSON; the longest valid one is well below it.
	MaxBytes = 4096
	// maxRelease is what a release name may be long.
	maxRelease = 128
)

// The programs that send reports.
const (
	CLI    = "paperboat-cli"
	Daemon = "paperboat-daemon"
	App    = "paperboat-mobile"
)

// Report is one failure: where it happened and what kind it was. The error's text stays on the device.
type Report struct {
	SupportReference string   `json:"support_reference"`
	Component        string   `json:"component"`
	Release          string   `json:"release"`
	Operation        string   `json:"operation"`
	Stage            string   `json:"stage"`
	Code             string   `json:"code"`
	Cause            string   `json:"cause"`
	ErrorType        string   `json:"error_type"`
	ErrorChain       []string `json:"error_chain,omitempty"`
	Errno            int      `json:"errno,omitempty"`
	HTTPStatus       int      `json:"http_status,omitempty"`
	SourceFile       string   `json:"source_file,omitempty"`
	SourceFunction   string   `json:"source_function,omitempty"`
	SourceLine       int      `json:"source_line,omitempty"`
}

// Valid is whether every field holds only what the clients' own reports can hold.
func (r Report) Valid() bool {
	return ValidComponent(r.Component) && Operation(r.Operation) == r.Operation && Stage(r.Stage) == r.Stage && Code(r.Code) == r.Code &&
		ValidCause(r.Cause) && r.validFields()
}

func (r Report) validFields() bool {
	return reporting.ValidReference(r.SupportReference) && ValidRelease(r.Release) &&
		reporting.ValidErrorType(r.ErrorType) && len(r.ErrorChain) <= reporting.MaxErrorChain &&
		!slices.ContainsFunc(r.ErrorChain, func(name string) bool { return !reporting.ValidErrorType(name) }) &&
		r.Errno >= 0 && r.Errno <= 65535 && (r.HTTPStatus == 0 || r.HTTPStatus >= 400 && r.HTTPStatus <= 599) &&
		(r.SourceFile == "" || reporting.ValidSourceFile(r.SourceFile)) && len(r.SourceFunction) <= 64 &&
		reporting.SafeSourceFunction(r.SourceFunction) == r.SourceFunction && r.SourceLine >= 0 && r.SourceLine <= 1_000_000
}

// ValidComponent is whether value is pb or the app. A node's programs are not among them: their reports come in elsewhere (NodePath).
func ValidComponent(value string) bool { return value == CLI || value == Daemon || value == App }

// ValidRelease is whether value can be a build's release name.
func ValidRelease(value string) bool {
	return value != "" && len(value) <= maxRelease && !strings.ContainsFunc(value, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._+-:", c))
	})
}

// Component is the program value names: pb's own processes are the CLI.
func Component(value string) string {
	if value == "paperboatd" || value == Daemon {
		return Daemon
	}
	if value == App {
		return App
	}
	return CLI
}

// Operation is value when it is a known operation; another command is "command".
func Operation(value string) string {
	if operations[value] {
		return value
	}
	if strings.HasPrefix(value, "__runtime-") || value == "__host" || value == "__sessions" || value == "__userdir" {
		return "daemon"
	}
	return "command"
}

// Stage is value when it is a known stage, else "unknown".
func Stage(value string) string {
	if stages[value] {
		return value
	}
	return "unknown"
}

// Code is value when it is a known failure code, else "internal_failure".
func Code(value string) string {
	if codes[value] || lifecycleCodes[value] || value == "lifecycle_state" {
		return value
	}
	return "internal_failure"
}

// LifecycleCode is value when it is a known state of a service, else "lifecycle_state".
func LifecycleCode(value string) string {
	if lifecycleCodes[value] {
		return value
	}
	return "lifecycle_state"
}

// ValidCause is whether value is a known cause.
func ValidCause(value string) bool { return causes[value] }

func set(words string) map[string]bool {
	out := map[string]bool{}
	for _, word := range strings.Fields(words) {
		out[word] = true
	}
	return out
}

var operations = set(`bandwidth relay_latency peer_stream peer_probe machine_pairing tunnel_observation private_authorization
tunnel_attachment runtime_observation authorization_keys browser_authorization revocation_refresh peer_network
recording accessor_discovery helper_enrollment config_sync identity_renewal machine_control peer_identity
environment_enrollment tunnel_enrollment connector_admission tunnel_bootstrap inspector_authorization
component_start component_shutdown component_rollback route_transition exec sftp rsync environments team desktop
ping relay auth inbox session sessions machine pair setup uninstall install send share transfer wait bugreport
resolve tag approve service edge route origin dns certificate access login logout project workspace connect
terminal ssh scp serve tunnel env vault config sync update doctor status version help daemon control_request
runtime_lifecycle diagnostic whois mcp command`)

var stages = set(`uninstall_prepare uninstall_lock uninstall_recover uninstall_sessions uninstall_activator uninstall_services
uninstall_power uninstall_journal uninstall_files uninstall_lock_close native_uninstall account_sweep machine_guard
machine_guard_stop machine_guard_files machine_guard_addresses machine_guard_proxy machine_guard_trust
machine_guard_firewall machine_guard_account shared_payload_parents final_inventory reset_cli control_request
local_gateway grant_issue peer_authority peer_connect stream_open target_connect reconciliation lifecycle
component_start component_shutdown component_rollback command process diagnostic_storage delivery listener_bind
listener_accept update_check update_download update_install relay_targets relay_probe relay_report pin_cleanup
gateway_certificate gateway_handshake gateway_route gateway_upstream gateway_reset gateway_serve service_discovery
logging inbox_list inbox_size inbox_delete inbox_hold inbox_read inbox_send tunnel_create config_plan
ssh_exit recording_start recording_stop recording_archive recording_report mcp_tool terminal_resize`)

var codes = set(`local_access_guard_connect_failed local_access_native_listener_failed local_access_browser_http_listener_failed
local_access_browser_https_listener_failed local_access_browser_aliases_failed
local_access_browser_certificate_failed local_access_browser_proxy_failed local_access_machine_names_failed
local_access_guard_status_failed local_access_browser_gateway_failed local_access_machine_snapshot_failed
local_access_route_cleanup_failed local_access_reconcile_failed local_access_credentials_failed
local_access_browser_services_failed purge_uninstall_prepare_failed purge_uninstall_lock_failed
purge_uninstall_recover_failed purge_uninstall_sessions_failed purge_uninstall_activator_failed
purge_uninstall_services_failed purge_uninstall_power_failed purge_uninstall_journal_failed
purge_uninstall_files_failed purge_uninstall_lock_close_failed purge_native_uninstall_failed
purge_account_sweep_failed purge_machine_guard_failed purge_machine_guard_stop_failed
purge_machine_guard_files_failed purge_machine_guard_addresses_failed purge_machine_guard_proxy_failed
purge_machine_guard_trust_failed purge_machine_guard_firewall_failed purge_machine_guard_account_failed
purge_shared_payload_parents_failed purge_final_inventory_failed purge_reset_cli_failed control_request_failed
relay_latency_failed private_access_dial_failed private_access_handshake_failed private_access_half_close_failed
private_access_copy_failed private_access_reset private_access_peer_other_user private_access_peer_lookup_failed
private_access_peer_not_found private_access_peer_ambiguous private_access_peer_inconsistent
private_access_peer_unsupported private_access_peer_no_daemon local_gateway_failed native_private_failed
local_access_failed service_failed transport_failed process_panic unexpected_cli_failure unexpected_failure
command_failed exec_operation_failed exec_persistence_failed terminal_session_failed environment_sync_failed
diagnostic_storage_unavailable file_transfer_failed managed_ssh_failed peer_authority_failed
recording_policy_failed availability_apply_failed config_sync_failed updater_invalid_request
updater_custom_installation updater_approval_required updater_candidate_changed updater_active_terminal_sessions
updater_activation_unavailable updater_recovery_required updater_release_not_found updater_update_failed
updater_check_failed gateway_certificate_failed gateway_handshake_refused gateway_route_skipped
gateway_upstream_failed gateway_connection_reset gateway_handler_panic gateway_accept_failed error_log
internal_failure`)

var lifecycleCodes = set(`ready stopped recovered approval_pending identity_renewed start_failed start_canceled start_deadline
shutdown_failed shutdown_canceled shutdown_deadline rollback_failed rollback_canceled rollback_deadline route_state
route_stale`)

var causes = set(`invalid_request internal context_canceled deadline_exceeded not_found permission_denied conflict rate_limited
service_unavailable upstream_failure system_error connection_refused connection_reset broken_pipe
network_unreachable address_in_use invalid_argument resource_exhausted network_timeout dns_failure
connection_closed end_of_stream truncated_stream`)
