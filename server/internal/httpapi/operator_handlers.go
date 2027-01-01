package httpapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/buildinfo"
	"github.com/pinksaucepasta/paperboat/shared/health"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/operator"
	"github.com/pinksaucepasta/paperboat/server/internal/operatoractions"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorreporting"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/releases"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
	"github.com/pinksaucepasta/paperboat/shared/buildinfo"
)

// operatorPolicy is what one staff route needs. Staff authority is independent of workspace/team membership; unknown routes deny.
type operatorPolicy struct {
	capability, parameter, target string
	// event is what a change is called in the audit log. The service writes it with the change; the guard writes it when the
	// change is refused. On a read it is customerRecordOpened, which the guard writes.
	event string
	// reason: the operator must say why, in plain words. It is for what takes something from someone, or gives it.
	reason bool
}

// customerRecordOpened says that staff looked at one customer's data, once an hour per operator and record.
const customerRecordOpened = "customer_record.opened"

var operatorPolicies = map[string]operatorPolicy{
	"GET /v1/admin/client-update-policy":                              {"admin", "", "client-update-policy", "", false},
	"PUT /v1/admin/client-update-policy":                              {"admin", "", "client-update-policy", "oldest_version.changed", true},
	"POST /v1/admin/selfhost/joins":                                   {"admin", "body:region", "", "server.line_created", false},
	"PATCH /v1/admin/selfhost/servers/{serverID}":                     {"admin", "serverID", "", "server.changed", false},
	"DELETE /v1/admin/selfhost/servers/{serverID}":                    {"admin", "serverID", "", "server.removed", true},
	"POST /v1/admin/selfhost/servers/{serverID}/update":               {"admin", "serverID", "", "server.update_requested", false},
	"POST /v1/admin/selfhost/servers/{serverID}/port-check":           {"admin", "serverID", "", "", false},
	"POST /v1/admin/server-nodes/enrollments":                         {"admin", "body:address", "server-nodes", "node.enrolled", false},
	"POST /v1/admin/main-servers/join-codes":                          {"admin", "", "main-servers", "main_server.line_created", false},
	"DELETE /v1/admin/main-servers/{machine_id}":                      {"admin", "machine_id", "", "main_server.removed", true},
	"GET /v1/admin/updates":                                           {"operations", "", "updates", "", false},
	"POST /v1/admin/updates":                                          {"admin", "", "updates", "update.started", false},
	"PUT /v1/admin/updates/settings":                                  {"admin", "", "updates", "update.settings_changed", false},
	"POST /v1/admin/updates/check":                                    {"operations", "", "updates", "", false},
	"POST /v1/admin/updates/runs/{run_id}/retry":                      {"admin", "run_id", "", "update.retried", false},
	"POST /v1/admin/updates/runs/{run_id}/continue":                   {"admin", "run_id", "", "update.continued", false},
	"POST /v1/admin/updates/regions/{region}":                         {"admin", "region", "", "update.region_started", false},
	"GET /v1/admin/settings/file":                                     {"admin", "", "settings-file", "", false},
	"GET /v1/admin/bell":                                              {"self", "", "bell", "", false},
	"PUT /v1/admin/bell/read":                                         {"self", "", "bell", "", false},
	"GET /v1/admin/problems":                                          {"operations", "", "problems", "", false},
	"POST /v1/admin/problems/{problem_id}/mute":                       {"operations", "problem_id", "", "problem.muted", false},
	"GET /v1/admin/main-servers":                                      {"operations", "", "main-servers", "", false},
	"GET /v1/admin/server-nodes":                                      {"operations", "", "server-nodes", "", false},
	"POST /v1/admin/server-nodes/{node_id}/drain":                     {"admin", "node_id", "", "node.draining", true},
	"POST /v1/admin/server-nodes/{node_id}/resume":                    {"admin", "node_id", "", "node.resumed", false},
	"POST /v1/admin/server-nodes/{node_id}/remove":                    {"admin", "node_id", "", "node.removed", true},
	"GET /v1/admin/selfhost/servers":                                  {"operations", "", "selfhost", "", false},
	"GET /v1/admin/selfhost/servers/{serverID}":                       {"operations", "serverID", "", "", false},
	"GET /v1/admin/selfhost/joins/{joinID}":                           {"operations", "joinID", "", "", false},
	"GET /v1/admin/selfhost/ports":                                    {"operations", "", "selfhost", "", false},
	"GET /v1/admin/private-domains":                                   {"operations", "", "private-domains", "", false},
	"POST /v1/admin/private-domains":                                  {"admin", "", "private-domains", "private_domain.added", false},
	"DELETE /v1/admin/private-domains/{domain_id}":                    {"admin", "domain_id", "", "private_domain.removed", false},
	"POST /v1/admin/private-domains/{domain_id}/check":                {"operations", "domain_id", "", "", false},
	"POST /v1/admin/private-domains/{domain_id}/default":              {"admin", "domain_id", "", "private_domain.default_changed", false},
	"GET /v1/admin/settings/sign-in":                                  {"admin", "", "sign-in", "", false},
	"PUT /v1/admin/settings/sign-in":                                  {"admin", "", "sign-in", "sign_in.rules_changed", false},
	"GET /v1/admin/settings/sign-in/providers":                        {"admin", "", "sign-in-providers", "", false},
	"POST /v1/admin/settings/sign-in/providers":                       {"admin", "", "sign-in-providers", "sign_in.provider_added", false},
	"PUT /v1/admin/settings/sign-in/providers/{provider_id}":          {"admin", "provider_id", "", "sign_in.provider_changed", false},
	"DELETE /v1/admin/settings/sign-in/providers/{provider_id}":       {"admin", "provider_id", "", "sign_in.provider_removed", false},
	"GET /v1/admin/settings/github":                                   {"admin", "", "github-app", "", false},
	"POST /v1/admin/settings/github/setups":                           {"admin", "", "github-app", "", false},
	"POST /v1/admin/settings/github/app":                              {"admin", "", "github-app", "github_app.connected", false},
	"DELETE /v1/admin/settings/github/app":                            {"admin", "", "github-app", "github_app.removed", false},
	"GET /v1/admin/settings/mail":                                     {"admin", "", "mail-server", "", false},
	"PUT /v1/admin/settings/mail":                                     {"admin", "", "mail-server", "mail_server.changed", false},
	"DELETE /v1/admin/settings/mail":                                  {"admin", "", "mail-server", "mail_server.removed", false},
	"POST /v1/admin/settings/mail/test":                               {"admin", "", "mail-server", "", false},
	"GET /v1/admin/settings/links":                                    {"admin", "", "links", "", false},
	"PUT /v1/admin/settings/links":                                    {"admin", "", "links", "links.changed", false},
	"GET /v1/admin/settings/analytics":                                {"admin", "", "analytics", "", false},
	"PUT /v1/admin/settings/analytics":                                {"admin", "", "analytics", "analytics.changed", false},
	"DELETE /v1/admin/settings/analytics":                             {"admin", "", "analytics", "analytics.removed", false},
	"GET /v1/admin/settings/backups":                                  {"admin", "", "backup-plan", "", false},
	"PUT /v1/admin/settings/backups":                                  {"admin", "", "backup-plan", "backup_plan.changed", false},
	"GET /v1/admin/settings/storage":                                  {"admin", "", "file-storage", "", false},
	"PUT /v1/admin/settings/storage":                                  {"admin", "", "file-storage", "file_storage.changed", false},
	"GET /v1/admin/settings/logs":                                     {"admin", "", "log-days", "", false},
	"PUT /v1/admin/settings/logs":                                     {"admin", "", "log-days", "log_days.changed", false},
	"POST /v1/admin/users/invitations":                                {"admin", "", "users", "user.invited", false},
	"GET /v1/admin/users/invitations":                                 {"admin", "", "users", "", false},
	"DELETE /v1/admin/users/invitations/{invitation_id}":              {"admin", "invitation_id", "", "user.invitation_revoked", false},
	"POST /v1/admin/users/{user_id}/reset-link":                       {"support", "user_id", "", "user.reset_link_created", false},
	"POST /v1/admin/users/{user_id}/confirm-email":                    {"admin", "user_id", "", "user.address_confirmed", false},
	"POST /v1/admin/users/{user_id}/approve":                          {"admin", "user_id", "", "user.approved", false},
	"POST /v1/admin/users/{user_id}/decline":                          {"admin", "user_id", "", "user.declined", false},
	"POST /v1/admin/users/approve-waiting":                            {"admin", "", "users", "user.approved", false},
	"POST /v1/admin/users/decline-waiting":                            {"admin", "", "users", "user.declined", false},
	"POST /v1/admin/teams":                                            {"admin", "", "teams", "team.created_for", false},
	"GET /v1/admin/regions":                                           {"operations", "", "regions", "", false},
	"GET /v1/admin/nodes":                                             {"operations", "", "nodes", "", false},
	"GET /v1/admin/mint/signing-keys":                                 {"admin", "", "signing-keys", "", false},
	"POST /v1/admin/regions/{region_id}/create":                       {"admin", "region_id", "", "region.created", false},
	"POST /v1/admin/regions/{region_id}/update":                       {"admin", "region_id", "", "region.changed", false},
	"POST /v1/admin/regions/{region_id}/enable":                       {"admin", "region_id", "", "region.enabled", false},
	"POST /v1/admin/regions/{region_id}/disable":                      {"admin", "region_id", "", "region.disabled", true},
	"DELETE /v1/admin/regions/{region_id}":                            {"admin", "region_id", "", "region.deleted", true},
	"POST /v1/admin/regions/{region_id}/replace":                      {"admin", "region_id", "", "region.emptied", true},
	"POST /v1/admin/nodes/{node_id}/drain":                            {"admin", "node_id", "", "node.draining", true},
	"POST /v1/admin/nodes/{node_id}/drain-move":                       {"admin", "node_id", "", "node.emptied", true},
	"POST /v1/admin/nodes/{node_id}/resume":                           {"admin", "node_id", "", "node.resumed", false},
	"POST /v1/admin/nodes/{node_id}/retire":                           {"admin", "node_id", "", "node.removed", true},
	"POST /v1/admin/nodes/{node_id}/verify-ingress":                   {"admin", "node_id", "", "node.address_checked", false},
	"POST /v1/admin/managed-ssh/accounts/{account_id}/rotate-user-ca": {"admin", "account_id", "", "ssh.user_key_rotated", true},
	"GET /v1/admin/breakglass/preview":                                {"admin", "", "breakglass", "", false},
	"POST /v1/admin/breakglass/runs":                                  {"admin", "", "breakglass", "emergency.started", true},
	"POST /v1/admin/breakglass/keys":                                  {"admin", "", "breakglass", "emergency.keys_added", false},
	"POST /v1/admin/breakglass/keys/drop-old":                         {"admin", "", "breakglass", "emergency.keys_removed", false},
	"GET /v1/admin/breakglass/runs/{run_id}":                          {"admin", "run_id", "", "", false},
	"POST /v1/admin/breakglass/runs/{run_id}/cancel":                  {"admin", "run_id", "", "emergency.cancelled", true},

	"GET /v1/admin/overview":                                                        {"machines", "", "overview", "", false},
	"GET /v1/admin/support":                                                         {"support", "", "support-references", "", false},
	"GET /v1/admin/bug-reports":                                                     {"support", "", "bug-reports", "", false},
	"GET /v1/admin/sentry/issues":                                                   {"support", "", "sentry-issues", "", false},
	"GET /v1/admin/sentry/slow-requests":                                            {"support", "", "sentry-slow-requests", "", false},
	"GET /v1/admin/sentry/logs":                                                     {"support", "", "sentry-logs", "", false},
	"GET /v1/admin/sentry/issues/{project}/{issue_id}":                              {"support", "issue_id", "", "", false},
	"GET /v1/admin/sentry/events/{event_id}":                                        {"support", "event_id", "", "", false},
	"GET /v1/admin/status":                                                          {"operations", "", "status", "", false},
	"GET /v1/admin/search":                                                          {"machines", "", "search", "", false},
	"GET /v1/admin/tunnels":                                                         {"operations", "", "tunnels", "", false},
	"GET /v1/admin/blocks":                                                          {"operations", "", "blocks", "", false},
	"GET /v1/admin/teams/{team_id}/members":                                         {"support", "team_id", "", "customer_record.opened", false},
	"GET /v1/admin/teams/{team_id}/servers":                                         {"support", "team_id", "", "customer_record.opened", false},
	"GET /v1/admin/accounts/{account_id}/servers":                                   {"support", "account_id", "", "customer_record.opened", false},
	"GET /v1/admin/accounts/{account_id}/sessions":                                  {"admin", "account_id", "", "customer_record.opened", false},
	"GET /v1/admin/accounts":                                                        {"support", "", "accounts", "", false},
	"GET /v1/admin/machines":                                                        {"machines", "", "machines", "", false},
	"GET /v1/admin/machines/{machine_id}":                                           {"machines", "machine_id", "", "customer_record.opened", false},
	"GET /v1/admin/audit":                                                           {"admin", "", "audit-search", "", false},
	"GET /v1/admin/analytics/site":                                                  {"admin", "", "analytics", "", false},
	"GET /v1/admin/analytics/console":                                               {"admin", "", "analytics", "", false},
	"GET /v1/admin/teams":                                                           {"support", "", "teams", "", false},
	"GET /v1/admin/billing/workspace-operations":                                    {"billing", "", "billing-operations", "", false},
	"GET /v1/admin/control-operations":                                              {"operations", "", "control-operations", "", false},
	"GET /v1/admin/transactional-mails":                                             {"operations", "", "transactional-mails", "", false},
	"GET /v1/admin/billing/products":                                                {"billing", "", "billing-products", "", false},
	"GET /v1/admin/plans":                                                           {"billing", "", "plans", "", false},
	"PUT /v1/admin/plans/{plan}":                                                    {"admin", "plan", "", "plan_settings.changed", false},
	"GET /v1/admin/plans/{plan}/above":                                              {"admin", "plan", "", "", false},
	"POST /v1/admin/accounts/{account_id}/ban":                                      {"admin", "account_id", "", "user.banned", true},
	"POST /v1/admin/accounts/{account_id}/unban":                                    {"admin", "account_id", "", "user.unbanned", false},
	"POST /v1/admin/accounts/{account_id}/sessions/revoke":                          {"admin", "account_id", "", "user.signed_out_everywhere", true},
	"POST /v1/admin/billing/workspaces/{workspace_id}/grant":                        {"admin", "workspace_id", "", "plan.granted", true},
	"POST /v1/admin/billing/workspaces/{workspace_id}/revoke":                       {"admin", "workspace_id", "", "plan.grant_ended", true},
	"GET /v1/admin/maintenance":                                                     {"admin", "", "maintenance", "", false},
	"PUT /v1/admin/maintenance":                                                     {"admin", "", "maintenance", "maintenance.changed", false},
	"GET /v1/admin/announcements":                                                   {"admin", "", "announcements", "", false},
	"POST /v1/admin/announcements":                                                  {"admin", "", "announcements", "announcement.created", false},
	"PUT /v1/admin/announcements/{announcement_id}":                                 {"admin", "announcement_id", "", "announcement.changed", false},
	"POST /v1/admin/announcements/{announcement_id}/retract":                        {"admin", "announcement_id", "", "announcement.retracted", false},
	"GET /v1/admin/notices":                                                         {"admin", "", "notices", "", false},
	"POST /v1/admin/notices":                                                        {"admin", "", "notices", "notice.sent", false},
	"POST /v1/admin/ip-blocks":                                                      {"admin", "", "ip-blocks", "ip.blocked", true},
	"POST /v1/admin/ip-blocks/{block_id}/remove":                                    {"admin", "block_id", "", "ip.unblocked", false},
	"GET /v1/admin/accounts/{account_id}/ips":                                       {"admin", "account_id", "", "customer_record.opened", false},
	"GET /v1/admin/billing/workspaces/{workspace_id}/entitlements":                  {"admin", "workspace_id", "", "customer_record.opened", false},
	"POST /v1/admin/billing/workspaces/{workspace_id}/entitlements":                 {"admin", "workspace_id", "", "allowance.granted", true},
	"POST /v1/admin/billing/workspaces/{workspace_id}/entitlements/revoke":          {"admin", "workspace_id", "", "allowance.ended", true},
	"POST /v1/admin/teams/{team_id}/ban":                                            {"admin", "team_id", "", "team.banned", true},
	"POST /v1/admin/teams/{team_id}/unban":                                          {"admin", "team_id", "", "team.unbanned", false},
	"POST /v1/admin/tunnels/{tunnel_id}/disable":                                    {"operations", "tunnel_id", "", "tunnel.paused", true},
	"POST /v1/admin/tunnels/{tunnel_id}/enable":                                     {"operations", "tunnel_id", "", "tunnel.resumed", false},
	"POST /v1/admin/publications/{hostname}/block":                                  {"operations", "hostname", "", "hostname.blocked", true},
	"POST /v1/admin/publications/{hostname}/unblock":                                {"operations", "hostname", "", "hostname.unblocked", false},
	"GET /v1/admin/operators":                                                       {"admin", "", "operators", "", false},
	"POST /v1/admin/operators":                                                      {"admin", "", "operators", "operator.invited", false},
	"GET /v1/admin/operators/{operator_id}/sessions":                                {"admin", "operator_id", "", "", false},
	"POST /v1/admin/operators/{operator_id}/disable":                                {"admin", "operator_id", "", "operator.disabled", true},
	"POST /v1/admin/operators/{operator_id}/enable":                                 {"admin", "operator_id", "", "operator.enabled", false},
	"POST /v1/admin/operators/{operator_id}/mfa-reset":                              {"admin", "operator_id", "", "operator.authenticator_reset", true},
	"POST /v1/admin/operators/{operator_id}/sessions/revoke":                        {"admin", "operator_id", "", "operator.signed_out", true},
	"GET /v1/admin/abuse-reports":                                                   {"operations", "", "abuse-reports", "", false},
	"POST /v1/admin/abuse-reports/{report_id}/triage":                               {"operations", "report_id", "", "abuse_report.answered", false},
	"GET /v1/admin/accounts/{account_id}":                                           {"support", "account_id", "", "customer_record.opened", false},
	"GET /v1/admin/teams/{team_id}":                                                 {"support", "team_id", "", "customer_record.opened", false},
	"GET /v1/admin/infrastructure/capacity":                                         {"operations", "", "node-capacity", "", false},
	"GET /v1/admin/fleet/versions":                                                  {"operations", "", "fleet", "", false},
	"GET /v1/admin/fleet/rollouts":                                                  {"operations", "", "fleet", "", false},
	"GET /v1/admin/audit/export":                                                    {"admin", "", "audit-search", "", false},
	"GET /v1/admin/support/{reference}":                                             {"support", "reference", "", "customer_record.opened", false},
	"GET /v1/admin/support/{reference}/bundle":                                      {"support", "reference", "", "", false},
	"POST /v1/admin/mint/signing-keys/{key_id}/revoke":                              {"admin", "key_id", "", "signing_key.revoked", true},
	"POST /v1/admin/control-operations/{operation_id}/recover":                      {"operations", "operation_id", "", "job.retried", false},
	"POST /v1/admin/transactional-mails/{mail_id}/redrive":                          {"operations", "mail_id", "", "mail.retried", false},
	"POST /v1/admin/billing/workspace-operations/{operation_id}/retire":             {"billing", "operation_id", "", "payment.not_applied", true},
	"POST /v1/admin/billing/workspace-operations/{operation_id}/reconcile-checkout": {"billing", "operation_id", "", "payment.recovered", false},
	"POST /v1/admin/billing/workspace-operations/{operation_id}/supersede-portal":   {"billing", "operation_id", "", "payment.portal_replaced", true},
}

