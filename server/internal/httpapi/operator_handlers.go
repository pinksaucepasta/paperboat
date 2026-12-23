package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/health"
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
	"github.com/pinksaucepasta/paperboat/server/internal/billing"
	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/server/internal/operator"
	"github.com/pinksaucepasta/paperboat/server/internal/operatoractions"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/releases"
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
	"POST /v1/admin/selfhost/enrollments":                             {"admin", "body:address", "selfhost", "server.enrolled", false},
	"POST /v1/admin/selfhost/port-checks":                             {"admin", "body:address", "selfhost", "", false},
	"POST /v1/admin/server-nodes/enrollments":                         {"admin", "body:address", "server-nodes", "node.enrolled", false},
	"GET /v1/admin/server-nodes":                                      {"operations", "", "server-nodes", "", false},
	"POST /v1/admin/server-nodes/{node_id}/drain":                     {"admin", "node_id", "", "node.draining", true},
	"POST /v1/admin/server-nodes/{node_id}/resume":                    {"admin", "node_id", "", "node.resumed", false},
	"POST /v1/admin/server-nodes/{node_id}/remove":                    {"admin", "node_id", "", "node.removed", true},
	"GET /v1/admin/selfhost/installations":                            {"operations", "", "selfhost", "", false},
	"GET /v1/admin/selfhost/install-options":                          {"operations", "", "selfhost", "", false},
	"GET /v1/admin/selfhost/installations/{installationID}":           {"operations", "installationID", "", "", false},
	"DELETE /v1/admin/selfhost/installations/{installationID}":        {"admin", "installationID", "selfhost", "server.removed", true},
	"POST /v1/admin/selfhost/installations/{installationID}/update":   {"admin", "installationID", "selfhost", "server.update_requested", false},
	"GET /v1/admin/regions":                                           {"operations", "", "regions", "", false},
	"GET /v1/admin/nodes":                                             {"operations", "", "nodes", "", false},
	"GET /v1/admin/publications":                                      {"operations", "", "publications", "", false},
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
	"POST /v1/admin/nodes/{node_id}/site":                             {"admin", "node_id", "", "node.city_set", false},
	"POST /v1/admin/managed-ssh/accounts/{account_id}/rotate-user-ca": {"admin", "account_id", "", "ssh.user_key_rotated", true},
	"GET /v1/admin/breakglass/preview":                                {"admin", "", "breakglass", "", false},
	"POST /v1/admin/breakglass/runs":                                  {"admin", "", "breakglass", "emergency.started", true},
	"GET /v1/admin/breakglass/runs/{run_id}":                          {"admin", "run_id", "", "", false},
	"POST /v1/admin/breakglass/runs/{run_id}/cancel":                  {"admin", "run_id", "", "emergency.cancelled", true},

	"GET /v1/admin/support":                                                         {"support", "", "support-references", "", false},
	"GET /v1/admin/sentry/issues":                                                   {"support", "", "sentry-issues", "", false},
	"GET /v1/admin/sentry/issues/{issue_id}":                                        {"support", "issue_id", "", "", false},
	"GET /v1/admin/sentry/references/{reference}":                                   {"support", "reference", "", "", false},
	"GET /v1/admin/tunnels/{tunnel_id}/status":                                      {"operations", "tunnel_id", "", "customer_record.opened", false},
	"GET /v1/admin/status":                                                          {"operations", "", "status", "", false},
	"GET /v1/admin/overview":                                                        {"admin", "", "overview", "", false},
	"GET /v1/admin/accounts":                                                        {"support", "", "accounts", "", false},
	"GET /v1/admin/machines":                                                        {"machines", "", "machines", "", false},
	"GET /v1/admin/machines/{machine_id}":                                           {"machines", "machine_id", "", "customer_record.opened", false},
	"GET /v1/admin/audit":                                                           {"admin", "", "audit-search", "", false},
	"GET /v1/admin/analytics/status":                                                {"admin", "", "analytics", "", false},
	"GET /v1/admin/analytics/site":                                                  {"admin", "", "analytics", "", false},
	"GET /v1/admin/analytics/console":                                               {"admin", "", "analytics", "", false},
	"GET /v1/admin/money":                                                           {"billing", "", "money", "", false},
	"GET /v1/admin/money/lists/{list}":                                              {"billing", "list", "", "", false},
	"GET /v1/admin/money/events":                                                    {"billing", "", "money-events", "", false},
	"GET /v1/admin/teams":                                                           {"support", "", "teams", "", false},
	"GET /v1/admin/billing/workspaces":                                              {"support", "", "workspaces", "", false},
	"GET /v1/admin/billing/workspace-operations":                                    {"billing", "", "billing-operations", "", false},
	"GET /v1/admin/control-operations":                                              {"operations", "", "control-operations", "", false},
	"GET /v1/admin/transactional-mails":                                             {"operations", "", "transactional-mails", "", false},
	"GET /v1/admin/billing/products":                                                {"billing", "", "billing-products", "", false},
	"PUT /v1/admin/billing/products/{code}":                                         {"admin", "code", "", "plan_price.changed", false},
	"GET /v1/admin/config/billing":                                                  {"billing", "", "billing-policy", "", false},
	"PUT /v1/admin/config/billing":                                                  {"admin", "", "billing-policy", "plan_allowances.changed", false},
	"POST /v1/admin/accounts/{account_id}/ban":                                      {"admin", "account_id", "", "user.banned", true},
	"POST /v1/admin/accounts/{account_id}/unban":                                    {"admin", "account_id", "", "user.unbanned", false},
	"POST /v1/admin/accounts/{account_id}/sessions/revoke":                          {"admin", "account_id", "", "user.signed_out_everywhere", true},
	"POST /v1/admin/billing/workspaces/{workspace_id}/grant":                        {"admin", "workspace_id", "", "plan.granted", true},
	"POST /v1/admin/billing/workspaces/{workspace_id}/revoke":                       {"admin", "workspace_id", "", "plan.grant_ended", true},
	"GET /v1/admin/announcements":                                                   {"admin", "", "announcements", "", false},
	"GET /v1/admin/node-notices":                                                    {"operations", "", "announcements", "", false},
	"POST /v1/admin/announcements":                                                  {"admin", "", "announcements", "announcement.created", false},
	"PUT /v1/admin/announcements/{announcement_id}":                                 {"admin", "announcement_id", "", "announcement.changed", false},
	"POST /v1/admin/announcements/{announcement_id}/retract":                        {"admin", "announcement_id", "", "announcement.retracted", false},
	"GET /v1/admin/notices":                                                         {"admin", "", "notices", "", false},
	"POST /v1/admin/notices":                                                        {"admin", "", "notices", "notice.sent", false},
	"GET /v1/admin/ip-blocks":                                                       {"admin", "", "ip-blocks", "", false},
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
	"GET /v1/admin/billing/workspaces/{workspace_id}":                               {"support", "workspace_id", "", "customer_record.opened", false},
	"GET /v1/admin/infrastructure":                                                  {"operations", "", "infrastructure", "", false},
	"GET /v1/admin/infrastructure/capacity":                                         {"operations", "", "node-capacity", "", false},
	"GET /v1/admin/traffic":                                                         {"operations", "", "traffic", "", false},
	"GET /v1/admin/traffic/nodes":                                                   {"operations", "", "traffic-nodes", "", false},
	"GET /v1/admin/fleet/versions":                                                  {"operations", "", "fleet", "", false},
	"GET /v1/admin/fleet/rollouts":                                                  {"operations", "", "fleet", "", false},
	"GET /v1/admin/fleet/offline":                                                   {"operations", "", "fleet", "", false},
	"GET /v1/admin/reporting":                                                       {"operations", "", "reporting", "", false},
	"GET /v1/admin/audit/export":                                                    {"admin", "", "audit-search", "", false},
	"GET /v1/admin/control-operations/{operation_id}":                               {"operations", "operation_id", "", "", false},
	"GET /v1/admin/billing/workspace-operations/{operation_id}":                     {"billing", "operation_id", "", "", false},
	"GET /v1/admin/support/{reference}":                                             {"support", "reference", "", "customer_record.opened", false},
	"GET /v1/admin/release-authority/bundles":                                       {"admin", "", "release-authority", "", false},
	"POST /v1/admin/release-authority/bundles":                                      {"admin", "body:release_id", "", "release.signature_added", false},
	"GET /v1/admin/release-authority/requests":                                      {"admin", "", "release-authority", "", false},
	"POST /v1/admin/release-authority/requests":                                     {"admin", "body:release_id", "", "release.signature_requested", false},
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
		// refused records that a change did not happen. A change that did is recorded by its service, in its transaction.
		refused := func(code string) error {
			if !ok || !change || policy.event == "" {
				return nil
			}
			return record(audit.Event{Result: audit.ResultDenied, Reason: code, Note: words})
		}
		fail := func(status int, code, msg string) {
			err := refused(code)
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
			if err := refused(body.Error.Code); err != nil {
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
	"regions": "region", "nodes": "node", "server-nodes": "node", "abuse-reports": "abuse_report", "ip-blocks": "ip_block", "announcements": "announcement",
	"notices": "customer_notice", "selfhost/installations": "selfhost_installation", "breakglass/runs": "emergency_run", "mint/signing-keys": "signing_key",
	"control-operations": "job", "transactional-mails": "mail", "billing/products": "plan_price", "config/billing": "plan_allowances", "client-update-policy": "oldest_version",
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
	if opts.EdgeControlAdmin != nil && opts.Operator != nil {
		registerStatusNodesRoute(mux, opts.StatusNodesToken, opts.EdgeControlAdmin, opts.Operator)
	}
	registerTestFixtureRoutes(mux, opts)
	if opts.OperatorAuth == nil {
		return
	}
	registerOperatorMutations(mux, opts)
	registerOperatorDiagnostics(mux, opts)
	registerOperatorAnalytics(mux, opts)
	registerOperatorMoney(mux, opts)
	registerOperatorInfrastructure(mux, opts)
	registerServerNodes(mux, opts)
	if opts.Announcements != nil {
		registerOperatorAnnouncements(mux, opts)
	}
	if opts.CustomerNotices != nil {
		registerOperatorNotices(mux, opts)
	}
	if opts.Operator == nil {
		return
	}
	for _, route := range []struct{ pattern, kind, param string }{
		{"GET /v1/admin/tunnels/{tunnel_id}/status", "tunnel_status", "tunnel_id"},
		{"GET /v1/admin/overview", "overview", ""},
		{"GET /v1/admin/accounts", "accounts", ""},
		{"GET /v1/admin/operators", "operators", ""},
		{"GET /v1/admin/operators/{operator_id}/sessions", "operator_sessions", "operator_id"},
		{"GET /v1/admin/teams", "teams", ""},
		{"GET /v1/admin/machines", "machines", ""},
		{"GET /v1/admin/machines/{machine_id}", "machine", "machine_id"},
		{"GET /v1/admin/audit", "audit", ""},
		{"GET /v1/admin/billing/workspaces", "workspaces", ""},
		{"GET /v1/admin/billing/workspace-operations", "billing_operations", ""},
		{"GET /v1/admin/control-operations", "control_operations", ""},
		{"GET /v1/admin/transactional-mails", "mail_failures", ""},
		{"GET /v1/admin/accounts/{account_id}", "account", "account_id"},
		{"GET /v1/admin/teams/{team_id}", "team", "team_id"},
		{"GET /v1/admin/billing/workspaces/{workspace_id}", "billing", "workspace_id"},
		{"GET /v1/admin/billing/workspaces/{workspace_id}/entitlements", "entitlements", "workspace_id"},
		{"GET /v1/admin/ip-blocks", "ip_blocks", ""},
		{"GET /v1/admin/accounts/{account_id}/ips", "account_ips", "account_id"},
		{"GET /v1/admin/infrastructure", "infrastructure", ""},
		{"GET /v1/admin/infrastructure/capacity", "capacity", ""},
		{"GET /v1/admin/traffic", "traffic", ""},
		{"GET /v1/admin/traffic/nodes", "traffic_nodes", ""},
		{"GET /v1/admin/fleet/versions", "fleet_versions", ""},
		{"GET /v1/admin/fleet/rollouts", "fleet_rollouts", ""},
		{"GET /v1/admin/fleet/offline", "fleet_offline", ""},
		{"GET /v1/admin/control-operations/{operation_id}", "control_operation", "operation_id"},
		{"GET /v1/admin/billing/workspace-operations/{operation_id}", "billing_operation", "operation_id"},
	} {
		mux.Handle(route.pattern, operatorRoute(opts, operatorRead(opts.Operator, route.kind, route.param)))
	}
	mux.Handle("GET /v1/admin/audit/export", requireOperator(opts, operatorAuditExport(opts)))
	mux.Handle("GET /v1/admin/reporting", operatorRoute(opts, operatorReporting(opts)))
	mux.Handle("GET /v1/admin/status", operatorRoute(opts, operatorStatus(opts)))
}
func operatorRead(service *operator.Service, kind, param string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		limit := 50
		if raw := r.URL.Query().Get("limit"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > 100 {
				writeError(w, r, 400, "invalid_request", "Limit must be between 1 and 100.")
				return
			}
			limit = n
		}
		target := r.PathValue(param)
		if keys, ok := operatorListFilters[kind]; ok {
			target = operatorFilterTarget(r.URL.Query(), keys)
		}
		if kind == "workspaces" || kind == "billing_operations" || kind == "control_operations" || kind == "ip_blocks" {
			target = r.URL.Query().Get("state")
		}
		if kind == "infrastructure" {
			target = r.URL.Query().Get("kind")
			if target == "" {
				target = "host"
			}
		}
		if kind == "traffic" || kind == "traffic_nodes" {
			target = r.URL.Query().Get("period")
			if kind == "traffic_nodes" {
				target += ":" + r.URL.Query().Get("kind")
			}
		}
		result, err := service.Read(r.Context(), p.User, kind, target, r.URL.Query().Get("after"), limit)
		if err != nil {
			writeOperatorReadError(w, r, err)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: result})
	})
}

