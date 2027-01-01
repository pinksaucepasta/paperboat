package supportreport

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"regexp"

	"net"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/shared/reporting"

	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
)

var ErrPanic = faultPanicError{}

type faultPanicError struct{}

func (faultPanicError) Error() string { return "panic recovered" }

// Fault is the bounded, content-free projection shared by server logs, local
// support records, and Sentry. It deliberately has no error-message field.
type Fault struct {
	Component        string   `json:"component"`
	Operation        string   `json:"operation"`
	Stage            string   `json:"stage"`
	Code             string   `json:"code"`
	Cause            string   `json:"cause"`
	ErrorType        string   `json:"error_type"`
	ErrorMessage     string   `json:"error_message,omitempty"`
	SourceFile       string   `json:"source_file,omitempty"`
	SourceFunction   string   `json:"source_function,omitempty"`
	SourceLine       int      `json:"source_line,omitempty"`
	SupportReference string   `json:"support_reference,omitempty"`
	CorrelationID    string   `json:"correlation_id,omitempty"`
	ErrorChain       []string `json:"error_chain,omitempty"`
	Errno            int      `json:"errno,omitempty"`
	// PGConstraint and PGTable name the schema object a PostgreSQL error hit (a unique violation's index). They are
	// identifiers, not data, so one failure says which insert raced; anything not identifier-shaped is dropped.
	PGConstraint string `json:"pg_constraint,omitempty"`
	PGTable      string `json:"pg_table,omitempty"`
	HTTPStatus   int    `json:"http_status,omitempty"`
	Outcome      string `json:"outcome"`
	Severity     string `json:"severity"`
	// Dispatch says where a failed tunnel dispatch spent its time (see dispatchTagKeys).
	Dispatch map[string]string `json:"dispatch,omitempty"`
	// captured is set when the failure was queued as an exception event, so its log record must not make another.
	captured bool
	// sent is set once the worker handed that event to the SDK: a streak's recovery is sent only after it.
	sent *atomic.Bool
}

// LogContext is the context to log the fault with: for a fault already reported as an exception it keeps the log
// bridge (shared/logging) from reporting the record again.
func (f Fault) LogContext(ctx context.Context) context.Context {
	if f.captured {
		return reporting.MarkReported(ctx)
	}
	return ctx
}

// LogAttrs returns only the fixed, bounded diagnostic projection. Callers may
// attach these attributes to their owned logger without formatting the error.
func (f Fault) LogAttrs() []any {
	attrs := []any{
		"component", f.Component,
		"operation", f.Operation,
		"stage", f.Stage,
		"code", f.Code,
		"cause", f.Cause,
		"error_type", f.ErrorType,
		"error_message", f.ErrorMessage,
		"source_file", f.SourceFile,
		"source_function", f.SourceFunction,
		"source_line", f.SourceLine,
		"error_chain", append([]string(nil), f.ErrorChain...),
		"errno", f.Errno,
	}
	if f.PGConstraint != "" || f.PGTable != "" {
		attrs = append(attrs, "pg_constraint", f.PGConstraint, "pg_table", f.PGTable)
	}
	if f.HTTPStatus >= 400 && f.HTTPStatus <= 599 {
		attrs = append(attrs, "http_status", f.HTTPStatus)
	}
	attrs = append(attrs, "support_reference", f.SupportReference)
	// A correlation equal to the reference (the server minted both) is not repeated on the line.
	if f.CorrelationID == "" || f.CorrelationID != f.SupportReference {
		attrs = append(attrs, "correlation_id", f.CorrelationID)
	}
	attrs = append(attrs,
		"outcome", f.Outcome,
		"severity", f.Severity,
	)
	return attrs
}

// annotatedStatus is the HTTP status a producer attached to err: the response
// wrapper's own, or a bounded provider/API error's DiagnosticStatus.
func annotatedStatus(err error) (status int, response bool) {
	if wrapper, ok := err.(interface{ ResponseStatus() int }); ok {
		return wrapper.ResponseStatus(), true
	}
	if coded, ok := err.(interface{ DiagnosticStatus() int }); ok {
		return coded.DiagnosticStatus(), false
	}
	return 0, false
}

type responseStatusError struct {
	status            int
	cause             error
	expectedRetryable bool
}

func (e responseStatusError) Error() string           { return "HTTP response failed" }
func (e responseStatusError) Unwrap() error           { return e.cause }
func (e responseStatusError) ResponseStatus() int     { return e.status }
func (e responseStatusError) ExpectedRetryable() bool { return e.expectedRetryable }