const operatorResponseLimit = 2 << 20

type operatorAudit interface {
	Write(context.Context, audit.Event) error
}

func operatorAllowed(role auth.Role, capability string) bool {
	if role == auth.RoleAdmin {
		return true
	}
	switch capability {
	case "support":
		return role == auth.RoleSupport || role == auth.RoleBilling
	case "billing":
		return role == auth.RoleBilling
	case "machines":
		return role == auth.RoleSupport || role == auth.RoleBilling || role == auth.RoleOperations
	case "operations":
		return role == auth.RoleOperations
	case "self": // what is the operator's own
		return true
	}
	return false
}
func operatorToken(s string) bool {
	if len(s) < 1 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == ':') {
			return false
		}
	}
	return true
}
func operatorRoute(opts Options, next http.Handler) http.Handler {
	return requireOperator(opts, operatorGuard(opts.OperatorAudit, next))
}
func operatorGuard(writer operatorAudit, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		p, ok := principalFromContext(r.Context())
		policy, known := operatorPolicies[r.Pattern]
		change := unsafeMethod(r.Method)
		target := policy.target
		if policy.parameter != "" {
			if field, bodyTarget := strings.CutPrefix(policy.parameter, "body:"); bodyTarget {
				raw, err := io.ReadAll(io.LimitReader(r.Body, (64<<10)+1))
				r.Body = io.NopCloser(bytes.NewReader(raw))
				var fields map[string]json.RawMessage
				if err == nil && len(raw) <= 64<<10 && json.Unmarshal(raw, &fields) == nil {
					_ = json.Unmarshal(fields[field], &target)
				}
			} else {
				target = r.PathValue(policy.parameter)
			}
		}
		if !operatorToken(target) {
			target = "invalid"
		}
		words, wordsValid := operatorReason(r.Header.Get("Operator-Reason"))
		record := func(event audit.Event) error {
			if writer == nil {
				return errors.New("operator audit unavailable")
			}
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
			defer cancel()
			event.ActorUserID, event.ActorType, event.EventType = p.User.ID, audit.ActorAdmin, policy.event
			event.ResourceType, event.ResourceID = operatorTargetKind(r.Pattern), target
			if owner, id, _ := strings.Cut(target, ":"); !change && event.ResourceType == "billing_workspace" {
				// A person's or a team's plan is part of their record.
				event.ResourceType, event.ResourceID = map[string]string{"personal": "account", "team": "team"}[owner], id
			}
			return writer.Write(ctx, event)
		}
		// refused records that a change did not happen, or that nobody knows (the server failed). A change that did is
		// recorded by its service, in its transaction.
		refused := func(status int, code string) error {
			if !ok || !change || policy.event == "" {
				return nil
			}
			result := audit.ResultDenied
			if status >= 500 {
				result = audit.ResultFailed
			}
			return record(audit.Event{Result: result, Reason: code, Note: words})
		}
		fail := func(status int, code, msg string) {
			err := refused(status, code)
			if err != nil {
				status, code, msg = 503, "operator_audit_unavailable", "Operator audit is unavailable. Try again later."
			}
			writeError(w, r, status, code, msg, err)
		}
		switch {
		case !ok || p.Client != nil || !known || !operatorAllowed(p.User.Role, policy.capability):
			fail(403, "forbidden", "This staff role cannot perform this action.")
			return
		case target == "invalid":
			fail(400, "invalid_target", "A valid explicit target is required.")
			return
		case change && (r.Header.Get("Operator-Target") != target || !operatorToken(r.Header.Get("Idempotency-Key")) || len(r.Header.Get("Idempotency-Key")) < 8):
			fail(400, "operator_confirmation_required", "Confirm Operator-Target and provide an Idempotency-Key.")
			return
		case change && (!wordsValid || policy.reason && words == ""):
			fail(400, "operator_reason_required", "Say why in Operator-Reason: up to 500 characters of plain words, percent-encoded.")
			return
		}
		if change {
			r.Header.Set("Operator-Reason", words)
			r = r.WithContext(audit.WithNote(r.Context(), words))
		} else if policy.event != "" {
			if err := record(audit.Event{IdempotencyKey: p.User.ID + ":" + time.Now().UTC().Format("2006-01-02T15")}); err != nil {
				writeError(w, r, 503, "operator_audit_unavailable", "Operator audit is unavailable. Try again later.", err)
				return
			}
		}
		response := &operatorResponse{header: make(http.Header)}
		next.ServeHTTP(response, r)
		if response.overflow {
			writeError(w, r, 503, "operator_result_unavailable", "The result could not be returned. Check the target state and retry mutations with the same Idempotency-Key.")
			return
		}
		status := max(response.status, 200)
		if status >= 400 {
			var body ErrorResponse
			_ = json.Unmarshal(response.body.Bytes(), &body)
			if err := refused(status, body.Error.Code); err != nil {
				writeError(w, r, 503, "operator_audit_unavailable", "Operator audit is unavailable. Try again later.", err)
				return
			}
		}
		for k, vs := range response.header {
			w.Header()[k] = vs
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_, _ = w.Write(response.body.Bytes())
	})
}