// Filters each list accepts; the service validates the values.
var operatorListFilters = map[string][]string{
	"accounts":      {"q", "status"},
	"teams":         {"q", "suspended"},
	"machines":      {"q", "account", "team", "state", "platform", "stale", "deleted"},
	"fleet_offline": {"q", "bucket", "platform", "version"},
	"audit":         {"by", "actor", "action", "about", "result", "since", "until"},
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
func operatorReporting(opts Options) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dropped := uint64(0)
		if opts.SupportReports != nil {
			dropped = opts.SupportReports.Dropped()
		}
		state := "disabled"
		if opts.Config.Reporting.Enabled {
			state = "enabled_unconfirmed"
		}
		writeJSON(w, 200, SuccessResponse{Data: map[string]any{"observed_at": time.Now().UTC(), "component": "paperboat-server", "reporting": state, "release": opts.Config.Reporting.Release, "release_configured": opts.Config.Reporting.Release != "", "issue_links_configured": opts.Config.Reporting.IssueURL != "", "dropped_records_process": dropped, "retention_days": 7, "delivery": "unverified", "source_maps": "not_observed_by_server", "other_components": "not_observed_by_server", "admin_api": opts.OperatorReporting.Status(), "signals": opts.SupportReports.SignalStatus()}})
	})
}

