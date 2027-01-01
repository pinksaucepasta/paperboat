package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmentmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const cliJSONSchemaVersion = "1.0"

const teamSubscriptionRecovery = "Ask the owner or a billing admin to manage team billing, or retry with --workspace personal."

type cliJSONError struct {
	Code             string `json:"code"`
	Stage            string `json:"stage,omitempty"`
	Category         string `json:"category"`
	Message          string `json:"message"`
	Target           string `json:"target,omitempty"`
	Retryable        bool   `json:"retryable"`
	StateChanged     any    `json:"state_changed"`
	OutcomeUncertain bool   `json:"outcome_uncertain"`
	SupportReference string `json:"support_reference,omitempty"`
	Recovery         string `json:"recovery,omitempty"`
	// Cause is why pb install or a service child failed (failureCause), beside Message's public step and fix.
	Cause string `json:"cause,omitempty"`
	// FailedStep is the step that stopped a rolled-back update, as it appears in Message.
	FailedStep string `json:"failed_step,omitempty"`
	// Details are a plan-limit refusal's limit, plan, usage and Billing page (planLimitJSONDetails).
	Details map[string]any `json:"details,omitempty"`
}

type cliJSONEnvelope struct {
	SchemaVersion string        `json:"schema_version"`
	OK            bool          `json:"ok"`
	Data          any           `json:"data,omitempty"`
	Error         *cliJSONError `json:"error,omitempty"`
}

type unsupportedJSONOutputError struct{ command string }

type jsonFailureExitCodeError struct {
	code    int
	message string
}

func (e jsonFailureExitCodeError) Error() string { return e.message }
func (e jsonFailureExitCodeError) ExitCode() int { return e.code }

// boundedTailBuffer retains only the final bytes of native command output.
type boundedTailBuffer struct{ data []byte }

const boundedTailBufferSize = 4 << 10

func (b *boundedTailBuffer) Write(p []byte) (int, error) {
	b.data = append(b.data, p...)
	if extra := len(b.data) - boundedTailBufferSize; extra > 0 {
		b.data = append(b.data[:0], b.data[extra:]...)
	}
	return len(p), nil
}

func (b *boundedTailBuffer) String() string { return string(b.data) }

// runtimeFailureLine returns the last curated "pb: " line written by a native
// runtime command, or fallback when none was written.
func runtimeFailureLine(output, fallback string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if message, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), "pb: "); ok && message != "" {
			return message
		}
	}
	return fallback
}

func (e unsupportedJSONOutputError) Error() string {
	return "--json is not supported for " + e.command
}
func (e unsupportedJSONOutputError) Unwrap() error { return errUsage }

func writeCLIJSON(writer io.Writer, data any) error {
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(cliJSONEnvelope{SchemaVersion: cliJSONSchemaVersion, OK: true, Data: data})
}

func writeCLIJSONError(writer io.Writer, err error) error {
	return writeCLIJSONErrorWithReference(writer, err, "", "", nil)
}

func writeCLIJSONErrorWithReference(writer io.Writer, err error, reference, cause string, withMore func(message string) string) error {
	value := classifyCLIJSONError(err)
	if value.SupportReference == "" && supportref.Valid(reference) {
		value.SupportReference = reference
	}
	value.Cause = boundedCLIJSONMessage(cause)
	if withMore != nil {
		value.Message = withMore(value.Message)
	}
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(cliJSONEnvelope{SchemaVersion: cliJSONSchemaVersion, OK: false, Error: &value})
}

func classifyCLIJSONError(err error) cliJSONError {
	return classifyCLIJSONFailure(err, classifyCommandFailure(err))
}