// operatorReason decodes the Operator-Reason header: plain words, percent-encoded because a header holds only ASCII.
func operatorReason(header string) (string, bool) {
	words, err := url.PathUnescape(header)
	words = strings.TrimSpace(words)
	return words, err == nil && utf8.ValidString(words) && len(words) <= audit.MaxText && !strings.ContainsFunc(words, unicode.IsControl)
}

// operatorTargetKind is what a route's target is, for the events the guard writes: the same kinds the services write.
func operatorTargetKind(pattern string) string {
	path, _, _ := strings.Cut(strings.TrimPrefix(pattern[strings.IndexByte(pattern, ' ')+1:], "/v1/admin/"), "/{")
	if kind, ok := operatorTargetKinds[path]; ok {
		return kind
	}
	return "operator_target"
}

var operatorTargetKinds = map[string]string{
	"accounts": "account", "managed-ssh/accounts": "account", "teams": "team", "machines": "machine", "tunnels": "tunnel", "support": "support_reference",
	"billing/workspaces": "billing_workspace", "billing/workspace-operations": "billing_workspace_operation", "publications": "hostname", "operators": "operator_account",
	"settings/sign-in": "sign_in", "settings/sign-in/providers": "sign_in_provider", "settings/github/app": "github_app", "settings/mail": "mail_server", "settings/logs": "log_days", "settings/links": "links", "settings/backups": "backup_plan", "settings/storage": "file_storage", "settings/analytics": "analytics", "users": "account", "users/invitations": "sign_in", "users/approve-waiting": "sign_in", "users/decline-waiting": "sign_in",
	"regions": "region", "nodes": "node", "private-domains": "workspace_domain", "server-nodes": "node", "abuse-reports": "abuse_report", "ip-blocks": "ip_block", "announcements": "announcement",
	"notices": "customer_notice", "breakglass/runs": "emergency_run", "breakglass/keys": "emergency_run", "breakglass/keys/drop-old": "emergency_run", "mint/signing-keys": "signing_key",
	"selfhost/servers": "selfhost_installation", "selfhost/joins": "region", "server-nodes/enrollments": "node",
	"updates": "update", "updates/settings": "update", "updates/runs": "update", "updates/regions": "region", "main-servers": "main_server", "main-servers/join-codes": "main_server", "control-operations": "job", "problems": "problem", "transactional-mails": "mail", "plans": "plan_settings", "client-update-policy": "oldest_version", "maintenance": "maintenance",
}