// WithDiagnosticStatus associates an already selected API response status with
// its original failure. The wrapper's Error method is fixed and never formats
// the wrapped error.
func WithDiagnosticStatus(status int, cause error) error {
	return responseStatusError{status: status, cause: cause}
}

// WithExpectedRetryableStatus marks a specific producer-owned response as an
// expected retryable condition. It keeps the cause traversable while allowing
// the reporter to retain local evidence without sending an exception event.
// Callers should use this only for finite typed/domain conditions that are
// deliberately returned as retryable responses; status alone is insufficient.
func WithExpectedRetryableStatus(status int, cause error) error {
	return responseStatusError{status: status, cause: cause, expectedRetryable: true}
}

type identityContextKey struct{}
type faultIdentity struct{ owner, request, reference string }

// WithFailureIdentity supplies already-authenticated owner and request IDs for
// local storage. Neither value becomes a Sentry tag or metric dimension.
func WithFailureIdentity(ctx context.Context, owner, request string, reference ...string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	ref := ""
	if len(reference) > 0 && ValidReference(reference[0]) {
		ref = reference[0]
	}
	return context.WithValue(ctx, identityContextKey{}, faultIdentity{owner: owner, request: request, reference: ref})
}

// ProjectFault maps a wrapped Go error and producer-owned dimensions to a
// small fixed vocabulary. Unknown stages/codes collapse to safe values;
// arbitrary error fields are never inspected, and the error's text appears only
// as reporting.ErrorMessage reduces it.
func ProjectFault(ctx context.Context, component, operation, stage, code string, err error) Fault {
	if ctx == nil {
		ctx = context.Background()
	}
	if component != "paperboat-server" {
		component = "paperboat-server"
	}
	if !validOperation(operation) {
		operation = "http_other"
	}
	if !knownStage(stage) {
		stage = "other"
	}
	if !knownFaultCode(code) {
		code = "internal_error"
	}

	var dispatch map[string]string
	p := reporting.Project(err, reporting.Options{Classify: []reporting.NodeClassifier{serverCause}, Visit: func(node error) {
		if tagged, ok := node.(interface{ DispatchTags() map[string]string }); ok && dispatch == nil {
			dispatch = safeDispatchTags(tagged.DispatchTags())
		}
	}})
	cause, errno, errorType, chain := p.Cause, p.Errno, p.ErrorType, p.ErrorChain
	responseStatus := 0
	for current, depth := err, 0; current != nil && depth < reporting.MaxErrorChain; current, depth = errors.Unwrap(current), depth+1 {
		if status, response := annotatedStatus(current); response {
			responseStatus = status
			break
		}
	}
	status := p.HTTPStatus
	if responseStatus >= 400 && responseStatus <= 599 {
		status = responseStatus
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		cause, errno = "deadline_exceeded", 0
	} else if cause == "internal" && p.HTTPStatus == 0 && status != 0 {
		cause = reporting.StatusCause(status)
	}
	if err == nil {
		cause, errorType = "none", "none"
	}
	outcome, severity := "failed", "error"
	if cause == "context_canceled" {
		outcome, severity = "canceled", "info"
	} else if err == nil {
		outcome, severity = "state_change", "info"
		if code == "worker_recovered" {
			outcome = "success"
		}
	} else if status >= 400 && status < 500 && soleExpectedResponseFailure(err, false) {
		outcome, severity = "rejected", "warning"
	} else if status >= 500 && soleExpectedResponseFailure(err, true) {
		outcome, severity = "rejected", "warning"
	}

	var reference string
	if sc, ok := ctx.Value(signalContextKey{}).(signalContext); ok && sc.service != nil && ValidReference(sc.reference) {
		reference = sc.reference
	} else if identity, ok := ctx.Value(identityContextKey{}).(faultIdentity); ok && ValidReference(identity.reference) {
		reference = identity.reference
	}
	correlation := serverdiagnostics.NormalizeRequestID(serverdiagnostics.CorrelationID(ctx))
	sourceFile, sourceFunction, sourceLine := sourceCaller(1)
	pgConstraint, pgTable := postgresObject(err)
	return Fault{
		PGConstraint: pgConstraint, PGTable: pgTable,
		Component: component, Operation: operation, Stage: stage, Code: code,
		Cause: cause, ErrorType: errorType, ErrorMessage: reporting.ErrorMessage(err), SourceFile: sourceFile, SourceFunction: sourceFunction, SourceLine: sourceLine, SupportReference: reference,
		CorrelationID: correlation, ErrorChain: chain, Errno: errno,
		HTTPStatus: boundedHTTPStatus(status),
		Outcome:    outcome, Severity: severity, Dispatch: dispatch,
	}
}