func classifyCLIJSONFailure(err error, failure commandFailure) cliJSONError {
	result := cliJSONError{Code: "operation_failed", Category: "local_io", Message: boundedCLIJSONMessage(commandFailureMessage(err, failure)), StateChanged: "unknown", SupportReference: failure.supportReference}
	if _, ok := soleCommandOwner(err).(uninstallCleanupError); ok {
		fault := errorreport.ProjectFault(context.Background(), "paperboat-cli", "uninstall", "command", "command_failed", err)
		if strings.HasPrefix(fault.Code, "purge_") && fault.Stage != "unknown" {
			result.Code, result.Stage = fault.Code, fault.Stage
		}
	}
	if result.Message == "" {
		result.Message = "The operation failed."
	}
	// A privileged install step that failed names its step here: with --json nothing is printed above.
	boundedErrorWalk(err, func(cause error) bool {
		stepped, ok := cause.(interface{ FailedStep() string })
		if ok && stepped.FailedStep() != "" {
			result.FailedStep = stepped.FailedStep()
		}
		return result.FailedStep != ""
	})
	if boundedErrorWalk(err, func(cause error) bool { return cause == tunnellease.ErrOwnerSessionLeaseLimit }) {
		result.Code, result.Category, result.StateChanged = "tunnel_session_limit_reached", "conflict", false
		result.Recovery = "Stop a temporary tunnel you no longer need with pb tunnel delete, then retry."
	}
	owner := soleCommandOwner(err)
	switch typed := owner.(type) {
	case commandPreparationFailure:
		// A computer that was never added is signed out: its step is pb login.
		if typed.step == prepareMachineNotAdded {
			result.Code, result.Category, result.StateChanged = "authentication_required", "authentication", false
		}
		if typed.step == prepareSignedInNotAdded {
			result.Code, result.Category, result.StateChanged = "computer_not_added", "conflict", false
		}
		if typed.step == prepareServiceStopped {
			result.Code, result.Category, result.StateChanged, result.Retryable = "service_not_running", "unavailable_retryable", false, true
		}
		if typed.step == prepareInstallRunning {
			result.Code, result.Category, result.StateChanged, result.Retryable = "install_running", "unavailable_retryable", false, true
		}
	case *envCommandFailure:
		if failure.kind != commandOperational && failure.kind != commandRejected {
			break
		}
		result.Code = "env_operation_failed"
		result.Category, result.Retryable = "unavailable_retryable", true
		result.Recovery = typed.message
		if failure.kind == commandRejected {
			result.Category, result.Retryable = "conflict", false
		}
		if environmentFailureHasMarker(typed.cause, func(cause error) bool { _, ok := cause.(*environmentmanager.ScopePublicationPending); return ok }) {
			result.Code = "env_source_publication_pending"
			result.OutcomeUncertain = true
		}
		sourceConflict := onlyEnvironmentFailureUnderMarker(typed.cause, func(cause error) bool { _, ok := cause.(*environmentmanager.ScopeRefreshConflict); return ok })
		if sourceConflict {
			result.Code = "env_source_conflict"
			result.Category = "conflict"
			result.StateChanged = false
			result.OutcomeUncertain = false
		}
		if typed.cause == environmentmanager.ErrVaultNotSetUp {
			result.Code, result.Category, result.StateChanged = "env_not_set_up", "conflict", false
			result.Recovery = "Run `pb env unlock` if this account already uses ENV, or `pb env init` to set it up."
		}
		if onlyEnvironmentFailureLeaves(typed.cause, func(leaf error) bool {
			return leaf == environmente2ee.ErrVaultUnlock || leaf == environmentmanager.ErrVaultLocked || leaf == environmentmanager.ErrVaultPending || leaf == environmentmanager.ErrVaultChanged || leaf == environmentmanager.ErrVaultTeamGrantRequired || leaf == environmentmanager.ErrVaultNotTeamMember || leaf == environmentmanager.ErrVaultMemberMayNotRead || leaf == environmentmanager.ErrVariableNotConfigured
		}) {
			result.StateChanged = false
		}
		if rejected, ok := failure.owner.(*api.APIError); ok && !sourceConflict && !failure.apiCauseInvalid && !environmentFailureContainsJoin(typed.cause) {
			switch rejected.Code {
			case "team_entitlement_required":
				result.Code, result.Category, result.Retryable = rejected.Code, "authorization_or_entitlement", false
			case "version_conflict", "precondition_failed", "vault_conflict", "operation_conflict", "record_capacity_exceeded":
				result.Code, result.Category = rejected.Code, "conflict"
				if rejected.Code == "record_capacity_exceeded" {
					result.StateChanged = false // the server committed nothing
				}
			case "rotation_required", "key_authorization_required":
				result.Code = rejected.Code
			}
		}
	case *envHostRefreshFailure:
		result.Code, result.Category, result.StateChanged = "env_recipient_refresh_pending", "unavailable_retryable", "unknown"
		result.Retryable = true
		result.Recovery = typed.recovery()
		changed := typed.sourceChanged || typed.operationCompleted || typed.completed > 0
		result.OutcomeUncertain = typed.publicationPending || failure.kind == commandUnexpected || !changed
		if changed {
			result.StateChanged = true
		}
	case *api.APIError:
		if failure.owner != typed || failure.apiCauseInvalid {
			break
		}
		result.Code = typed.PublicCode()
		if refusal, _, ok := typed.Refusal(); ok && refusal != "" && result.Code == "api_error" {
			result.Code = refusal // the server's own code for a 4xx
		}
		if supportref.Valid(typed.SupportReference) {
			result.SupportReference = typed.SupportReference
		}
		switch typed.Status {
		case 401:
			result.Category = "authentication"
		case 403:
			result.Category = "authorization_or_entitlement"
		case 409, 412:
			result.Category = "conflict"
		case 408, 429, 500, 502, 503, 504:
			result.Category, result.Retryable = "unavailable_retryable", true
		default:
			// The server refused this request as invalid (400, 404, 422...): not a local disk or daemon failure.
			if typed.Status >= 400 && typed.Status < 500 {
				result.Category = "usage"
			}
		}
		// A plan limit's refusal is worded whole (no cut at 240) and carries its limit and plan, as pb prints it.
		if details := planLimitJSONDetails(typed); details != nil {
			result.StateChanged, result.Details = false, details
		}
		if typed.Code == "machine_offline" || typed.Code == "machine_capability_unavailable" || typed.Code == "team_suspended" || strings.HasPrefix(typed.Code, "config_compare_") {
			// The target was refused before anything was sent or started.
			result.StateChanged = false
		}
		if typed.Code == api.TeamSSORequiredCode || typed.Code == api.ConfirmEmailFirstCode {
			result.StateChanged, result.Recovery = false, typed.Error()
		}
		if typed.Status == 403 && typed.Code == "team_subscription_required" {
			result.StateChanged = false
			result.Recovery = teamSubscriptionRecovery
		}
		if typed.Status == 426 && typed.Code == "update_required" {
			result.Category, result.StateChanged = "conflict", false
			result.Message = typed.Error()
			result.Recovery = "Run `pb update` to install a supported official release."
		}
	case destinationBusyError:
		result.Code, result.Category, result.StateChanged, result.Retryable = "destination_busy", "conflict", false, true
		result.Recovery = "Let the destination's unfinished transfers finish or cancel them (`pb send list --on <machine>`, `pb send cancel <transfer-id> --on <machine>`), then send again."
	case destinationGoneError:
		// The server says the destination no longer exists for this account; waiting would never help.
		result.Code, result.Category, result.StateChanged, result.Retryable = "destination_removed", "conflict", false, false
		result.Recovery = "Check `pb ls`; send to a machine that is still on the account."
	case destinationStorageFullError:
		// Nothing was delivered; the partial upload is discarded by the receiver.
		result.Code, result.Category, result.StateChanged, result.Retryable = "destination_storage_full", "conflict", false, false
		result.Recovery = "Free space on the destination or move its Inbox with `pb inbox set`, then send again."
		if typed.osError != "" {
			result.Code = "destination_cannot_store"
			result.Recovery = "Fix the destination's Inbox disk or move its Inbox with `pb inbox set`, then send again."
		}
	case destinationFileTooLargeError:
		result.Code, result.Category, result.StateChanged, result.Retryable = "destination_file_system_limit", "conflict", false, false
		result.Recovery = "Send a smaller file or move the destination's Inbox to a disk without a file-size limit with `pb inbox set`."
	case *filetransfer.LimitError:
		// The batch was refused before anything was sent.
		result.Code, result.Category, result.StateChanged = "file_transfer_limit_exceeded", "conflict", false
		result.Recovery = "Send fewer or smaller files."
	case *localapi.RemoteError:
		if recordingRefusals[typed.Code] != "" {
			result.Code, result.Category, result.Retryable, result.StateChanged = typed.Code, "conflict", false, false
		}
		if recovery, ok := localAPIFailureRecovery(typed.Code); ok {
			result.Code, result.Category, result.Retryable, result.StateChanged = typed.Code, "unavailable_retryable", true, false
			result.Recovery = recovery
		}
		if typed.Code == localapi.TokenScopeCode {
			result.Code, result.Category, result.StateChanged, result.Retryable = localapi.TokenScopeCode, "authorization_or_entitlement", false, false
			result.Recovery = "Use an API token whose scope includes this machine and action, or sign in with `pb login`."
		}
		if typed.Code == api.TeamSSORequiredCode {
			result.Code, result.Category, result.StateChanged, result.Retryable = api.TeamSSORequiredCode, "authorization_or_entitlement", false, false
			result.Recovery = typed.Message
		}
		if typed.Code == localapi.RecipeReachCode {
			result.Code, result.Category, result.StateChanged, result.Retryable = localapi.RecipeReachCode, "authorization_or_entitlement", false, false
			result.Recovery = "Add this machine and action to the recipe's \"reach\" list and run `pb recipe update`."
		}
	case commandRejection:
		if failure.kind == commandRejected && typed.valid() {
			result.Code, result.Category, result.Message = "operation_refused", "conflict", typed.Error()
			if typed.reason == commandRejectTemporaryAllowList {
				result.Code, result.StateChanged, result.Retryable = "tunnel_allow_list_not_saved", false, true
				result.Recovery = "Run `pb login` if this computer is not signed in, then retry."
			}
			if typed.reason == commandRejectUpdateVerification {
				result.Code, result.StateChanged, result.Retryable = "update_verification_failed", false, false
				result.Recovery = "Download a fresh official update bundle and retry. Force cannot bypass verification."
			}
			if typed.reason == commandRejectUpdateSource {
				result.Code, result.Category, result.StateChanged, result.Retryable = "update_source_unreadable", "usage", false, false
				result.Recovery = "Give --from the path of a pb executable or .pb-update bundle on this computer; download a URL first."
			}
			if typed.reason == commandRejectUpdatePlatform {
				result.Code, result.StateChanged, result.Retryable = "update_platform_unpublished", false, false
				result.Recovery = "Install a supplied build with `pb update --from <file>`."
			}
			if typed.cause == nil {
				result.StateChanged = false
			}
			var inspectorErr *inspectorDaemonError
			if typed.reason == commandRejectInspector && errors.As(typed.cause, &inspectorErr) {
				// Every daemon refusal happens before a replay is sent, except an ambiguous replay.
				result.Code, result.StateChanged = inspectorErr.Code, false
				if inspectorErr.Code == "inspector_replay_ambiguous" {
					result.StateChanged, result.OutcomeUncertain = "unknown", true
				}
			}
			if typed.reason == commandRejectInboxDeclined {
				// The request was created and declined; file delivery never began.
				result.StateChanged = true
			}
			if typed.reason == commandRejectActivationPending {
				result.Code, result.StateChanged, result.Retryable = "activation_pending", "unknown", true
				result.Recovery = "Wait for the signed update service to finish recovery, then retry; run pb doctor if this continues."
			}
		}
	case unsupportedJSONOutputError:
		result.Code, result.Category, result.StateChanged = "unsupported_output", "usage", false
		result.Recovery = "Run this command without --json."
	case *TunnelCreateExistingError:
		result.Code, result.Category, result.StateChanged = "tunnel_name_exists", "conflict", false
		result.Recovery = "Run pb tunnel status <tunnel> to inspect the existing tunnel."
	case *TunnelCreateChangedError:
		result.Code, result.Category, result.StateChanged = "tunnel_create_partial", "conflict", true
		result.OutcomeUncertain = typed.OutcomeUncertain
		if safeID := safeTunnelCreateTarget(typed.TunnelID); safeID != "" {
			result.Target = safeID
			if typed.Stage == tunnelViewerAllowStage {
				result.Recovery = "Only the owner can open the tunnel. Run the same command again to retry saving the --allow list, or choose \"People I choose\" on the tunnel's page in the console."
			} else if recovery := safeTunnelCreateRecoveryCommand(safeID, typed.RecoveryCommand); recovery != "" {
				result.Recovery = "Run `" + recovery + "`."
			} else {
				result.Recovery = "Run `pb tunnel status " + safeID + "` to inspect the preserved tunnel before retrying."
			}
		} else {
			result.Recovery = "Inspect the preserved tunnel using its ID from the command output before retrying."
		}
	case *TunnelOperationOutcomeError:
		result.Code, result.Category, result.StateChanged = "tunnel_operation_failed", "conflict", true
	case *TunnelOperationWaitTimeoutError:
		result.Code, result.Category, result.StateChanged = "tunnel_operation_wait_timeout", "unavailable_retryable", true
		result.Retryable, result.OutcomeUncertain = true, true
	}
	if code, category, retryable, ok := accessTunnelJSONFailure(err); ok && result.Code == "operation_failed" && failure.kind != commandCanceled && failure.kind != commandDeadline {
		result.Code, result.Category, result.Retryable = code, category, retryable
	}
	switch failure.kind {
	case commandUsage:
		if result.Code == "operation_failed" {
			result.Code, result.Category, result.StateChanged = "invalid_invocation", "usage", false
		}
	case commandDeadline:
		if result.Code == "operation_failed" {
			result.Code, result.Category, result.Retryable = "operation_timeout", "unavailable_retryable", true
		}
	case commandCanceled, commandInteractiveCanceled:
		result.Code, result.Category = "operation_canceled", "canceled"
	case commandRejected:
		switch failure.owner {
		case api.ErrUnauthenticated, config.ErrSecretNotFound, config.ErrNoCredentials:
			result.Code, result.Category = "authentication_required", "authentication"
		case preferences.ErrChanged:
			if owner == preferences.ErrChanged {
				result.Code, result.Category, result.StateChanged = "preferences_changed", "conflict", false
				result.Recovery = "Reload the preference file and reapply your changes; no changes were saved."
			}
		case preferences.ErrBusy:
			if owner == preferences.ErrBusy {
				result.Code, result.Category, result.StateChanged = "preferences_busy", "conflict", false
				result.Retryable = true
				result.Recovery = "Another process is saving preferences. Retry after it finishes."
			}
		}
	}
	var lost *api.ResponseLostError
	if failure.kind == commandOperational && errors.As(err, &lost) {
		// The change was sent; only its answer is missing, so it may have been applied.
		result.Code, result.Category, result.StateChanged = "response_lost", "unavailable_retryable", "unknown"
		result.Retryable, result.OutcomeUncertain = false, true
		result.Recovery = responseLostRecovery
	}
	classifyUpdateJSONFailure(err, &result)
	return result
}