type operatorResponse struct {
	header   http.Header
	body     bytes.Buffer
	status   int
	overflow bool
}

func (w *operatorResponse) Header() http.Header { return w.header }
func (w *operatorResponse) WriteHeader(s int) {
	if w.status == 0 {
		w.status = s
	}
}
func (w *operatorResponse) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	if len(b) > operatorResponseLimit-w.body.Len() {
		w.overflow = true
		return 0, io.ErrShortBuffer
	}
	return w.body.Write(b)
}

func registerOperatorRoutes(mux *http.ServeMux, opts Options) {
	if opts.EdgeControlAdmin != nil {
		registerStatusNodesRoute(mux, opts.StatusNodesToken, opts.EdgeControlAdmin)
	}
	if opts.OperatorAuth == nil {
		return
	}
	registerOperatorMutations(mux, opts)
	registerOperatorAnalytics(mux, opts)
	if opts.OperatorReporting != nil {
		mux.Handle("GET /v1/admin/sentry/issues", operatorRoute(opts, trackerList("admin-issues", func(r *http.Request, cursor string, limit int) (operatorreporting.IssuePage, error) {
			return opts.OperatorReporting.ListIssues(r.Context(), cursor, limit)
		})))
		mux.Handle("GET /v1/admin/sentry/slow-requests", operatorRoute(opts, trackerList("admin-slow-requests", func(r *http.Request, cursor string, limit int) (operatorreporting.SlowRequestPage, error) {
			return opts.OperatorReporting.SlowRequests(r.Context(), cursor, limit)
		})))
		mux.Handle("GET /v1/admin/sentry/logs", operatorRoute(opts, trackerList("admin-logs", func(r *http.Request, cursor string, limit int) (operatorreporting.LogPage, error) {
			q := r.URL.Query()
			hours, err := strconv.Atoi(cmp.Or(q.Get("hours"), "0"))
			if err != nil {
				return operatorreporting.LogPage{}, operatorreporting.ErrInvalid
			}
			return opts.OperatorReporting.Logs(r.Context(), operatorreporting.LogFilter{Text: q.Get("q"), Part: q.Get("part"), Level: q.Get("level"), Hours: hours}, cursor, limit)
		})))
		mux.Handle("GET /v1/admin/sentry/issues/{project}/{issue_id}", operatorRoute(opts, trackerDetail(func(r *http.Request) (operatorreporting.Detail, error) {
			return opts.OperatorReporting.IssueDetail(r.Context(), r.PathValue("project"), r.PathValue("issue_id"))
		})))
		mux.Handle("GET /v1/admin/sentry/events/{event_id}", operatorRoute(opts, trackerDetail(func(r *http.Request) (operatorreporting.Detail, error) {
			return opts.OperatorReporting.Event(r.Context(), r.PathValue("event_id"))
		})))
	}
	registerOperatorInfrastructure(mux, opts)
	registerPrivateDomains(mux, opts)
	if opts.Announcements != nil {
		registerOperatorAnnouncements(mux, opts)
	}
	if opts.Maintenance != nil {
		registerOperatorMaintenance(mux, opts)
	}
	if opts.CustomerNotices != nil {
		registerOperatorNotices(mux, opts)
	}
	if opts.Mail != nil {
		registerOperatorMail(mux, opts)
		registerOperatorLinks(mux, opts)
		registerOperatorAnalyticsProject(mux, opts)
		registerOperatorBackupPlan(mux, opts)
		registerOperatorLogDays(mux, opts)
	}
	if opts.FileStorage != nil {
		registerOperatorFileStorage(mux, opts)
	}
	if opts.Operator == nil {
		return
	}
	for _, route := range []struct{ pattern, kind, param string }{
		{"GET /v1/admin/overview", "overview", ""},
		{"GET /v1/admin/search", "search", ""},
		{"GET /v1/admin/accounts", "accounts", ""},
		{"GET /v1/admin/accounts/{account_id}/sessions", "account_sessions", "account_id"},
		{"GET /v1/admin/teams/{team_id}/members", "team_members", "team_id"},
		{"GET /v1/admin/tunnels", "tunnels", ""},
		{"GET /v1/admin/blocks", "blocks", ""},
		{"GET /v1/admin/support", "support_references", ""},
		{"GET /v1/admin/bug-reports", "bug_reports", ""},
		{"GET /v1/admin/operators", "operators", ""},
		{"GET /v1/admin/operators/{operator_id}/sessions", "operator_sessions", "operator_id"},
		{"GET /v1/admin/teams", "teams", ""},
		{"GET /v1/admin/machines", "machines", ""},
		{"GET /v1/admin/machines/{machine_id}", "machine", "machine_id"},
		{"GET /v1/admin/audit", "audit", ""},
		{"GET /v1/admin/control-operations", "control_operations", ""},
		{"GET /v1/admin/transactional-mails", "mail_failures", ""},
		{"GET /v1/admin/accounts/{account_id}", "account", "account_id"},
		{"GET /v1/admin/teams/{team_id}", "team", "team_id"},
		{"GET /v1/admin/accounts/{account_id}/ips", "account_ips", "account_id"},
		{"GET /v1/admin/infrastructure/capacity", "capacity", ""},
		{"GET /v1/admin/fleet/versions", "fleet_versions", ""},
		{"GET /v1/admin/fleet/rollouts", "fleet_rollouts", ""},
	} {
		mux.Handle(route.pattern, operatorRoute(opts, operatorRead(opts.Operator, route.kind, route.param)))
	}
	mux.Handle("GET /v1/admin/audit/export", requireOperator(opts, operatorAuditExport(opts)))
	mux.Handle("GET /v1/admin/status", operatorRoute(opts, operatorStatus(opts)))
}