// dispatchTagKeys is the closed set of dispatch tags an event may carry.
var dispatchTagKeys = []string{
	"dispatch_machine_id", "dispatch_edge_node_id", "dispatch_edge_ip", "dispatch_attempts", "dispatch_edge_lookups",
	"dispatch_conn_reused", "dispatch_conn_was_idle", "dispatch_conn_idle_ms", "dispatch_get_conn_ms", "dispatch_stage", "dispatch_error_class", "dispatch_budget_ms",
	"dispatch_route_resolve_ms", "dispatch_edge_lookup_ms", "dispatch_dns_ms", "dispatch_connect_ms",
	"dispatch_tls_ms", "dispatch_write_ms", "dispatch_first_byte_ms", "dispatch_total_ms", "dispatch_tries",
	// An unhealthy route's window (httpapi route health).
	routeTemplateTag, "route_total", "route_5xx", "route_slow", "route_p90_ms",
}

const routeTemplateTag = "route_template"

// routeTemplatePattern is a registered mux pattern: an optional method and a path with {wildcards}.
var routeTemplatePattern = regexp.MustCompile(`^(?:unmatched|(?:[A-Z]{3,7} )?/[A-Za-z0-9_./{}$-]{0,160})$`)

func safeDispatchTags(tags map[string]string) map[string]string {
	var out map[string]string
	for _, key := range dispatchTagKeys {
		pattern := tokenPattern
		if key == routeTemplateTag {
			pattern = routeTemplatePattern
		}
		if value := tags[key]; pattern.MatchString(value) {
			if out == nil {
				out = make(map[string]string, len(dispatchTagKeys))
			}
			out[key] = value
		}
	}
	return out
}

// Response annotations own one failure branch. They cannot suppress an
// independent joined failure or an incomplete/cyclic error tree.
func soleExpectedResponseFailure(err error, retryable bool) bool {
	if !retryable {
		cause := serverProjection(err).Cause
		if cause != "internal" && cause != "none" && cause != "context_canceled" {
			return false
		}
	}
	seen := make(map[error]struct{}, reporting.MaxErrorChain)
	annotated := false
	for depth := 0; err != nil && depth < reporting.MaxErrorChain; depth++ {
		if nilDiagnosticError(err) {
			return false
		}
		if reflect.ValueOf(err).Comparable() {
			if _, exists := seen[err]; exists {
				return false
			}
			seen[err] = struct{}{}
		}
		if retryable {
			if classified, ok := err.(interface{ ExpectedRetryable() bool }); ok && classified.ExpectedRetryable() {
				annotated = true
			}
		} else if status, _ := annotatedStatus(err); status != 0 {
			if status >= 500 {
				return false
			}
			annotated = annotated || status >= 400 && status < 500
		}
		if _, joined := err.(interface{ Unwrap() []error }); joined {
			return false
		}
		wrapped, ok := err.(interface{ Unwrap() error })
		if !ok {
			return annotated
		}
		err = wrapped.Unwrap()
		if err == nil {
			return annotated
		}
	}
	return false
}

func sourceCaller(skip int) (string, string, int) {
	pc, file, line, ok := runtime.Caller(skip + 1)
	if !ok || line < 1 || line > 1_000_000 {
		return "", "", 0
	}
	name := ""
	if function := runtime.FuncForPC(pc); function != nil {
		name = function.Name()
	}
	return reporting.SafeSourceFile(file), reporting.SafeSourceFunction(name), line
}

func boundedHTTPStatus(status int) int {
	if status < 400 || status > 599 {
		return 0
	}
	return status
}

func postgresCause(state string) string {
	switch state {
	case "23505":
		return "postgres_unique_violation"
	case "23503":
		return "postgres_foreign_key"
	case "23514":
		return "postgres_check_violation"
	case "40001":
		return "postgres_serialization"
	case "40P01":
		return "postgres_deadlock"
	case "55P03":
		return "postgres_lock_unavailable"
	case "57014":
		return "postgres_query_canceled"
	case "08000", "08003", "08006", "08001", "08004", "08007", "08P01":
		return "postgres_connection"
	case "28P01", "28000":
		return "postgres_authentication"
	case "":
		return ""
	default:
		return "postgres_error"
	}
}