func safeTunnelCreateTarget(value string) string {
	if !safeTunnelCreateIdentifier(value, "tunnel_", "tun_") {
		return ""
	}
	return value
}

func safeTunnelCreateIdentifier(value string, prefixes ...string) bool {
	if !validTunnelCLIResourceID(value) || value != strings.ToLower(value) {
		return false
	}
	knownPrefix := false
	for _, prefix := range prefixes {
		knownPrefix = knownPrefix || strings.HasPrefix(value, prefix)
	}
	if !knownPrefix {
		return false
	}
	for _, character := range value {
		if !(character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '_' || character == '-') {
			return false
		}
	}
	return true
}

// canonicalHostname reports whether a host name is written the one way the server stores it.
func canonicalHostname(value string) bool {
	host, err := api.NormalizeHostname(value)
	return err == nil && host == value
}

func safeTunnelCreateRecoveryCommand(tunnelID, recovery string) string {
	if tunnelID == "" || len(recovery) > 240 {
		return ""
	}
	parts := strings.Fields(recovery)
	if len(parts) < 4 || strings.Join(parts, " ") != recovery || parts[0] != "pb" || parts[1] != "tunnel" {
		return ""
	}
	switch {
	case len(parts) == 4 && (parts[2] == "show" || parts[2] == "status") && parts[3] == tunnelID:
		return recovery
	case len(parts) == 8 && parts[2] == "domain" && parts[3] == "add" && parts[4] == tunnelID && canonicalHostname(parts[5]) && parts[6] == "--route" && safeTunnelCreateIdentifier(parts[7], "route_"):
		return recovery
	case len(parts) == 6 && parts[2] == "domain" && (parts[3] == "instructions" || parts[3] == "verify") && parts[4] == tunnelID && canonicalHostname(parts[5]):
		return recovery
	case len(parts) == 5 && parts[2] == "route" && parts[3] == "list" && parts[4] == tunnelID:
		return recovery
	default:
		return ""
	}
}