// trackerList is one page of what the error tracker has collected, also what no customer was shown.
func trackerList[T any](name string, list func(*http.Request, string, int) (paging.Page[T], error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit, ok := operatorPageLimit(w, r)
		if !ok {
			return
		}
		cursors := paging.List{Name: name}
		from, cursorErr := cursors.Key(r.URL.Query().Get("cursor"))
		if cursorErr != nil {
			writeError(w, r, 400, "invalid_request", "Use a valid page.")
			return
		}
		page, err := list(r, from, limit)
		if errors.Is(err, operatorreporting.ErrInvalid) {
			writeError(w, r, 400, "invalid_request", "Use a valid page.")
			return
		}
		if err != nil {
			writeTrackerDown(w, r, err)
			return
		}
		if page.NextCursor != "" {
			page.NextCursor = cursors.Cursor(page.NextCursor)
		}
		writeJSON(w, 200, SuccessResponse{Data: page})
	})
}

// trackerDetail is one issue or event of the error tracker.
func trackerDetail(read func(*http.Request) (operatorreporting.Detail, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		detail, err := read(r)
		switch {
		case errors.Is(err, operatorreporting.ErrInvalid):
			writeError(w, r, 400, "invalid_request", "Use a valid error tracker ID.")
		case errors.Is(err, operatorreporting.ErrNotFound):
			writeError(w, r, 404, "not_found", "The error tracker doesn’t have this error.")
		case err != nil:
			writeTrackerDown(w, r, err)
		default:
			writeJSON(w, 200, SuccessResponse{Data: detail})
		}
	})
}