func nilDiagnosticError(err error) bool {
	if err == nil {
		return true
	}
	value := reflect.ValueOf(err)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	}
	return false
}

func knownStage(value string) bool {
	return strings.Contains(" "+knownFaultStages+" ", " "+value+" ")
}

const knownFaultStages = `google_directory_read approval access_session_retention edge_set_reconcile peer_endpoint_publication http_handler http_response panic panic_recovery worker_exit worker_iteration worker_recovery service_shutdown service_startup cleanup report_cleanup revocations distribution_cleanup reconciliation readiness route_assignment stale_node edge_dns pending_revocation terminal_session_operation terminal_session_cleanup stale_machine_offline warning_reconciliation config_revocation tunnel_expiry connector_rotation connector_drain domain_dns team_retention team_entitlements team_billing team_inbox certificate_cleanup platform_certificate_cleanup diagnostic_upload_cleanup support_cleanup provider_call service_error plans_load tunnel_limits catalogue_ensure team_retention_cleanup team_entitlement_expiry team_billing_reconcile edge_dns_publication diagnostic_upload_cleanup platform_certificate_revocations platform_certificate_cleanup platform_certificate_reconciliation certificate_redistribution certificate_revocations certificate_distribution_cleanup certificate_reconciliation stale_edge_node edge_route_assignment authorize handler retry service http_unreported tunnel_lease tunnel_dns tunnel_outbox`