// classifyUpdateJSONFailure names the three ways an update ends that a person or script acts on; each left the
// installed version as it was.
func classifyUpdateJSONFailure(err error, result *cliJSONError) {
	// boundedErrorWalk, not errors.As: that never returns on a chain that wraps itself.
	boundedErrorWalk(err, func(current error) bool {
		if _, ok := current.(updateRolledBack); ok {
			result.Code, result.Category, result.StateChanged, result.Retryable = "update_rolled_back", "conflict", false, false
			result.Recovery = "Run `pb update status` to see the failed version's last output."
			return true
		}
		service, ok := current.(*adminapi.Error)
		if !ok {
			return false
		}
		switch service.Code {
		case adminapi.CodeUpdateBusy:
			result.Code, result.Category, result.StateChanged, result.Retryable = service.Code, "conflict", false, true
			result.Recovery = "Wait for the running update or install to finish, then run pb update again."
		case adminapi.CodeDiskFull:
			result.Code, result.Category, result.StateChanged, result.Retryable = service.Code, "local_io", false, true
			result.Recovery = "Free space on the disk that holds pb, then run pb update again."
		default:
			return false
		}
		return true
	})
}

// cliJSONMessageMax bounds error.message (cli output contract): long enough for every authored refusal, the
// plan-limit texts with their links among them.
const cliJSONMessageMax = 1000