func writeTrackerDown(w http.ResponseWriter, r *http.Request, err error) {
	writeError(w, r, 503, "operator_evidence_unavailable", "The error tracker did not answer. Try again in a minute.", err)
}

func operatorRead(service *operator.Service, kind, param string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		limit, ok := operatorPageLimit(w, r)
		if !ok {
			return
		}
		target := r.PathValue(param)
		if keys, ok := operatorListFilters[kind]; ok {
			target = operatorFilterTarget(r.URL.Query(), keys)
		}
		result, err := service.Read(r.Context(), p.User, kind, target, r.URL.Query().Get("cursor"), limit)
		if err != nil {
			writeOperatorReadError(w, r, err)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: result})
	})
}

// Filters each list accepts; the service validates the values.
var operatorListFilters = map[string][]string{
	"search":             {"q"},
	"accounts":           {"q", "state", "plan"},
	"invitations":        {"q"},
	"teams":              {"q", "state"},
	"machines":           {"q", "account", "team", "state", "platform", "version", "update"},
	"tunnels":            {"account", "team", "machine"},
	"blocks":             {"q", "state"},
	"support_references": {"account", "q", "related", "failures"},
	"bug_reports":        {"account"},
	"billing_operations": {"state", "workspace"},
	"control_operations": {"state"},
	"audit":              {"by", "actor", "action", "about", "result", "since", "until"},
}