const knownFaultCodes = `approval_pending registrations_full not_waiting invitation_closed logout_token_invalid passkey_refused passkey_unknown setup_link_ended setup_link_soon setup_not_done setup_link_owner_only setup_link_other_team passkey_known passkey_limit port_blocked_by_owner port_blocked_by_team vault_passkeys_changed scim_token_limit scim_off google_directory_read_failed directory_google_on directory_scim_on google_key_invalid google_refused admin_group_owner_only sso_needs_plan sso_needs_saml_addon company_domain_invalid company_domain_taken company_domain_record_missing company_domain_lookup_failed company_domain_missing company_saml_active company_oidc_active company_still_required company_one_review company_sign_in_off company_provider_invalid company_provider_unreachable company_provider_refused company_sign_in_expired company_no_access company_access_off company_work_only company_no_email company_not_company_address company_domain_lapsed company_account_first confirm_email_first agent_approval_required company_connected_elsewhere company_other_user team_approval_required person_required tunnel_people_forbidden repository_name_taken storage_key_needed storage_files_left storage_check_failed file_storage_changed backups_deleted analytics_key_needed analytics_read_failed log_days_deletes setting_unavailable provider_id_taken mail_password_needed mail_test_failed mail_server_unavailable other_network receiver_key_missing hold_not_allowed holder_unavailable carrier_attachment_loop error_log secret_required sso_organization_conflict edge_error_page database_busy service_busy access_session_retention_failed edge_set_reconcile_failed peer_endpoints_failed usage_unavailable access_invalid access_uncertain activation_limit ambiguous_team_access assignment_clear_failed auth_callback_failed auth_session_touch_failed authentication_required authorization_unavailable availability_unavailable availability_version_conflict billing_notice_failed billing_operation_failed billing_pending billing_reconciliation_required billing_unavailable capabilities_unavailable checkout_expired client_update_policy_unavailable configuration_unavailable conflict_resolution_invalid connector_activation_unavailable connector_unavailable credential_invalid credential_unavailable csrf_failed diagnostic_upload_expired diagnostic_upload_mismatch diagnostic_upload_not_found diagnostic_upload_unavailable diagnostics_unavailable duplicate_machine_identity edge_identity_invalid edge_inventory_unavailable edge_policy_transition_required favorite_limit_reached favorite_resource_not_found file_transfer_unavailable forbidden generation_conflict github_connection_unavailable github_identity_conflict github_oauth_failed github_required github_scope_denied helper_machine_unavailable idempotency_conflict idempotency_key_conflict idempotency_key_required infrastructure_conflict infrastructure_unavailable inspector_capacity_reached inspector_not_authorized inspector_unavailable installation_failure_not_recorded insufficient_scope interactive_confirmation_required internal_error invalid_browser_key invalid_credentials invalid_favorite invalid_inspector_request invalid_device_type invalid_display_name invalid_machine_name invalid_machine_setup invalid_operation_id invalid_policy invalid_request invalid_return_to invalid_signature invalid_support_lookup invalid_support_reference invalid_terminal_access_policy invalid_terminal_code_access invalid_terminal_session_name invalid_user_machine_pairing invalid_usage_query invalid_usage_report invalid_workspace invitation_unavailable already_member lazy_registration_denied lease_busy lease_invalid lease_lost machine_capability_unavailable machine_control_bootstrap_invalid machine_control_credential_invalid machine_control_proof_invalid machine_identity_conflict machine_identity_invalid machine_identity_required machine_installation_failed machine_installation_invalid machine_installation_unavailable machine_name_conflict machine_not_found machine_not_ready machine_offline machine_plan_inactive machine_provisioning_unavailable machine_publication_active machine_limit_reached browser_terminal_limit_reached machine_rename_failed machine_device_type_failed device_session_required account_events_limit machine_seat_unavailable machine_services_conflict machine_services_denied machine_services_unavailable machine_setup_failed maintenance_approval_not_actionable maintenance_approval_not_found maintenance_approval_unavailable managed_ssh_key_capacity native_access_widening_denied native_private_unavailable not_found not_found_or_forbidden oauth_state_failed operation_conflict operation_not_recoverable operation_retry_window_active operator_audit_unavailable operator_conflict operator_evidence_unavailable operator_not_found operator_result_unavailable operator_unavailable origin_failed payment_required peer_network_conflict peer_network_denied peer_network_unavailable policy_changed policy_limit policy_unavailable product_unavailable provider_outcome_unknown provider_unavailable recovery_unavailable release_unavailable repository_candidates_unavailable repository_read_access_unavailable repository_unreachable config_not_assigned rotation_required runtime_invalid sentry_not_configured sentry_rate_limited setup_complete status_invalid status_revision_stale subscription_exists support_unavailable synthetic_failure team_changed team_id_reserved team_inbox_conflict team_inbox_declined team_inbox_expired team_inbox_forbidden team_inbox_limit team_inbox_pending team_inbox_recipient_offline team_inbox_request_not_found team_inbox_revoked team_inbox_unavailable team_limit team_subscription_active temporarily_unavailable terminal_access_policy_changed terminal_access_required terminal_code_access_changed terminal_code_rate_limited terminal_code_unavailable terminal_guest_capacity terminal_host_unavailable terminal_join_denied terminal_join_unavailable pb_sign_in_required terminal_session_closed terminal_session_limit terminal_session_limit_reached terminal_session_name_conflict terminal_session_not_closed terminal_session_not_found terminal_session_reserved terminal_unavailable transfer_destination_default_failed transfer_destination_session_failed transfer_destination_unavailable app_delivery_limit app_not_found terminal_session_in_use app_offline apps_unavailable unauthenticated update_observation_unavailable user_machine_approval_pending user_machine_delete_failed user_machine_enrollment_not_cancellable user_machine_enrollment_not_found user_machine_enrollment_not_retryable user_machine_enrollment_start_failed user_machine_installation_unavailable user_machine_not_found user_machine_pairing_denied user_machine_pairing_expired user_machine_pairing_failed user_machine_update_status_not_found validation_failed version_conflict viewer_policy_conflict viewer_policy_needs_person viewer_policy_owner_changed viewer_policy_unavailable workspace_target_conflict workspace_unavailable carrier_unavailable connector_access_forbidden connector_control_invalid connector_control_unavailable connector_credential_proof_invalid connector_session_stale idempotency_required if_match_required invalid_content_type invalid_cursor invalid_etag invalid_idempotency_key operation_in_progress operation_not_cancellable operation_not_found publication_not_granted team_subscription_required tunnel_conflict tunnel_deleted tunnel_name_conflict tunnel_not_found attachment_conflict attachment_expired edge_admission_unavailable stale_binding unsafe_event_metadata worker_failed worker_panic connector_rotation_failed connector_drain_failed worker_recovered worker_iteration_failed worker_canceled http_server_failed service_failed support_cleanup_failed machine_revocation_failed terminal_operation_failed terminal_cleanup_failed terminal_orphan_reconcile_failed config_provider_revoke_failed config_secret_retention_failed machine_offline_reconcile_failed team_retention_failed team_entitlements_failed edge_dns_reconcile_failed diagnostic_cleanup_failed platform_certificate_revocation_failed platform_certificate_cleanup_failed platform_certificate_reconcile_failed certificate_redistribution_failed certificate_revocation_failed certificate_cleanup_failed certificate_generation_conflict stale_node_reconcile_failed edge_route_reconcile_failed panic control_unavailable connector_control_failed invalid_input malformed_frame frame_too_large protocol_incompatible capability_missing authentication_failed credential_expired identity_mismatch session_conflict session_closed lease_expired heartbeat_timeout snapshot_required generation_gap stale_generation content_hash_mismatch snapshot_rejected delta_rejected not_ready canceled stale_session unsupported_message drain_rejected drain_timeout credential_rotation_rejected credential_rotation_not_ready credential_rotation_failed sentry_delivery_failed api_token_invalid api_token_name_taken api_token_limit invalid_api_token_scope outside_token_scope api_token_required invalid_recipe invalid_recipe_reach unknown_vault unknown_repository confirmation_required vault_key_missing recipe_name_taken recipe_token_taken recipe_invalid recipe_expired recipe_replaced recipe_full outside_recipe_reach recipe_session_required vault_name_taken vault_in_use policy_changes_unconfirmed policy_version_conflict policy_edit_forbidden policy_explain_forbidden policy_read_forbidden certificate_distribution_authorization_failed certificate_distribution_store_failed certificate_distribution_open_failed certificate_distribution_encode_failed certificate_distribution_too_large certificate_distribution_issuance_unconfigured certificate_distribution_issuance_failed certificate_distribution_unconfigured recipe_machine_exists recipe_session_used abuse_report_unavailable abuse_reports_unavailable account_banned account_deletion_console_only account_not_found account_owns_team activity_export_team_only activity_unavailable addon_invalid addon_unavailable address_blocked address_change_pending address_not_available analytics_not_configured analytics_unavailable announcements_unavailable audit_stream_delivery_failed audit_stream_unavailable audit_unavailable breakglass_conflict breakglass_not_ready breakglass_unavailable browser_access_busy browser_public_needs_pro browser_session_required bucket_check_failed bucket_has_pending_files bucket_not_configured claim_code_expired claim_code_mismatch client_configuration_unavailable clock_skew config_compare_host_unavailable confirmation_mismatch credential_replayed directory_managed domain_conflict domain_forbidden domain_in_use domain_not_found domain_reserved domains_unavailable edge_pair_unassigned edge_pair_unavailable email_already_registered email_not_verified enrollment_token_expired enrollment_token_invalid enrollment_token_used events_unavailable file_too_large file_transfer_limit_exceeded file_transfer_release_unavailable flows_export_team_only flows_unavailable github_app_not_installed github_connection_in_use github_link_expired github_link_other_account github_link_unavailable github_link_used inbox_file_not_found inbox_unavailable invalid_activity_query invalid_audit_stream invalid_code invalid_domain invalid_flow_report invalid_flows_query invalid_inventory_query invalid_ip_rules invalid_layer_context invalid_preference invalid_quantity invalid_record_query invalid_subdomain invalid_team_bucket invalid_team_inbox_request invalid_terminal_session_cwd invalid_transfer_intent invitation_conflict invitation_domain_not_verified invitation_rate_limited invitations_unavailable ip_blocked ip_rules_unavailable last_serving_edge machine_edge_unavailable machine_events_forbidden machine_identity_mismatch machine_list_busy machine_not_active machine_operation_mismatch machine_owner_not_member machine_recipe_forbidden machine_team_owned machine_team_resources_active machine_unavailable machine_unreachable machine_update_required mail_not_failed mail_unavailable managed_ssh_unavailable mfa_invalid operator_locked operator_name password_rules mfa_state mfa_unavailable money_not_configured money_unavailable name_is_machine needs_login not_recipe_machine notices_unavailable operation_id_conflict operation_release_unavailable paid_plan_required pairing_owner_unavailable pairing_platform_unsupported peer_network_too_large plan_required port_probe_unavailable preferences_unavailable product_changed rate_limited reauthentication_required recipe_revoked record_capacity_exceeded record_not_found record_snapshot_required recording_already_shared recording_not_archived recording_not_found recording_not_shareable recordings_unavailable refund_policy_required region_in_use registration_action_unavailable revision_conflict route_unavailable runtime_readiness_unavailable runtime_unauthorized runtime_unavailable sdk_limit_reached seat_required seats_in_use send_mode_changed server_node_exists server_node_not_found server_node_state_conflict server_node_stopped server_node_unreachable server_nodes_unavailable service_not_announced sso_exempt_limit sso_not_ready sso_provider_rejected sso_provider_unavailable sso_review_required sso_unavailable status_nodes_unavailable subdomain_reserved subdomain_taken subscription_required team_bucket_unavailable team_entitlement_required team_plan_required team_private_access_off team_receipt_too_large team_reserved team_sso_required team_suspended terminal_sharing_not_applied terms_consent_required test_dns_not_configured test_fixtures_unauthorized test_fixtures_unavailable too_many_pending too_many_pending_tickets topup_amount_mismatch transfer_too_large unavailable update_check_unavailable update_not_running update_report_unavailable update_required user_machine_already_replaced user_machine_removed user_machine_replace_failed user_machine_replace_team_mismatch vault_team_too_large workspace_forbidden machine_access_denied_audit_failed renewal_refusal_storm access_denied authorization_pending certificate_expired certificate_pending config_compare_stale conflict_resolution_stale consent_remove_failed device_request_consumed device_request_expired device_request_not_found device_request_not_pending dns_unavailable domain_not_in_workspace domain_not_verified domain_quarantined enrollment_expired enrollment_used expired_token force_confirmation_required force_request_stale identity_conflict ingress_unverified installation_not_found installation_revoked installation_unauthorized invalid_certificate invalid_client invalid_email invalid_grant invalid_identity invalid_precondition invalid_scope invalid_search key_authorization_required machine_environment_unavailable method_not_allowed mode_forbids_publication precondition_failed public_listener_capacity region_exists region_not_found resource_conflict resource_deleted resource_not_found route_conflict selfhost_limit selfhost_topology_incompatible server_unreachable slow_down stale_revision status_nodes_unauthorized terminal_sessions_unavailable update_observation_conflict update_observation_invalid update_observation_stale update_running vault_conflict workspace_required machine_storage_full denied_by_rule invalid limit_reached name_taken no_mac not_in_subnet not_requested port_not_allowed publish_denied service_not_published target_refused target_taken confirm_abused_service policy_refuses_change account_unavailable agent_refused batch_unsupported invalid_token origin_refused request_too_large unknown_toolset mcp_tool_panic mcp_tool_audit_failed mcp_workos_revoke_failed mcp_workos_revoke_record_failed mcp_jwks_unavailable machine_is_an_app region_name_taken region_not_available raw_tunnels_limit_reached hostname_not_available access_key_limit access_key_name_taken access_key_needs_person access_keys_unavailable invalid_access_key_name domain_other_purpose invalid_domain_purpose private_domain_exists too_many_private_domains private_name_unavailable plans_load_failed tunnel_limits_failed catalogue_ensure_failed stripe_permission_missing plan_unpriced plan_below_free repository_not_allowed team_repository_limit team_repositories_unavailable github_not_connected repository_admin_required repository_not_private repository_unavailable github_unavailable repository_read_only invalid_api_token_permissions server_not_found server_exists already_shared installation_clock_wrong installation_report_stale installation_report_unavailable installation_signature_refused machine_runs_server needs_short_stop part_runs_elsewhere share_code_invalid update_not_ready join_unknown join_used join_expired join_region_removed join_not_allowed join_unreachable join_refused maintenance maintenance_unavailable github_account_not_found github_token_classic github_token_refused github_token_many_repositories github_token_other_repository github_token_writes github_app_expired github_app_exists github_app_in_settings_file github_app_not_found github_app_refused github_app_unavailable github_token_no_repositories no_bucket certificate_names_changed not_on_this_server tunnel_temporary tunnel_not_permanent tunnel_ended tunnel_owner_required public_port_taken tunnel_limit_reached tunnels_running tunnel_not_ready tunnel_domain_required tunnel_permanent address_not_allowed agent_request_closed agent_unknown conflict invalid_client_metadata last_admin link_invalid password_common password_sign_in_off second_factor_unavailable sign_in_unavailable team_creation_admins_only team_name_taken unsupported_grant_type tunnel_without_team wrong_credentials mail_off wrong_code sign_in_expired second_factor_on second_factor_off second_factor_required provider_refused email_belongs_to_account provider_email_unconfirmed account_exists provider_in_use last_sign_in_method name_required would_lock_you_out last_admin_sign_in connect_provider_first everyone_joins_team team_not_found provider_unreachable recording_share_sign_in recording_share_not_allowed recording_share_ended recording_share_busy recording_active sign_in_locked range_is_everyone link_expired registrations_off not_on_registration_list recording_deleted recording_forbidden recording_key_conflict recording_key_pending recording_key_unavailable recording_workspace_unknown check_queue_full config_sync_refused machine_team_limit tunnel_names_limit_reached seats_changed terminal_access_half_changed terminal_browser_policy_changed terminal_guest_code_expired terminal_participant_not_found terminal_person_in_wider_share terminal_role_set_by_policy`