func registerOperatorMutations(mux *http.ServeMux, opts Options) {
	if opts.OperatorActions != nil {
		for _, route := range []struct{ pattern, kind, param string }{
			{"POST /v1/admin/accounts/{account_id}/ban", "account_ban", "account_id"},
			{"POST /v1/admin/accounts/{account_id}/unban", "account_unban", "account_id"},
			{"POST /v1/admin/accounts/{account_id}/sessions/revoke", "account_sessions_revoke", "account_id"},
			{"POST /v1/admin/billing/workspaces/{workspace_id}/grant", "plan_grant", "workspace_id"},
			{"POST /v1/admin/billing/workspaces/{workspace_id}/revoke", "plan_revoke", "workspace_id"},
			{"POST /v1/admin/billing/workspaces/{workspace_id}/entitlements", "entitlement_grant", "workspace_id"},
			{"POST /v1/admin/billing/workspaces/{workspace_id}/entitlements/revoke", "entitlement_revoke", "workspace_id"},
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
			mux.Handle(route.pattern, operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var input operatoractions.Input
				if !decodeStrictJSON(w, r, &input) {
					return
				}
				p, _ := principalFromContext(r.Context())
				target := r.PathValue(route.param)
				if route.param == "" {
					target = r.Header.Get("Operator-Target") // a fixed-target route: the guard checked it against the policy
				}
				result, err := opts.OperatorActions.Execute(r.Context(), p.User.ID, r.Header.Get("Idempotency-Key"), route.kind, target, r.Header.Get("Operator-Reason"), input)
				if operatorMutationError(w, r, err) {
					return
				}
				writeJSON(w, 200, SuccessResponse{Data: result})
			})))
		}
	}
	if opts.AbuseReports != nil {
		mux.Handle("GET /v1/admin/abuse-reports", operatorRoute(opts, abuseReportList(opts.AbuseReports)))
		mux.Handle("POST /v1/admin/abuse-reports/{report_id}/triage", operatorRoute(opts, abuseReportTriage(opts.AbuseReports)))
	}
	if opts.OperatorBilling != nil {
		mux.Handle("GET /v1/admin/billing/products", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := principalFromContext(r.Context())
			limit := 50
			if raw := r.URL.Query().Get("limit"); raw != "" {
				var err error
				limit, err = strconv.Atoi(raw)
				if err != nil || limit < 1 || limit > 100 {
					writeError(w, r, 400, "invalid_request", "Limit must be between 1 and 100.")
					return
				}
			}
			result, err := opts.OperatorBilling.ListProducts(r.Context(), p.User.ID, r.URL.Query().Get("after"), limit)
			if operatorMutationError(w, r, err) {
				return
			}
			writeJSON(w, 200, SuccessResponse{Data: result})
		})))
		mux.Handle("PUT /v1/admin/billing/products/{code}", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var input billing.ProductInput
			if !decodeStrictJSON(w, r, &input) {
				return
			}
			p, _ := principalFromContext(r.Context())
			result, err := opts.OperatorBilling.PutProduct(r.Context(), p.User.ID, r.Header.Get("Idempotency-Key"), r.PathValue("code"), r.Header.Get("Operator-Reason"), input)
			if operatorMutationError(w, r, err) {
				return
			}
			writeJSON(w, 200, SuccessResponse{Data: result})
		})))
		mux.Handle("GET /v1/admin/config/billing", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := principalFromContext(r.Context())
			result, err := opts.OperatorBilling.Policy(r.Context(), p.User.ID)
			if operatorMutationError(w, r, err) {
				return
			}
			writeJSON(w, 200, SuccessResponse{Data: result})
		})))
		mux.Handle("PUT /v1/admin/config/billing", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var input billing.OperatorPolicy
			if !decodeStrictJSON(w, r, &input) {
				return
			}
			p, _ := principalFromContext(r.Context())
			result, err := opts.OperatorBilling.PutPolicy(r.Context(), p.User.ID, r.Header.Get("Idempotency-Key"), r.Header.Get("Operator-Reason"), input)
			if operatorMutationError(w, r, err) {
				return
			}
			writeJSON(w, 200, SuccessResponse{Data: result})
		})))
	}
}
func operatorMutationError(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	var limit *planlimits.LimitError // enabling a tunnel again past its workspace's plan
	switch {
	case errors.As(err, &limit):
		writeError(w, r, 409, limit.Code(), planLimitMessage(limit))
	case expectedHTTPErrorOnly(err, operatoractions.ErrForbidden, billing.ErrOperatorBillingForbidden):
		writeError(w, r, 403, "forbidden", "This staff role cannot perform this action.")
	case expectedHTTPErrorOnly(err, operatoractions.ErrInvalid, billing.ErrOperatorBillingInvalid):
		writeError(w, r, 400, "invalid_request", "Use the documented fields and current target revision.")
	case expectedHTTPErrorOnly(err, operatoractions.ErrNotFound, billing.ErrOperatorBillingNotFound):
		writeError(w, r, 404, "not_found", "The target was not found.")
	case expectedHTTPErrorOnly(err, operatoractions.ErrConflict, billing.ErrOperatorBillingConflict):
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
		mailMode := "normal"
		if opts.Config.Mail.RecordOnly {
			mailMode = "record_only"
		}
		writeJSON(w, 200, SuccessResponse{Data: map[string]any{"observed_at": time.Now().UTC(), "build": map[string]string{"version": buildinfo.Version, "commit": buildinfo.Commit}, "readiness": readiness, "dimensions": dimensions, "providers": map[string]any{"workos_configured": opts.Config.Secrets.WorkOSClientID != "" && opts.Config.Secrets.WorkOSAPIKey != "", "stripe_configured": opts.Config.Secrets.StripeAPIKey != "", "github_configured": opts.Config.Secrets.GitHubClientID != "", "live_availability": "not_probed"}, "configuration": map[string]any{"host_offline_after_seconds": opts.Config.UserMachines.OfflineAfter.Seconds(), "request_timeout_seconds": opts.Config.HTTP.RequestTimeout.Seconds(), "billing_policy": "/v1/admin/config/billing", "deployment_settings": "managed_by_deployment", "mail_mode": mailMode}}})
	})
}

// releaseMetadataHealth is the Overview item for signed release metadata: failed once a role has expired or cannot be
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
		default:
			writeError(w, r, http.StatusServiceUnavailable, "operator_unavailable", "The mail could not be requeued. Try again later.", err)
		}
	})
}