// operatorAuditExport streams the operator's audit log as a file. It is outside operatorGuard, which holds a whole answer in
// memory; ExportAudit checks the operator and records the export.
func operatorAuditExport(opts Options) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client != nil || !operatorAllowed(p.User.Role, operatorPolicies[r.Pattern].capability) {
			writeError(w, r, 403, "forbidden", "This staff role cannot perform this action.")
			return
		}
		format := r.URL.Query().Get("format")
		out := &deferredHeader{w: w, format: format, team: "paperboat"}
		err := opts.Operator.ExportAudit(r.Context(), p.User, operatorFilterTarget(r.URL.Query(), operatorListFilters["audit"]), format, opts.Config.Business.AuditExportMaxRows, out)
		if err != nil && !out.started {
			writeOperatorReadError(w, r, err)
			return
		}
		if err == nil {
			out.start() // an export without events
		}
	})
}

func operatorFilterTarget(query url.Values, keys []string) string {
	out := url.Values{}
	for _, k := range keys {
		if v := query[k]; len(v) > 0 && v[0] != "" {
			out[k] = v[:1]
		}
	}
	return out.Encode()
}

func writeOperatorReadError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case expectedHTTPErrorOnly(err, operator.ErrForbidden):
		writeError(w, r, 403, "forbidden", "This staff role cannot read this resource.")
	case expectedHTTPErrorOnly(err, operator.ErrInvalid):
		writeError(w, r, 400, "invalid_request", "Use a valid explicit target and pagination values.")
	case expectedHTTPErrorOnly(err, operator.ErrNotFound):
		writeError(w, r, 404, "not_found", "The requested resource was not found.")
	default:
		writeError(w, r, 503, "operator_unavailable", "Operator evidence is unavailable. Try again later.", err)
	}
}
func registerOperatorMutations(mux *http.ServeMux, opts Options) {
	if opts.OperatorActions != nil {
		for _, route := range []struct{ pattern, kind, param string }{
			{"POST /v1/admin/accounts/{account_id}/ban", "account_ban", "account_id"},
			{"POST /v1/admin/accounts/{account_id}/unban", "account_unban", "account_id"},
			{"POST /v1/admin/accounts/{account_id}/sessions/revoke", "account_sessions_revoke", "account_id"},
			{"POST /v1/admin/ip-blocks", "ip_block_add", ""},
			{"POST /v1/admin/ip-blocks/{block_id}/remove", "ip_block_remove", "block_id"},
			{"POST /v1/admin/teams/{team_id}/ban", "team_ban", "team_id"},
			{"POST /v1/admin/teams/{team_id}/unban", "team_unban", "team_id"},
			{"POST /v1/admin/tunnels/{tunnel_id}/disable", "tunnel_disable", "tunnel_id"},
			{"POST /v1/admin/tunnels/{tunnel_id}/enable", "tunnel_enable", "tunnel_id"},
			{"POST /v1/admin/publications/{hostname}/block", "publication_block", "hostname"},
			{"POST /v1/admin/publications/{hostname}/unblock", "publication_unblock", "hostname"},
			{"POST /v1/admin/operators", "operator_create", ""},
			{"POST /v1/admin/operators/{operator_id}/disable", "operator_disable", "operator_id"},
			{"POST /v1/admin/operators/{operator_id}/enable", "operator_enable", "operator_id"},
			{"POST /v1/admin/operators/{operator_id}/mfa-reset", "operator_mfa_reset", "operator_id"},
			{"POST /v1/admin/operators/{operator_id}/sessions/revoke", "operator_sessions_revoke", "operator_id"},
		} {
			mux.Handle(route.pattern, operatorRoute(opts, operatorMutation(opts.OperatorActions, route.kind, route.param)))
		}
	}
	if opts.abuseReportsEnabled() {
		mux.Handle("GET /v1/admin/abuse-reports", operatorRoute(opts, abuseReportList(opts.AbuseReports)))
		mux.Handle("POST /v1/admin/abuse-reports/{report_id}/triage", operatorRoute(opts, abuseReportTriage(opts.AbuseReports)))
	}
}