func knownFaultCode(value string) bool {
	auxiliaryObservationCodes := " environment_observation_unavailable availability_observation_unavailable "
	return value == "support_storage_failed" || value == "selfhost_unavailable" || strings.Contains(auxiliaryObservationCodes, " "+value+" ") || strings.Contains(" "+knownFaultCodes+" ", " "+value+" ")
}

func validFaultOutcome(value string) bool {
	return value == "success" || value == "failed" || value == "rejected" || value == "canceled" || value == "state_change"
}

func validFaultSeverity(value string) bool {
	return value == "info" || value == "warning" || value == "error"
}

func safeErrorTypeValue(value string) string {
	if value == "none" {
		return value
	}
	if len(value) == 0 || len(value) > 128 {
		return ""
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') && !strings.ContainsRune("_./-", r) {
			return ""
		}
	}
	return value
}

func knownCause(value string) bool {
	return strings.Contains(" "+knownFaultCauses+" ", " "+value+" ")
}

const knownFaultCauses = `none process_panic server_closed internal context_canceled deadline_exceeded dns_not_found dns_timeout dns_temporary dns_failure tls_unknown_authority tls_hostname tls_verification network_timeout network_unreachable not_found permission_denied conflict rate_limited service_unavailable invalid_request upstream_failure connection_refused connection_reset connection_closed broken_pipe end_of_stream truncated_stream address_in_use invalid_argument resource_exhausted system_error postgres_unique_violation postgres_foreign_key postgres_check_violation postgres_serialization postgres_deadlock postgres_lock_unavailable postgres_query_canceled postgres_connection postgres_authentication postgres_error`