func boundedCLIJSONMessage(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	characters := []rune(value)
	if len(characters) > cliJSONMessageMax {
		value = string(characters[:cliJSONMessageMax-3]) + "..."
	}
	return value
}

// planLimitJSONDetails copies a plan-limit refusal's known detail fields, typed as the server sends them; any other
// refusal, or another field, is not echoed.
func planLimitJSONDetails(e *api.APIError) map[string]any {
	switch e.Code {
	case "machine_limit_reached", "tunnel_limit_reached", "browser_terminal_limit_reached", "raw_tunnels_limit_reached", "tunnel_names_limit_reached":
	default:
		return nil
	}
	out := map[string]any{}
	for _, key := range []string{"kind", "plan"} {
		if v, ok := e.Details[key].(string); ok && len(v) <= 64 {
			out[key] = v
		}
	}
	for _, key := range []string{"limit", "used"} {
		if v, ok := e.Details[key].(float64); ok && v >= 0 && v == float64(int64(v)) {
			out[key] = int64(v)
		}
	}
	if v, ok := e.Details["billing_url"].(string); ok && len(v) <= 512 && strings.HasPrefix(v, "https://") && !strings.ContainsAny(v, " \t\r\n") {
		out["billing_url"] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func jsonArgumentRequested(args []string) bool {
	requested := false
	for _, argument := range args {
		if argument == "--" {
			break
		}
		switch {
		case argument == "--json", argument == "--json=true":
			requested = true
		case argument == "--json=false":
			requested = false
		}
	}
	return requested
}

func jsonOutputRequested(command *cobra.Command) bool {
	for current := command; current != nil; current = current.Parent() {
		if flag := current.Flags().Lookup("json"); flag != nil && flag.Changed {
			value, _ := current.Flags().GetBool("json")
			return value
		}
		if flag := current.PersistentFlags().Lookup("json"); flag != nil && flag.Changed {
			value, _ := current.PersistentFlags().GetBool("json")
			return value
		}
	}
	return false
}

func prepareJSONCommand(command *cobra.Command) error {
	if !jsonOutputRequested(command) {
		return nil
	}
	if command == command.Root() {
		return nil
	}
	if local := command.LocalNonPersistentFlags().Lookup("json"); local != nil {
		_ = local.Value.Set("true")
		local.Changed = true
		return nil
	}
	if command.HasSubCommands() && command.Name() != "ssh" {
		if err := writeCLIJSON(command.OutOrStdout(), map[string]any{"command": command.CommandPath(), "commands": cliCommandCatalog(command)}); err != nil {
			return err
		}
		return exitCodeError{code: 0}
	}
	return unsupportedJSONOutputError{command: strings.TrimSpace(command.CommandPath())}
}

type cliCommandCatalogEntry struct {
	Command string `json:"command"`
	JSON    bool   `json:"json"`
}

func newCLIHelpCommand(root *cobra.Command) *cobra.Command {
	command := &cobra.Command{
		Use: "help [command]", Short: "Show help for a command", Args: cobra.ArbitraryArgs,
		RunE: func(command *cobra.Command, args []string) error {
			target, remaining, err := root.Find(args)
			if err != nil {
				return invocationError(err)
			}
			if len(remaining) != 0 {
				return localArgumentError("There is no such command. `pb --help` lists them.")
			}
			if jsonOutputRequested(command) {
				return writeCLIJSON(command.OutOrStdout(), cliCommandHelp(root, args))
			}
			return target.Help()
		},
	}
	command.Flags().Bool("json", false, "print machine-readable JSON")
	return command
}

type cliCommandHelpFlag struct {
	Name        string `json:"name"`
	Shorthand   string `json:"shorthand,omitempty"`
	Type        string `json:"type"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
}

type cliCommandHelpOutput struct {
	Command     string               `json:"command"`
	Usage       string               `json:"usage"`
	Summary     string               `json:"summary"`
	Description string               `json:"description,omitempty"`
	Flags       []cliCommandHelpFlag `json:"flags"`
}

func cliCommandHelp(root *cobra.Command, args []string) cliCommandHelpOutput {
	findArgs := args
	if dash := slices.Index(findArgs, "--"); dash >= 0 {
		findArgs = findArgs[:dash]
	}
	command, _, err := root.Find(findArgs)
	if err != nil || command == nil {
		command = root
	}
	result := cliCommandHelpOutput{Command: command.CommandPath(), Usage: command.UseLine(), Summary: command.Short, Description: command.Long, Flags: []cliCommandHelpFlag{}}
	seen := make(map[string]struct{})
	appendFlags := func(flags *pflag.FlagSet) {
		flags.VisitAll(func(flag *pflag.Flag) {
			if flag.Hidden {
				return
			}
			if _, ok := seen[flag.Name]; ok {
				return
			}
			seen[flag.Name] = struct{}{}
			_, required := flag.Annotations[cobra.BashCompOneRequiredFlag]
			result.Flags = append(result.Flags, cliCommandHelpFlag{Name: flag.Name, Shorthand: flag.Shorthand, Type: flag.Value.Type(), Description: flag.Usage, Required: required})
		})
	}
	appendFlags(command.NonInheritedFlags())
	appendFlags(command.InheritedFlags())
	return result
}

func cliCommandCatalog(root *cobra.Command) []cliCommandCatalogEntry {
	entries := make([]cliCommandCatalogEntry, 0)
	var visit func(*cobra.Command)
	visit = func(command *cobra.Command) {
		for _, child := range command.Commands() {
			if child.Hidden {
				continue
			}
			if child.Runnable() {
				jsonSupported := child.LocalNonPersistentFlags().Lookup("json") != nil || child.HasSubCommands() && child.Name() != "ssh"
				entries = append(entries, cliCommandCatalogEntry{Command: child.CommandPath(), JSON: jsonSupported})
			}
			visit(child)
		}
	}
	visit(root)
	return entries
}