// operatorMutation runs one kind of operator action on the target the path's param names.
func operatorMutation(actions *operatoractions.Service, kind, param string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input operatoractions.Input
		if !decodeStrictJSON(w, r, &input) {
			return
		}
		p, _ := principalFromContext(r.Context())
		target := r.PathValue(param)
		if param == "" {
			target = r.Header.Get("Operator-Target") // a fixed-target route: the guard checked it against the policy
		}
		result, err := actions.Execute(r.Context(), p.User.ID, r.Header.Get("Idempotency-Key"), kind, target, r.Header.Get("Operator-Reason"), input)
		if operatorMutationError(w, r, err) {
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: result})
	})
}
func operatorMutationError(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	var limit *planlimits.LimitError // enabling a tunnel again past its workspace's plan
	switch {
	case errors.As(err, &limit):
		writeError(w, r, 409, limit.Code(), planLimitMessage(limit))
	case expectedHTTPErrorOnly(err, operatoractions.ErrForbidden):
		writeError(w, r, 403, "forbidden", "This staff role cannot perform this action.")
	case expectedHTTPErrorOnly(err, operatoractions.ErrStaff):
		writeError(w, r, 409, "operator_conflict", "They can open the admin panel. Shut them out under Settings, Operators first.")
	case expectedHTTPErrorOnly(err, operatoractions.ErrOwnAddress):
		writeError(w, r, 400, "invalid_request", "That address or range takes in this server or one of its own machines, so it can’t be blocked.")
	case expectedHTTPErrorOnly(err, operatoractions.ErrInvalid):
		writeError(w, r, 400, "invalid_request", "Use the documented fields and current target revision.")
	case expectedHTTPErrorOnly(err, operatoractions.ErrNotFound):
		writeError(w, r, 404, "not_found", "The target was not found.")
	case expectedHTTPErrorOnly(err, operatoractions.ErrConflict):
		writeError(w, r, 409, "operator_conflict", "The target changed or the Idempotency-Key belongs to a different request. Inspect current state.")
	default:
		writeError(w, r, 503, "operator_unavailable", "The result is unavailable. Check the target and retry with the same Idempotency-Key.", err)
	}
	return true
}

func operatorStatus(opts Options) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readiness := "unknown"
		if opts.ReadinessChecker != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			err := opts.ReadinessChecker.Ready(ctx)
			cancel()
			readiness = "ready"
			if err != nil {
				readiness = "unavailable"
			}
		}
		dimensions := map[string]any{}
		if opts.OperatorHealth != nil {
			snapshot := opts.OperatorHealth.Snapshot()
			for _, d := range health.Dimensions() {
				state := snapshot.Dimensions.Get(d)
				dimensions[string(d)] = map[string]any{"status": state.Status, "code": state.Code, "since": state.Since, "retry": state.Retry, "next_retry_at": state.NextRetryAt}
			}
		}
		if opts.Config.ReleaseDirectory != "" {
			dimensions["release_metadata"] = releaseMetadataHealth(opts.Config.ReleaseDirectory, time.Now())
		}
		providers := map[string]any{"github_configured": opts.Config.Secrets.GitHubClientID != "", "live_availability": "not_probed"}
		for name, configured := range opts.Providers {
			providers[name+"_configured"] = configured
		}
		mailMode := "off"
		if opts.Mail != nil {
			on, err := transactionalmail.On(r.Context(), opts.Mail.DB.Pool())
			switch {
			case err != nil:
				mailMode = "unknown" // the page must still say what is wrong with the server
			case on:
				mailMode = "normal"
			}
		}
		writeJSON(w, 200, SuccessResponse{Data: map[string]any{"observed_at": time.Now().UTC(), "build": map[string]string{"version": buildinfo.Version, "commit": buildinfo.Commit}, "readiness": readiness, "dimensions": dimensions, "providers": providers, "configuration": map[string]any{"host_offline_after_seconds": opts.Config.UserMachines.OfflineAfter.Seconds(), "request_timeout_seconds": opts.Config.HTTP.RequestTimeout.Seconds(), "billing_policy": "/v1/admin/config/billing", "deployment_settings": "managed_by_deployment", "mail_mode": mailMode}}})
	})
}

// releaseMetadataHealth is what the panel warns about on Problems for signed release metadata: failed once a role has expired or cannot be
// read, degraded while one is inside its warning window (the refresh is not running), healthy otherwise.
func releaseMetadataHealth(directory string, now time.Time) map[string]any {
	expiries, err := releases.ReadMetadataExpiry(directory)
	if err != nil {
		return map[string]any{"status": "failed", "code": "release_metadata_unreadable"}
	}
	warnings := releases.ExpiryWarnings(expiries, now)
	if len(warnings) == 0 {
		return map[string]any{"status": "healthy", "code": "release_metadata_fresh"}
	}
	roles := make([]string, 0, len(warnings))
	status := "degraded"
	for _, w := range warnings {
		roles = append(roles, w.Role)
		if w.Expired {
			status = "failed"
		}
	}
	return map[string]any{"status": status, "code": "release_metadata_expiring_" + strings.Join(roles, "_"), "since": warnings[0].Expires}
}

// adminRedriveMail puts a failed transactional mail back in the queue again.
func adminRedriveMail(service *operator.Service) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		switch err := service.RedriveMail(r.Context(), p.User.ID, r.PathValue("mail_id")); {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, operator.ErrNotFound):
			writeError(w, r, http.StatusConflict, "mail_not_failed", "The mail is not in the failed list. It was sent, is still retrying, or does not exist.")
		case errors.Is(err, transactionalmail.ErrOff):
			writeError(w, r, http.StatusConflict, "mail_off", "No mail server is set. Set one under Settings, Server.")
		default:
			writeError(w, r, http.StatusServiceUnavailable, "operator_unavailable", "The mail could not be requeued. Try again later.", err)
		}
	})
}