// serverProjection is the shared traversal with the server's own causes: PostgreSQL states, TLS and DNS detail.
func serverProjection(err error) reporting.Projection {
	return reporting.Project(err, reporting.Options{Classify: []reporting.NodeClassifier{serverCause}})
}

func serverCause(err error) (string, int, int) {
	switch value := err.(type) {
	case interface{ DiagnosticErrno() int }:
		if number := value.DiagnosticErrno(); number > 0 && number <= 65535 {
			return "system_error", number, 64
		}
	case *net.DNSError:
		switch {
		case value.IsNotFound:
			return "dns_not_found", 0, 50
		case value.IsTimeout:
			return "dns_timeout", 0, 50
		case value.IsTemporary:
			return "dns_temporary", 0, 50
		}
		return "dns_failure", 0, 50
	case *x509.UnknownAuthorityError:
		return "tls_unknown_authority", 0, 60
	case x509.HostnameError:
		return "tls_hostname", 0, 60
	case *tls.CertificateVerificationError:
		return "tls_verification", 0, 60
	}
	if stateError, ok := err.(interface{ SQLState() string }); ok {
		if cause := postgresCause(stateError.SQLState()); cause != "" {
			return cause, 0, 60
		}
	}
	return "", 0, 0
}

var postgresIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]{0,62}$`)

// postgresObject is the constraint and table a PostgreSQL error names, each kept only when it is a plain identifier.
func postgresObject(err error) (constraint, table string) {
	pgErr := findPgError(err, 0)
	if pgErr == nil {
		return "", ""
	}
	if postgresIdentifier.MatchString(pgErr.ConstraintName) {
		constraint = pgErr.ConstraintName
	}
	if postgresIdentifier.MatchString(pgErr.TableName) {
		table = pgErr.TableName
	}
	return constraint, table
}

// findPgError walks a bounded number of wrap levels: errors.As loops forever on a cyclic chain, which the
// projection must survive (TestProjectFaultBoundsCyclesAndUnknownDimensions).
func findPgError(err error, depth int) *pgconn.PgError {
	if err == nil || depth > 16 {
		return nil
	}
	// A typed nil wrapper (a nil *T in an error interface) must not be unwrapped.
	if value := reflect.ValueOf(err); value.Kind() == reflect.Pointer && value.IsNil() {
		return nil
	}
	if pgErr, ok := err.(*pgconn.PgError); ok {
		return pgErr
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		return findPgError(wrapped.Unwrap(), depth+1)
	case interface{ Unwrap() []error }:
		for i, next := range wrapped.Unwrap() {
			if i >= 8 {
				break
			}
			if found := findPgError(next, depth+1); found != nil {
				return found
			}
		}
	}
	return nil
}
