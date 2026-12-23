package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/health"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	sharedmetrics "github.com/pinksaucepasta/paperboat/shared/metrics"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"

	"github.com/pinksaucepasta/paperboat/server/internal/flowlog"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/recipes"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"

	"github.com/pinksaucepasta/paperboat/server/internal/abusereports"
	"github.com/pinksaucepasta/paperboat/server/internal/accessrules"
	"github.com/pinksaucepasta/paperboat/server/internal/accountdeletion"
	"github.com/pinksaucepasta/paperboat/server/internal/accountprefs"
	"github.com/pinksaucepasta/paperboat/server/internal/activity"
	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/auditstream"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/billing"
	"github.com/pinksaucepasta/paperboat/server/internal/browserterminal"
	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/customernotices"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/diagnosticuploads"
	"github.com/pinksaucepasta/paperboat/server/internal/environment"
	"github.com/pinksaucepasta/paperboat/server/internal/favorites"
	pbgithub "github.com/pinksaucepasta/paperboat/server/internal/github"
	"github.com/pinksaucepasta/paperboat/server/internal/hosthealth"
	"github.com/pinksaucepasta/paperboat/server/internal/lazyaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/server/internal/metering"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/nativeprivateaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/operator"
	"github.com/pinksaucepasta/paperboat/server/internal/operatoractions"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorinfra"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorreporting"
	"github.com/pinksaucepasta/paperboat/server/internal/peeridentity"
	"github.com/pinksaucepasta/paperboat/server/internal/peersessions"
	"github.com/pinksaucepasta/paperboat/server/internal/posthogquery"
	"github.com/pinksaucepasta/paperboat/server/internal/previewdomain"
	"github.com/pinksaucepasta/paperboat/server/internal/privateaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/recordings"
	"github.com/pinksaucepasta/paperboat/server/internal/releaseauthority"
	"github.com/pinksaucepasta/paperboat/server/internal/resourceusage"
	"github.com/pinksaucepasta/paperboat/server/internal/revenue"
	"github.com/pinksaucepasta/paperboat/server/internal/servernodes"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
	"github.com/pinksaucepasta/paperboat/server/internal/teamidentity"
	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
	"github.com/pinksaucepasta/paperboat/server/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/server/internal/testfixtures"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/recording"
)

type ReadinessChecker interface {
	Ready(context.Context) error
}

// ErrNotReady marks a readiness answer that is expected, not a failure: the server is warming up or draining.
// The probe gets its 503 and nothing is reported (2026-11-12: the warm-up's readyz 503s were captured as three
// http_health support reports and the deploy gate refused the release).
var ErrNotReady = errors.New("server is not ready")

type Options struct {
	Activity           *activity.Service
	Flows              *flowlog.Reader
	TeamIdentity       *teamidentity.Service
	AuditStreams       *auditstream.Service
	Recordings         *recordings.Service
	TeamBuckets        *teambucket.Service
	ClientUpdatePolicy ClientUpdatePolicyAPI
	// NodeUpdatePolicies is the update floor of each node component: "pbh", "edge", "relay".
	NodeUpdatePolicies     map[string]ClientUpdatePolicyAPI
	OperatorInfrastructure *operatorinfra.Service
	ServerNodes            *servernodes.Enroller
	// Database serves replica-safe reads and the commit position of writes (commit_position.go).
	Database          *db.DB
	HostHealth        *hosthealth.Service
	TestFixtures      *testfixtures.Service
	OperatorReporting *operatorreporting.Service
	OperatorAnalytics *posthogquery.Service
	OperatorMoney     *revenue.Service
	OperatorHealth    *health.HealthTracker
	OperatorActions   *operatoractions.Service
	AbuseReports      *abusereports.Service
	IPRules           *accessrules.Store
	OperatorBilling   *billing.OperatorService
	Operator          *operator.Service
	OperatorAuth      *operatorauth.Service
	OperatorAudit     operatorAudit
	SupportReports    *supportreport.Service
	Selfhost          *SelfhostHandlers
	BrowserAccess     *BrowserAccessHandlers
	Inspector         *InspectorHandlers
	Teams             teamAPI
	Policy            policyAPI
	TeamInbox         *teaminbox.Service
	Config            config.Config
	Logger            *slog.Logger
	ReadinessChecker  ReadinessChecker
	Auth              *auth.Service
	// MCPVerifier and MCPAuthorizer turn on the hosted MCP endpoint (/v1/mcp, mcp_handlers.go).
	MCPVerifier   MCPTokenVerifier
	MCPAuthorizer MCPAuthorizer
	// MCPAgents serves the person's side of it: connected agents, write grants, approvals, and the tool-call audit.
	MCPAgents                MCPAgents
	DeviceAuth               *auth.DeviceService
	WorkspaceBilling         *billing.WorkspaceService
	WorkspaceBillingRecovery *billing.WorkspaceRecoveryService
	GitHub                   *pbgithub.Service
	EnvironmentVariables     *environment.Service
	MeteringRepo             *metering.RuntimeRepository
	RuntimeIdentity          *controlplane.EnrollmentService
	Machines                 *usermachines.Service
	Inbox                    InboxAPI
	MachineTunnels           MachineTunnelCreator
	Workspaces               *workspace.Service
	BrowserTerminal          *browserterminal.Gateway
	MintKeys                 *mint.Provider
	EdgeControl              http.Handler
	EdgeControlAdmin         *controlplane.EdgeService
	StatusNodesToken         string
	HealthReportToken        string
	Enrollment               *controlplane.EnrollmentService
	ConfigAssignments        *controlplane.ConfigAssignmentService
	ConfigCredentials        *controlplane.ConfigCredentialService
	ConfigLeases             *controlplane.ConfigLeaseService
	ConfigStatuses           *controlplane.ConfigStatusService
	ConfigRepositoryAccess   *controlplane.ConfigRepositoryAccessService
	ConfigRuntime            *controlplane.ConfigRuntimeService
	ConfigConflicts          *controlplane.ConfigConflictService
	Favorites                *favorites.Service
	APITokens                *apitokens.Service
	Recipes                  *recipes.Service
	AccountDeletion          *accountdeletion.Service
	AccountPreferences       *accountprefs.Service
	Announcements            *announcements.Service
	CustomerNotices          *customernotices.Service
	ControlDiagnostics       *controlplane.DiagnosticsService
	OperationRecovery        *controlplane.OperationRecoveryService
	PeerIdentity             *peeridentity.Service
	PeerNetwork              *peersessions.NetworkService
	ResourceUsage            *resourceusage.Service
	FlowLog                  *flowlog.Service
	NativePrivateAccess      *nativeprivateaccess.Service
	MachineServices          *machineservices.Service
	MachineLatency           machineLatencyService
	ManagedSSH               *managedssh.Service
	BreakGlass               BreakGlassAPI
	DiagnosticUploads        *diagnosticuploads.Service
	OverrideHandler          http.Handler
	ReleaseFiles             http.Handler
	ReleaseAuthority         *releaseauthority.Service
	PreviewTunnelAPI         PreviewTunnelAPI
	PreviewLeases            PreviewLeaseAPI
	LazyPolicies             LazyPolicyAPI
	LazyActivation           *lazyaccess.Activator
	PreviewDomains           previewdomain.API
	Tunnels                  tunnelv1.API
	TunnelResources          tunnelv1.ResourceAPI
	Domains                  *workspacedomain.Service
	PreviewLogs              tunnelv1.PreviewLogAPI
	RuntimeCarrierAttachment http.Handler
	// PrivateAccessAuthorize and PrivateAccessGrant are edge-only handlers.
	// Both first authenticate the edge node/process epoch, then verify the
	// renewable user/machine identity against the current private route.
	PrivateAccessAuthorize http.Handler
	PrivateAccessGrant     http.Handler
	PrivateAccessRoutes    http.Handler
	MachineEvents          http.Handler
	MachineEventWaiter     machineEventWaiter
	AccountEventWaiter     accountEventWaiter
	InventoryEventWaiter   inventoryEventWaiter
	MachineEventSigning    MachineEventSigning
	TelemetryHTTP          *telemetry.HTTPObserver
	TelemetryMetrics       *sharedmetrics.Metrics
	// TelemetryRouteMetrics is the per-route-template registry of TelemetryHTTP (HTTPObserver.Routes), listed by /metrics.
	TelemetryRouteMetrics *sharedmetrics.Metrics
	TelemetryDiagnostics  *telemetry.Diagnostics
}

// tunnelMachineAuth mirrors the preview machine-auth boundary: machine
// requests reach the handler for exact proof verification, while ordinary
// browser and client-session requests retain bearer scope and CSRF checks.
func tunnelMachineAuth(user *auth.Service, machines *auth.DeviceService, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tunnelMachineHeadersPresent(r) {
			next.ServeHTTP(w, r)
			return
		}
		requireAnyAuth(user, machines, requireScope("tunnels:write", requireCSRF(user, next))).ServeHTTP(w, r)
	})
}

func NewRouter(opts Options) http.Handler {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	var peerNet *peerNetworkShedder
	if opts.PeerNetwork != nil {
		peerNet = shedPeerNetwork(opts.PeerNetwork, opts.Config.RateLimits.PeerNetworkConfigMaxInflight)
	}
	var handler http.Handler
	var routes *http.ServeMux
	if opts.OverrideHandler != nil {
		handler = opts.OverrideHandler
	} else {
		mux := http.NewServeMux()
		if opts.Workspaces != nil && opts.Auth != nil && opts.DeviceAuth != nil {
			mux.Handle("GET /v1/workspaces", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("account:read", requireWorkspaceSelection(opts.Workspaces, workspacesList(opts.Workspaces)))))
		}
		if opts.ClientUpdatePolicy != nil {
			mux.HandleFunc("GET /v1/client/update-policy", clientUpdatePolicyGet(opts.ClientUpdatePolicy))
			if opts.OperatorAuth != nil {
				mux.Handle("GET /v1/admin/client-update-policy", operatorRoute(opts, componentUpdatePolicy(opts, adminClientUpdatePolicyGet)))
				mux.Handle("PUT /v1/admin/client-update-policy", operatorRoute(opts, componentUpdatePolicy(opts, clientUpdatePolicyPut)))
			}
		}
		if opts.ManagedSSH != nil && opts.OperatorAuth != nil {
			mux.Handle("POST /v1/admin/managed-ssh/accounts/{account_id}/rotate-user-ca", operatorRoute(opts, managedSSHRotateUserCA(opts.ManagedSSH)))
		}
		if opts.BreakGlass != nil && opts.OperatorAuth != nil {
			mux.Handle("GET /v1/admin/breakglass/preview", operatorRoute(opts, breakGlassPreview(opts.BreakGlass)))
			mux.Handle("POST /v1/admin/breakglass/runs", operatorRoute(opts, breakGlassStart(opts.BreakGlass)))
			mux.Handle("GET /v1/admin/breakglass/runs/{run_id}", operatorRoute(opts, breakGlassGet(opts.BreakGlass)))
			mux.Handle("POST /v1/admin/breakglass/runs/{run_id}/cancel", operatorRoute(opts, breakGlassCancel(opts.BreakGlass)))
		}
		registerOperatorRoutes(mux, opts)
		registerOperatorAuthentication(mux, opts)
		mux.HandleFunc("GET /healthz", healthz)
		mux.HandleFunc("GET /v1/server-version", serverVersion)
		mux.HandleFunc("GET /v1/client-caps", clientCaps)
		if opts.ReleaseFiles != nil {
			mux.HandleFunc("GET /selfhost/address", selfhostAddress)
			mux.Handle("GET /tuf/{path...}", tufRepository("/tuf", opts.ReleaseFiles))
			mux.Handle("GET /helper-releases/tuf/{path...}", tufRepository("/helper-releases/tuf", opts.ReleaseFiles))
		}
		mux.HandleFunc("GET /readyz", ready(opts.ReadinessChecker))
		mux.HandleFunc("GET /v1/client-configuration", clientConfiguration(opts.Config))
		mux.HandleFunc("GET /v1/schemas/{name}", fileSchema)
		mux.Handle("GET /metrics", metrics(opts.ControlDiagnostics, opts.TelemetryMetrics, opts.TelemetryRouteMetrics))
		mux.Handle(telemetryDiagnosticsPath, telemetryDiagnostics(opts.TelemetryDiagnostics))
		if opts.MintKeys != nil {
			mux.Handle("GET /.well-known/jwks.json", opts.MintKeys)
		}
		if opts.PreviewTunnelAPI != nil && opts.Auth != nil && opts.DeviceAuth != nil {
			mux.Handle("GET /v1/operations/{operation_id}", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("operations:read", previewTunnelOperationGet(opts.PreviewTunnelAPI))))
			mux.Handle("DELETE /v1/operations/{operation_id}", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("operations:write", requireCSRF(opts.Auth, previewTunnelOperationCancel(opts.PreviewTunnelAPI)))))
		}
		if opts.PreviewLeases != nil && opts.PreviewTunnelAPI != nil && opts.Auth != nil && opts.DeviceAuth != nil {
			previewRead := func(next http.Handler) http.Handler {
				return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("previews:read", next))
			}
			previewWrite := func(next http.Handler) http.Handler {
				return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("previews:write", requireCSRF(opts.Auth, next)))
			}
			if opts.LazyPolicies != nil {
				registerLazyPolicyRoutes(mux, opts.LazyPolicies, previewRead, previewWrite)
			}
			previewMutation := func(next http.Handler) http.Handler {
				return previewLeaseMutationAuth(opts.Auth, opts.DeviceAuth, opts.RuntimeIdentity, next)
			}
			mux.Handle("POST /v1/previews", previewLeaseCreateAuth(opts.Auth, opts.DeviceAuth, opts.RuntimeIdentity, previewLeaseCreate(opts.PreviewLeases, opts.RuntimeIdentity)))
			mux.Handle("GET /v1/previews", previewRead(requireWorkspaceSelection(opts.Workspaces, previewLeaseList(opts.PreviewLeases))))
			mux.Handle("GET /v1/previews/{preview_id}", previewRead(previewLeaseGet(opts.PreviewLeases)))
			mux.Handle("PATCH /v1/previews/{preview_id}", previewWrite(previewLeaseSetAccess(opts.PreviewLeases)))
			mux.Handle("DELETE /v1/previews/{preview_id}", previewMutation(previewLeaseStop(opts.PreviewLeases, opts.RuntimeIdentity)))
			mux.Handle("POST /v1/previews/{preview_id}/lease/renew", previewMutation(previewLeaseRenew(opts.PreviewLeases, opts.RuntimeIdentity)))
			mux.Handle("POST /v1/preview-lease-renewals", previewMutation(previewLeaseRenewBatch(opts.PreviewLeases, opts.RuntimeIdentity)))
			mux.Handle("GET /v1/previews/{preview_id}/events", previewRead(previewTunnelEvents(opts.PreviewTunnelAPI, "preview_lease", "preview_id")))
			if opts.IPRules != nil {
				mux.Handle("GET /v1/previews/{preview_id}/ip-rules", previewRead(ipRules(opts.IPRules, "preview", "preview_id", false)))
				mux.Handle("PUT /v1/previews/{preview_id}/ip-rules", previewWrite(ipRules(opts.IPRules, "preview", "preview_id", true)))
			}
			if opts.PreviewLogs != nil {
				mux.Handle("GET /v1/previews/{preview_id}/logs", previewRead(tunnelResourcePreviewLogs(opts.PreviewLogs)))
			}
			if opts.PreviewDomains != nil {
				mux.Handle("POST /v1/previews/{preview_id}/domains", previewWrite(PreviewDomainCreate(opts.PreviewDomains)))
				mux.Handle("GET /v1/previews/{preview_id}/domains", previewRead(PreviewDomainList(opts.PreviewDomains)))
				mux.Handle("GET /v1/previews/{preview_id}/domains/{domain_id}", previewRead(PreviewDomainGet(opts.PreviewDomains)))
				mux.Handle("DELETE /v1/previews/{preview_id}/domains/{domain_id}", previewWrite(PreviewDomainDelete(opts.PreviewDomains)))
			}
		}
		if opts.PreviewLeases != nil && opts.RuntimeIdentity != nil {
			if readiness, ok := opts.PreviewLeases.(PreviewReadinessReadAPI); ok {
				mux.Handle("GET /v1/previews/{preview_id}/readiness", previewLeaseReadinessGet(readiness, opts.RuntimeIdentity))
			}
			if readiness, ok := opts.PreviewLeases.(PreviewReadinessAPI); ok {
				// Readiness is deliberately machine-auth-only. Browser sessions and
				// CLI client-session bearers may observe a preview, but only a
				// renewable signed machine identity can complete the host-owned CAS.
				mux.Handle("POST /v1/previews/{preview_id}/readiness", previewLeaseReadiness(readiness, opts.RuntimeIdentity))
			}
		}
		if opts.EdgeControlAdmin != nil && opts.Auth != nil && opts.DeviceAuth != nil {
			mux.Handle("GET /v1/edges", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("tunnels:read", hostedEdgeList(opts.EdgeControlAdmin))))
			mux.Handle("GET /v1/relays", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:read", hostedRelayList(opts.EdgeControlAdmin))))
		}
		if opts.Tunnels != nil && opts.PreviewTunnelAPI != nil && opts.Auth != nil && opts.DeviceAuth != nil {
			tunnelRead := func(next http.Handler) http.Handler {
				return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("tunnels:read", next))
			}
			tunnelWrite := func(next http.Handler) http.Handler {
				return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("tunnels:write", requireCSRF(opts.Auth, next)))
			}
			// Creation is host-only; patch, pause, resume and delete also accept the host
			// that created the tunnel. A production host (and a recipe machine) has a
			// renewable machine-control credential, not a DeviceService client session,
			// so the handler verifies its exact machine proof before constructing the
			// host actor.
			machine := func(next http.Handler) http.Handler { return tunnelMachineAuth(opts.Auth, opts.DeviceAuth, next) }
			addressLimiter := ratelimit.New(opts.Config.RateLimits.TunnelAddressPerMinute, opts.Config.RateLimits.TunnelAddressBurst, opts.Config.RateLimits.MaxClients)
			mux.Handle("POST /v1/tunnels", machine(tunnelCreate(opts.Tunnels, opts.Enrollment, addressLimiter)))
			if opts.MachineTunnels != nil {
				// The console asks one of the person's machines to create the tunnel; the machine does it with its own proof.
				allowed := func(ctx context.Context, account string) (workspace.Scope, bool, error) {
					return ValidateWorkspaceSelection(ctx, opts.Workspaces, account)
				}
				create := machineTunnelCreate(opts.MachineTunnels, opts.Tunnels, allowed)
				mux.Handle("POST /v1/machines/{machine_id}/tunnels", mcpOrElse("tunnels:write", create, requireBrowserSession(opts.Auth, requireCSRF(opts.Auth, create))))
			}
			mux.Handle("POST /v1/previews/{preview_id}/make-permanent", tunnelWrite(requireScope("previews:write", previewMakePermanent(opts.Tunnels))))
			mux.Handle("GET /v1/tunnels", tunnelRead(requireWorkspaceSelection(opts.Workspaces, tunnelList(opts.Tunnels))))
			if opts.PreviewLeases != nil {
				mux.Handle("GET /v1/publications", tunnelRead(requireScope("previews:read", requireWorkspaceSelection(opts.Workspaces, publicationList(opts.Tunnels, opts.PreviewLeases)))))
			}
			if opts.Domains != nil {
				// Workspace domains: tunnel and preview hostnames live under them, so reads need both read scopes.
				domainRead := func(action string) http.Handler {
					return tunnelRead(requireScope("previews:read", requireWorkspaceSelection(opts.Workspaces, workspaceDomainHandler(opts.Domains, action))))
				}
				domainWrite := func(action string) http.Handler {
					return tunnelWrite(requireWorkspaceSelection(opts.Workspaces, workspaceDomainHandler(opts.Domains, action)))
				}
				mux.Handle("GET /v1/domains", domainRead("list"))
				mux.Handle("POST /v1/domains", domainWrite("add"))
				mux.Handle("GET /v1/domains/{domain_id}", domainRead("get"))
				mux.Handle("POST /v1/domains/{domain_id}/check", domainWrite("check"))
				mux.Handle("DELETE /v1/domains/{domain_id}", domainWrite("remove"))
			}
			mux.Handle("GET /v1/tunnels/{tunnel_id}", tunnelRead(tunnelGet(opts.Tunnels)))
			mux.Handle("PATCH /v1/tunnels/{tunnel_id}", machine(tunnelPatch(opts.Tunnels, opts.Enrollment, addressLimiter)))
			mux.Handle("GET /v1/tunnels/subdomain-availability", tunnelWrite(requireWorkspaceSelection(opts.Workspaces, tunnelSubdomainAvailability(opts.Tunnels, addressLimiter))))
			mux.Handle("GET /v1/tunnels/{tunnel_id}/subdomain-availability", tunnelWrite(tunnelSubdomainAvailability(opts.Tunnels, addressLimiter)))
			mux.Handle("DELETE /v1/tunnels/{tunnel_id}", machine(tunnelDelete(opts.Tunnels, opts.Enrollment)))
			mux.Handle("POST /v1/tunnels/{tunnel_id}/pause", machine(tunnelPause(opts.Tunnels, opts.Enrollment)))
			mux.Handle("POST /v1/tunnels/{tunnel_id}/resume", machine(tunnelResume(opts.Tunnels, opts.Enrollment)))
			mux.Handle("GET /v1/tunnels/{tunnel_id}/status", tunnelRead(tunnelStatus(opts.Tunnels)))
			if opts.IPRules != nil {
				mux.Handle("GET /v1/tunnels/{tunnel_id}/ip-rules", tunnelRead(ipRules(opts.IPRules, "tunnel", "tunnel_id", false)))
				mux.Handle("PUT /v1/tunnels/{tunnel_id}/ip-rules", tunnelWrite(ipRules(opts.IPRules, "tunnel", "tunnel_id", true)))
			}
			mux.Handle("GET /v1/tunnels/{tunnel_id}/events", tunnelRead(previewTunnelEvents(opts.PreviewTunnelAPI, "tunnel", "tunnel_id")))
			if opts.TunnelResources != nil {
				mux.Handle("POST /v1/tunnels/{tunnel_id}/routes", tunnelWrite(tunnelResourceRouteCreate(opts.TunnelResources)))
				mux.Handle("GET /v1/tunnels/{tunnel_id}/routes", tunnelRead(tunnelResourceRouteList(opts.TunnelResources)))
				mux.Handle("GET /v1/tunnels/{tunnel_id}/routes/{route_id}", tunnelRead(tunnelResourceRouteGet(opts.TunnelResources)))
				mux.Handle("PATCH /v1/tunnels/{tunnel_id}/routes/{route_id}", tunnelWrite(tunnelResourceRoutePatch(opts.TunnelResources)))
				mux.Handle("DELETE /v1/tunnels/{tunnel_id}/routes/{route_id}", tunnelWrite(tunnelResourceRouteDelete(opts.TunnelResources)))
				mux.Handle("POST /v1/tunnels/{tunnel_id}/domains", tunnelWrite(tunnelResourceDomainCreate(opts.TunnelResources)))
				mux.Handle("GET /v1/tunnels/{tunnel_id}/domains", tunnelRead(tunnelResourceDomainList(opts.TunnelResources)))
				mux.Handle("GET /v1/tunnels/{tunnel_id}/domains/{domain_id}", tunnelRead(tunnelResourceDomainGet(opts.TunnelResources)))
				mux.Handle("DELETE /v1/tunnels/{tunnel_id}/domains/{domain_id}", tunnelWrite(tunnelResourceDomainDelete(opts.TunnelResources)))
				mux.Handle("GET /v1/tunnels/{tunnel_id}/logs", tunnelRead(tunnelResourceTunnelLogs(opts.TunnelResources)))
			}
		}
		if opts.MachineEvents != nil {
			mux.Handle("POST "+MachineEventsPath, opts.MachineEvents)
		}
		if opts.Recipes != nil && opts.Enrollment != nil {
			// Machine identity only (no bearer, no recipe session): the machine reads its own recipe.
			mux.Handle("POST /v1/machine-recipe", machineRecipe(opts.Recipes, opts.Enrollment))
		}

		if opts.DiagnosticUploads == nil || opts.DeviceAuth == nil {
			unavailable := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeError(w, r, http.StatusServiceUnavailable, "diagnostic_upload_unavailable", "Diagnostic upload service is temporarily unavailable.")
			})
			mux.Handle("POST /v1/diagnostic-upload-intents", unavailable)
			mux.Handle("POST /v1/diagnostic-upload-intents/{intent_id}/complete", unavailable)
		}
		if opts.RuntimeCarrierAttachment != nil {
			mux.Handle("POST /v1/runtime/carrier-attachment", opts.RuntimeCarrierAttachment)
			mux.Handle("POST /v1/runtime/endpoint-tunnels", opts.RuntimeCarrierAttachment)
			mux.Handle("POST /v1/runtime/endpoint-tunnels/origin-health", opts.RuntimeCarrierAttachment)
			mux.Handle("POST /v1/edge/runtime/carrier-admissions", opts.RuntimeCarrierAttachment)
			mux.Handle("POST /v1/edge/runtime/carrier-observations", opts.RuntimeCarrierAttachment)
			mux.Handle("POST /v1/edge/runtime/endpoint-admissions", opts.RuntimeCarrierAttachment)
			mux.Handle("POST "+nodemesh.HoldersPath, opts.RuntimeCarrierAttachment)
		}
		if opts.PrivateAccessGrant != nil {
			mux.Handle("POST "+privateaccess.GrantPath, opts.PrivateAccessGrant)
		}
		if opts.PrivateAccessAuthorize != nil {
			mux.Handle("POST "+privateaccess.AuthorizePath, opts.PrivateAccessAuthorize)
		}
		if opts.PrivateAccessRoutes != nil {
			mux.Handle("POST "+privateaccess.MachineRoutesPath, opts.PrivateAccessRoutes)
			mux.Handle("POST "+privateaccess.EdgeAdmissionsPath, opts.PrivateAccessRoutes)
		}
		if opts.Activity != nil {
			mux.Handle("GET /v1/activity", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("account:read", activityGet(opts.Activity))))
			mux.Handle("GET /v1/activity/export", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("account:read", activityExport(opts.Activity))))
		}
		if opts.Flows != nil {
			mux.Handle("GET /v1/flows", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("account:read", flowsGet(opts.Flows))))
			mux.Handle("GET /v1/flows/export", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("account:read", flowsExport(opts.Flows))))
		}

		if opts.TeamInbox != nil && opts.RuntimeIdentity != nil {
			registerStoredMachineRoutes(mux, opts.RuntimeIdentity, opts.TeamInbox)
		}
		if opts.ResourceUsage != nil {
			limits := opts.Config.RateLimits
			mux.HandleFunc("POST /v1/usage/native", resourceUsageNative(opts.RuntimeIdentity, opts.ResourceUsage, ratelimit.New(limits.MachineUsageUploadPerMinute, limits.MachineUsageUploadBurst, limits.MaxClients)))
			if opts.FlowLog != nil {
				mux.HandleFunc("POST "+nativeflow.Path, resourceUsageNativeFlows(opts.RuntimeIdentity, opts.FlowLog, ratelimit.New(limits.MachineUsageUploadPerMinute, limits.MachineUsageUploadBurst, limits.MaxClients)))
			}
			mux.HandleFunc("POST /v1/machines/{id}/audit-backlog", machineAuditBacklog(opts.RuntimeIdentity, opts.Machines))
			mux.HandleFunc("POST /v1/machines/{id}/offline-terminal-sessions", machineOfflineTerminalSession(opts.RuntimeIdentity, opts.Machines))
			if opts.Recordings != nil {
				mux.HandleFunc("GET "+recording.PolicyPath, machineRecordingPolicy(opts.RuntimeIdentity, opts.Recordings))
				registerMachineArchiveRoutes(mux, opts.RuntimeIdentity, opts.Recordings)
			}
			mux.Handle("GET /v1/usage", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("account:read", resourceUsageGet(opts.ResourceUsage))))
		}
		if opts.Selfhost != nil {
			mux.HandleFunc("GET /v1/selfhost/runtime-readiness", opts.Selfhost.RuntimeReadiness)
			mux.HandleFunc("POST /v1/selfhost/port-probe", opts.Selfhost.PortProbe)
			account := http.HandlerFunc(opts.Selfhost.Account)
			read := requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:read", account))
			write := requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:connect", requireCSRF(opts.Auth, account)))
			if opts.Selfhost.Service != nil {
				mux.Handle("GET /v1/edges/pair", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("tunnels:read", requireWorkspaceSelection(opts.Workspaces, edgePairGet(opts.Selfhost.Service)))))
				mux.Handle("GET /v1/regions/own", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("tunnels:read", requireWorkspaceSelection(opts.Workspaces, ownTunnelRegionsGet(opts.Selfhost.Service, opts.Config.Tunnel.BaseDomain)))))
				mux.Handle("PUT /v1/edges/pair", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:connect", requireCSRF(opts.Auth, requireWorkspaceSelection(opts.Workspaces, edgePairPut(opts.Selfhost.Service))))))
			}
			mux.Handle("POST /v1/selfhost/enrollments", write)
			// Regions are console-only: a browser session, never an API token (a token's workspace binding is not checked here).
			regionWrite := requireBrowserSession(opts.Auth, requireCSRF(opts.Auth, account))
			mux.Handle("GET /v1/selfhost/regions", requireBrowserSession(opts.Auth, account))
			mux.Handle("POST /v1/selfhost/regions", regionWrite)
			mux.Handle("PATCH /v1/selfhost/regions/{regionID}", regionWrite)
			mux.Handle("DELETE /v1/selfhost/regions/{regionID}", regionWrite)
			mux.Handle("GET /v1/selfhost/installations", read)
			mux.Handle("GET /v1/selfhost/installations/{installationID}", read)
			mux.Handle("DELETE /v1/selfhost/installations/{installationID}", write)
			mux.Handle("POST /v1/selfhost/installations/{installationID}/verify-ingress", write)
			mux.Handle("POST /v1/selfhost/installations/{installationID}/drain", write)
			mux.Handle("POST /v1/selfhost/installations/{installationID}/resume", write)
			mux.Handle("POST /v1/selfhost/installations/{installationID}/update", write)
			mux.HandleFunc("POST /v1/selfhost/update/check", opts.Selfhost.UpdateCheck)
			mux.HandleFunc("POST /v1/selfhost/update/report", opts.Selfhost.UpdateReport)
			mux.Handle("GET /v1/selfhost/pools/{capability}", read)
			mux.Handle("PUT /v1/selfhost/pools/{capability}", write)
			mux.Handle("GET /v1/selfhost/placements/{resourceKind}/{resourceID}", read)
			mux.Handle("PUT /v1/selfhost/placements/{resourceKind}/{resourceID}", write)
			global := http.HandlerFunc(opts.Selfhost.Global)
			mux.Handle("POST /v1/admin/selfhost/enrollments", operatorRoute(opts, global))
			mux.Handle("POST /v1/admin/selfhost/port-checks", operatorRoute(opts, global))
			mux.Handle("GET /v1/admin/selfhost/installations", operatorRoute(opts, global))
			mux.Handle("GET /v1/admin/selfhost/installations/{installationID}", operatorRoute(opts, global))
			mux.Handle("DELETE /v1/admin/selfhost/installations/{installationID}", operatorRoute(opts, global))
			mux.Handle("POST /v1/admin/selfhost/installations/{installationID}/update", operatorRoute(opts, global))
			mux.Handle("GET /v1/admin/selfhost/install-options", operatorRoute(opts, selfhostInstallOptionsGet(opts.Config, nodeDomain(opts.Selfhost.Service))))
		}
		if opts.EdgeControl != nil {
			mux.Handle("/v1/", opts.EdgeControl)
		}
		if opts.Enrollment != nil {
			mux.HandleFunc("POST /v1/helper-enrollments", helperEnrollmentExchange(opts.Enrollment))
			mux.HandleFunc("POST /v1/helper-identity-renewals", helperIdentityRenew(opts.Enrollment))
			if opts.EdgeControlAdmin != nil {
				mux.HandleFunc("POST /v1/helper-trust/revocations", helperRevocations(opts.EdgeControlAdmin, opts.Enrollment))
			}
			if opts.Machines != nil {
				mux.Handle("POST /v1/machine-installation-failures", helperInstallationFailure(opts.Enrollment, opts.Machines))
				mux.Handle("POST /v1/helper-runtime-policies/resolve", helperRuntimePolicyResolve(opts.Enrollment, opts.Machines))
			}
		}
		if opts.ReleaseAuthority != nil {
			mux.Handle("GET /v1/admin/release-authority/bundles", operatorRoute(opts, releaseAuthorityBundles(opts.ReleaseAuthority)))
			mux.Handle("POST /v1/admin/release-authority/bundles", operatorRoute(opts, releaseAuthorityBundleImport(opts.ReleaseAuthority)))
			mux.Handle("GET /v1/admin/release-authority/requests", operatorRoute(opts, releaseAuthorityRequests(opts.ReleaseAuthority)))
			mux.Handle("POST /v1/admin/release-authority/requests", operatorRoute(opts, releaseAuthorityRequestCreate(opts.ReleaseAuthority)))
		} else {
			// Unregistered, these fell through to the edge handler and answered a misleading 401.
			notConfigured := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeError(w, r, 503, "release_authority_not_configured", "Release authority has not been configured on this server.")
			})
			for _, route := range []string{"GET /v1/admin/release-authority/bundles", "POST /v1/admin/release-authority/bundles", "GET /v1/admin/release-authority/requests", "POST /v1/admin/release-authority/requests"} {
				mux.Handle(route, operatorRoute(opts, notConfigured))
			}
		}
		if opts.ConfigCredentials != nil {
			mux.HandleFunc("POST /v1/config/credentials", configCredentialIssue(opts.ConfigCredentials))
		}
		if opts.ConfigLeases != nil {
			mux.HandleFunc("POST /v1/config/leases/acquire", configLeaseAcquire(opts.ConfigLeases))
			mux.HandleFunc("POST /v1/config/leases/renew", configLeaseRenew(opts.ConfigLeases))
			mux.HandleFunc("POST /v1/config/leases/release", configLeaseRelease(opts.ConfigLeases))
		}
		if opts.ConfigStatuses != nil {
			mux.HandleFunc("POST /v1/config/status", configStatusRecord(opts.ConfigStatuses, opts.Logger))
		}
		if opts.ConfigRepositoryAccess != nil {
			mux.HandleFunc("POST /v1/config/repository-access", configRepositoryAccessIssue(opts.ConfigRepositoryAccess))
		}
		if opts.ConfigRuntime != nil {
			mux.HandleFunc("POST /v1/config/runtime", configRuntimeGet(opts.ConfigRuntime))
		}
		if opts.ConfigConflicts != nil {
			mux.HandleFunc("POST /v1/config/conflict-resolutions/pending", configConflictPending(opts.ConfigConflicts))
			mux.HandleFunc("POST /v1/config/conflict-resolutions/acknowledge", configConflictAcknowledge(opts.ConfigConflicts))
		}
		if opts.Auth != nil {
			registerAuthRoutes(mux, opts)
			if opts.PeerIdentity != nil && opts.DeviceAuth != nil {
				peerRead := func(next http.Handler) http.Handler {
					return requireBearerAuth(opts.DeviceAuth, requireScope("machines:read", next))
				}
				peerWrite := func(next http.Handler) http.Handler {
					return requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", next))
				}
				mux.Handle("GET /v1/e2ee/root", peerRead(e2eeRootGet(opts.PeerIdentity)))
				mux.Handle("GET /v1/peer-keys", peerRead(transportKeysGet(opts.PeerIdentity)))
				mux.Handle("GET /v1/e2ee/pending-endpoints", peerRead(pendingEndpoints(opts.PeerIdentity)))
				mux.Handle("POST /v1/e2ee/endpoint-requests", peerWrite(cliEndpointRequest(opts.PeerIdentity)))
				mux.Handle("POST /v1/e2ee/bootstrap", peerWrite(e2eeBootstrap(opts.PeerIdentity)))
				mux.Handle("GET /v1/endpoints/{endpoint_id}/certificates/{generation}", peerRead(endpointCertificateGet(opts.PeerIdentity)))
				mux.Handle("PUT /v1/endpoints/{endpoint_id}/certificates/{generation}", peerWrite(endpointCertificateRegister(opts.PeerIdentity)))
				mux.Handle("DELETE /v1/endpoints/{endpoint_id}/certificates/{generation}", peerWrite(endpointCertificateRevoke(opts.PeerIdentity)))
			}
			if opts.PeerNetwork != nil && opts.DeviceAuth != nil {
				peerNetworkAuth := func(next http.Handler) http.Handler {
					return requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", next))
				}
				mux.Handle("POST /v1/peer-network/register", peerNetworkAuth(peerNetworkRegister(opts.PeerNetwork)))
				mux.Handle("POST /v1/peer-network/config", peerNetworkAuth(peerNetworkConfig(peerNet)))
			}
			if opts.ManagedSSH != nil && opts.DeviceAuth != nil {
				sshRead := func(next http.Handler) http.Handler {
					return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:read", next))
				}
				sshWrite := func(next http.Handler) http.Handler {
					return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:connect", requireCSRF(opts.Auth, next)))
				}
				cliWrite := func(next http.Handler) http.Handler {
					return requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", next))
				}
				mux.Handle("POST /v1/machines/{machine_id}/ssh-certificate", cliWrite(managedSSHCertificate(opts.ManagedSSH)))
				mux.Handle("PUT /v1/machines/{machine_id}/ssh-target", sshWrite(managedSSHTargetPut(opts.ManagedSSH)))
				mux.Handle("GET /v1/machines/{machine_id}/ssh-target", sshRead(managedSSHTargetGet(opts.ManagedSSH)))
				mux.Handle("GET /v1/machines/{machine_id}/ssh-host-keys", sshRead(managedSSHHostKeysGet(opts.ManagedSSH)))
				mux.Handle("POST /v1/machines/{machine_id}/ssh-host-keys/{set_id}/promote", sshWrite(managedSSHHostKeysPromote(opts.ManagedSSH)))
			}
			if opts.DiagnosticUploads != nil && opts.DeviceAuth != nil {
				diagnosticAuth := func(next http.Handler) http.Handler {
					return requireBearerAuth(opts.DeviceAuth, requireScope("diagnostics:upload", next))
				}
				mux.Handle("POST /v1/diagnostic-upload-intents", diagnosticAuth(diagnosticUploadIntentCreate(opts.DiagnosticUploads,
					ratelimit.NewPerHour(opts.Config.RateLimits.DiagnosticUploadMachinePerHour, opts.Config.RateLimits.DiagnosticUploadMachinePerHour, opts.Config.RateLimits.MaxClients),
					ratelimit.NewPerHour(opts.Config.RateLimits.DiagnosticUploadAccountPerHour, opts.Config.RateLimits.DiagnosticUploadAccountPerHour, opts.Config.RateLimits.MaxClients))))
				mux.Handle("POST /v1/diagnostic-upload-intents/{intent_id}/complete", diagnosticAuth(diagnosticUploadIntentComplete(opts.DiagnosticUploads)))
			}
			if opts.ConfigAssignments != nil {
				configAuth := func(scope string, next http.Handler) http.Handler {
					next = requireWorkspaceSelection(opts.Workspaces, next)
					if opts.DeviceAuth != nil {
						return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope(scope, next))
					}
					return requireAuth(opts.Auth, next)
				}
				if opts.ConfigRepositoryAccess != nil && opts.DeviceAuth != nil {
					mux.Handle("POST /v1/config-repositories/{repository_id}/read-access", requireBearerAuth(opts.DeviceAuth, requireScope("machines:read", configRepositoryReadAccess(opts.ConfigRepositoryAccess, recipeRepositoryReader(opts.Recipes), configRuleReader(opts.ConfigAssignments)))))
				}
				mux.Handle("GET /v1/config-repositories", configAuth("machines:read", configRepositories(opts.ConfigAssignments)))
				mux.Handle("GET /v1/config-repositories/{repository_id}", configAuth("machines:read", configRepositoryGet(opts.ConfigAssignments)))
				mux.Handle("GET /v1/config-repositories/candidates", configAuth("machines:read", configRepositoryCandidates(opts.ConfigAssignments)))
				mux.Handle("POST /v1/config-repositories", configAuth("machines:connect", requireCSRF(opts.Auth, configRepositoryConnect(opts.ConfigAssignments))))
				mux.Handle("DELETE /v1/config-repositories/{repository_id}", configAuth("machines:connect", requireCSRF(opts.Auth, configRepositoryDisconnect(opts.ConfigAssignments))))
				mux.Handle("GET /v1/machines/{machine_id}/config-assignment", configAuth("machines:read", configAssignmentGet(opts.ConfigAssignments)))
				mux.Handle("PUT /v1/machines/{machine_id}/config-assignment", configAuth("machines:connect", requireCSRF(opts.Auth, configAssignmentSet(opts.ConfigAssignments))))
				mux.Handle("GET /v1/machines/{machine_id}/config-rule", configAuth("machines:read", configMachineRule(opts.ConfigAssignments)))
				mux.Handle("GET /v1/machines/{machine_id}/config-assignment/warning", configAuth("machines:read", configWarning(opts.ConfigAssignments)))
				mux.Handle("POST /v1/machines/{machine_id}/config-assignment/consent", configAuth("machines:connect", requireCSRF(opts.Auth, configConsent(opts.ConfigAssignments))))
				mux.Handle("DELETE /v1/machines/{machine_id}/config-assignment/consent", configAuth("machines:connect", requireCSRF(opts.Auth, configConsentRemove(opts.ConfigAssignments))))
				mux.Handle("DELETE /v1/machines/{machine_id}/config-assignment", configAuth("machines:connect", requireCSRF(opts.Auth, configAssignmentClear(opts.ConfigAssignments))))
				mux.Handle("POST /v1/machines/{machine_id}/config-assignment/approve", configAuth("machines:connect", requireCSRF(opts.Auth, configPullRevisionApprove(opts.ConfigAssignments))))
				mux.Handle("GET /v1/teams/{team_id}/config-default", configAuth("machines:read", configTeamDefault(opts.ConfigAssignments)))
				mux.Handle("PUT /v1/teams/{team_id}/config-default", configAuth("machines:connect", requireCSRF(opts.Auth, configTeamDefault(opts.ConfigAssignments))))
				mux.Handle("DELETE /v1/teams/{team_id}/config-default", configAuth("machines:connect", requireCSRF(opts.Auth, configTeamDefault(opts.ConfigAssignments))))
				mux.Handle("GET /v1/config-sync/team-default-adoption", configAuth("machines:read", configTeamDefaultAdoption(opts.ConfigAssignments)))
				mux.Handle("PUT /v1/config-sync/team-default-adoption", configAuth("machines:connect", requireCSRF(opts.Auth, configTeamDefaultAdoption(opts.ConfigAssignments))))
				mux.Handle("DELETE /v1/config-sync/team-default-adoption", configAuth("machines:connect", requireCSRF(opts.Auth, configTeamDefaultAdoption(opts.ConfigAssignments))))
			}
			if opts.Teams != nil {
				secure := func(scope string, next http.Handler) http.Handler {
					if opts.DeviceAuth != nil {
						return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope(scope, next))
					}
					return requireAuth(opts.Auth, next)
				}
				registerTeamRoutes(mux, opts.Teams, func(h http.Handler) http.Handler { return secure("machines:read", h) }, func(h http.Handler) http.Handler { return secure("machines:connect", requireCSRF(opts.Auth, h)) })
				if opts.Policy != nil {
					registerPolicyRoutes(mux, opts.Policy, func(h http.Handler) http.Handler { return secure("machines:read", h) }, func(h http.Handler) http.Handler { return secure("machines:connect", requireCSRF(opts.Auth, h)) })
				}
				if opts.AuditStreams != nil {
					registerAuditStreamRoutes(mux, opts.AuditStreams, func(h http.Handler) http.Handler { return secure("machines:read", h) }, func(h http.Handler) http.Handler { return secure("machines:connect", requireCSRF(opts.Auth, h)) })
				}
				if opts.TeamBuckets != nil {
					registerTeamBucketRoutes(mux, opts.TeamBuckets, func(h http.Handler) http.Handler { return secure("machines:read", h) }, func(h http.Handler) http.Handler { return secure("machines:connect", requireCSRF(opts.Auth, h)) })
				}
				if opts.Recordings != nil {
					registerRecordingRoutes(mux, opts.Recordings, opts.BrowserTerminal, opts.PeerIdentity, func(h http.Handler) http.Handler { return secure("machines:read", h) }, func(h http.Handler) http.Handler { return secure("machines:connect", requireCSRF(opts.Auth, h)) })
					mux.HandleFunc("POST /v1/recording-shares/{share_id}/open", recordingShareOpen(opts.Recordings, opts.Auth, opts.BrowserTerminal, opts.PeerIdentity))
				}
				if opts.TeamIdentity != nil {
					registerTeamIdentityRoutes(mux, opts.TeamIdentity, func(h http.Handler) http.Handler { return secure("machines:read", h) }, func(h http.Handler) http.Handler { return secure("machines:connect", requireCSRF(opts.Auth, h)) })
				}

				if opts.TeamInbox != nil {
					registerTeamInboxRoutes(mux, opts.TeamInbox, func(h http.Handler) http.Handler { return secure("machines:read", h) }, func(h http.Handler) http.Handler { return secure("machines:connect", requireCSRF(opts.Auth, h)) })
				}
			}
			if opts.EnvironmentVariables != nil {
				environmentAuth := func(scope string, next http.Handler) http.Handler {
					var secured http.Handler
					if opts.DeviceAuth != nil {
						secured = requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope(scope, next))
					} else {
						secured = requireAuth(opts.Auth, next)
					}
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						noStore(w)
						secured.ServeHTTP(w, r)
					})
				}
				environmentWrite := func(next http.Handler) http.Handler {
					return environmentAuth("machines:connect", requireCSRF(opts.Auth, next))
				}
				environmentRead := func(next http.Handler) http.Handler {
					return environmentAuth("machines:read", next)
				}
				mux.Handle("GET /v1/environment-vault", environmentRead(environmentPasswordVaultGet(opts.EnvironmentVariables)))
				mux.Handle("PUT /v1/environment-vault", environmentWrite(environmentPasswordVaultPut(opts.EnvironmentVariables)))
				registerEnvironmentVaultScopeRoutes(mux, opts.EnvironmentVariables, environmentRead, environmentWrite)
				registerEnvironmentVaultHostRoutes(mux, opts.EnvironmentVariables, opts.RuntimeIdentity)
				registerEnvironmentVaultLayerRoutes(mux, opts.EnvironmentVariables, opts.RuntimeIdentity, environmentRead, environmentWrite)
				registerEnvironmentVaultRecordRoutes(mux, opts.EnvironmentVariables, opts.RuntimeIdentity, environmentRead, environmentWrite)
			}
		}
		if opts.Machines != nil {
			mux.HandleFunc("POST /v1/machine-control-renewals", machineControlRenew(opts.Machines))
			userMachineAuthAny := func(scopes []string, next http.Handler) http.Handler {
				next = requireWorkspaceSelection(opts.Workspaces, next)
				if opts.DeviceAuth != nil {
					return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireAnyScope(scopes, next))
				}
				return requireAuth(opts.Auth, next)
			}
			userMachineAuth := func(scope string, next http.Handler) http.Handler { return userMachineAuthAny([]string{scope}, next) }
			mux.HandleFunc("POST /v1/machines/pairings", userMachinePairings(opts.Machines))
			mux.HandleFunc("POST /v1/machines/pairings/reset", userMachinePairingReset(opts.Machines))
			mux.HandleFunc("POST /v1/machines/pairings/owner", userMachinePairingOwner(opts.Machines, opts.MintKeys))
			if opts.DeviceAuth != nil {
				if opts.NativePrivateAccess != nil {
					mux.Handle("POST /v1/native-private-access/grants", requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", requireWorkspaceSelection(opts.Workspaces, nativePrivateGrant(opts.NativePrivateAccess)))))
				}
				mux.Handle("POST /v1/machines/setup", requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", machineSetup(opts.Machines))))
				mux.Handle("POST /v1/machines/{machine_id}/machine-installations", requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", authenticatedMachineInstallation(opts.Machines))))
				mux.Handle("POST /v1/machines/{machine_id}/control-credentials", requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", machineControlIssue(opts.Machines))))
			}
			mux.Handle("POST /v1/machine-enrollments", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineEnrollmentStart(opts.Machines))))
			mux.Handle("GET /v1/machine-enrollments/{enrollment_id}", userMachineAuth("machines:read", userMachineEnrollmentStatus(opts.Machines)))
			mux.Handle("POST /v1/machine-enrollments/{enrollment_id}/cancel", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineEnrollmentCancel(opts.Machines))))
			mux.Handle("POST /v1/machine-enrollments/{enrollment_id}/retry", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineEnrollmentRetry(opts.Machines))))
			mux.Handle("GET /v1/machines/overview", userMachineAuth("machines:read", userMachineOverview(opts.Machines)))
			if opts.MachineEventWaiter != nil {
				mux.Handle("POST /v1/machines/{machine_id}/events/wait", userMachineAuth("machines:read", machineEventsWaitForUser(opts.Machines, opts.MachineEventWaiter, opts.MachineEventSigning)))
			}
			if opts.AccountEventWaiter != nil {
				mux.Handle("POST "+AccountEventsPath, userMachineAuth("machines:read", accountEventsWait(opts.AccountEventWaiter)))
			}
			if opts.InventoryEventWaiter != nil {
				mux.Handle("GET "+MachineListEventsPath, requireBrowserSession(opts.Auth, machineListEvents(opts.InventoryEventWaiter, opts.Auth)))
			}
			mux.Handle("GET /v1/machines/update-summary", userMachineAuth("machines:read", userMachineUpdateSummary(opts.Machines)))
			mux.Handle("GET /v1/transfer-destination-default", userMachineAuth("machines:read", transferDestinationDefault(opts.Machines)))
			mux.Handle("PUT /v1/transfer-destination-default", userMachineAuth("machines:connect", transferDestinationDefault(opts.Machines)))
			mux.Handle("DELETE /v1/transfer-destination-default", userMachineAuth("machines:connect", transferDestinationDefault(opts.Machines)))
			mux.Handle("GET /v1/terminal-sessions/{session_id}/transfer-destination", userMachineAuth("machines:read", terminalSessionTransferDestination(opts.Machines)))
			mux.Handle("PUT /v1/terminal-sessions/{session_id}/transfer-destination", userMachineAuth("machines:connect", terminalSessionTransferDestination(opts.Machines)))
			mux.Handle("DELETE /v1/terminal-sessions/{session_id}/transfer-destination", userMachineAuth("machines:connect", terminalSessionTransferDestination(opts.Machines)))
			mux.Handle("GET /v1/machines/{machine_id}", userMachineAuth("machines:read", userMachineGet(opts.Machines)))
			if opts.MachineServices != nil {
				mux.Handle("GET /v1/machines/{machine_id}/private-access-policy", userMachineAuth("machines:read", machineServicePolicy(opts.MachineServices)))
				mux.Handle("PUT /v1/machines/{machine_id}/private-access-policy", userMachineAuth("machines:connect", requireCSRF(opts.Auth, machineServicePolicy(opts.MachineServices))))
				mux.Handle("GET /v1/machine-services", userMachineAuth("machines:read", machineServiceList(opts.MachineServices)))
				mux.Handle("GET /v1/services", userMachineAuth("machines:read", services(opts.MachineServices)))
				mux.Handle("POST /v1/services", userMachineAuth("machines:connect", requireCSRF(opts.Auth, services(opts.MachineServices))))
				mux.Handle("PATCH /v1/services/{service_id}", userMachineAuth("machines:connect", requireCSRF(opts.Auth, serviceItem(opts.MachineServices))))
				mux.Handle("DELETE /v1/services/{service_id}", userMachineAuth("machines:connect", requireCSRF(opts.Auth, serviceItem(opts.MachineServices))))
				mux.Handle("GET /v1/services/{service_id}/hosts", userMachineAuth("machines:read", serviceHosts(opts.MachineServices)))
				mux.Handle("POST /v1/services/{service_id}/hosts", userMachineAuth("machines:connect", requireCSRF(opts.Auth, serviceHosts(opts.MachineServices))))
				mux.Handle("POST /v1/services/{service_id}/wake", userMachineAuth("machines:connect", requireCSRF(opts.Auth, serviceWake(opts.MachineServices))))
				mux.Handle("POST /v1/machines/{machine_id}/discover", userMachineAuth("machines:connect", requireCSRF(opts.Auth, machineDiscover(opts.MachineServices))))
				mux.Handle("GET /v1/machines/{machine_id}/discovered", userMachineAuth("machines:read", machineDiscovered(opts.MachineServices)))
				mux.Handle("GET /v1/machines/{machine_id}/exit-node", userMachineAuth("machines:read", machineExitNode(opts.MachineServices)))
				mux.Handle("PUT /v1/machines/{machine_id}/exit-node", userMachineAuth("machines:connect", requireCSRF(opts.Auth, machineExitNode(opts.MachineServices))))
				if opts.RuntimeIdentity != nil {
					mux.HandleFunc("GET /v1/runtime-lan-requests", runtimeLANRequests(opts.RuntimeIdentity, opts.MachineServices))
					mux.HandleFunc("POST /v1/runtime-discoveries", runtimeDiscoveries(opts.RuntimeIdentity, opts.MachineServices))
				}
				mux.Handle("GET /v1/machines/{machine_id}/front-desk", userMachineAuth("machines:read", machineFrontDesk(opts.MachineServices)))
				mux.Handle("PUT /v1/machines/{machine_id}/front-desk", userMachineAuth("machines:connect", requireCSRF(opts.Auth, machineFrontDesk(opts.MachineServices))))
				if opts.NativePrivateAccess != nil {
					mux.HandleFunc("POST /v1/runtime-machine-services/authorize", runtimeMachineServiceAuthorize(opts.RuntimeIdentity, opts.NativePrivateAccess))
				}
			}
			mux.Handle("PATCH /v1/machines/{machine_id}", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineRename(opts.Machines, opts.DeviceAuth))))
			mux.Handle("GET /v1/machines/{machine_id}/update-status", userMachineAuth("machines:read", userMachineUpdateStatus(opts.Machines)))
			if opts.MachineLatency != nil {
				mux.Handle("GET /v1/machines/{machine_id}/network-latency", userMachineAuth("machines:read", machineLatencyList(opts.Machines, opts.MachineLatency)))
				mux.Handle("PUT /v1/machines/{machine_id}/network-latency", userMachineAuth("machines:connect", requireCSRF(opts.Auth, machineLatencyReport(opts.Machines, opts.MachineLatency))))
			}
			if opts.Inbox != nil {
				if opts.PreviewLeases != nil {
					mux.Handle("POST /v1/machines/{machine_id}/inbox/{file_id}/share", userMachineAuthAny([]string{"previews:write", "inbox:share"}, requireCSRF(opts.Auth, userMachineInboxShare(opts.Machines, opts.Inbox, opts.PreviewLeases, opts.Config.Preview.SharedFileMaxBytes))))
				}
			}
			mux.Handle("GET /v1/machines/{machine_id}/maintenance-approvals", userMachineAuth("machines:read", userMachineMaintenanceApprovalsList(opts.Machines)))
			mux.Handle("POST /v1/machines/{machine_id}/maintenance-approvals", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineMaintenanceApprovalRequest(opts.Machines))))
			mux.Handle("POST /v1/machines/{machine_id}/maintenance-approvals/{approval_id}/approve", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineMaintenanceApprovalDecision(opts.Machines, "approved"))))
			mux.Handle("POST /v1/machines/{machine_id}/maintenance-approvals/{approval_id}/reject", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineMaintenanceApprovalDecision(opts.Machines, "rejected"))))
			mux.Handle("PUT /v1/machines/{machine_id}/availability-policy", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineAvailabilityPolicy(opts.Machines))))
			if opts.DeviceAuth != nil {
				mux.Handle("POST /v1/machines/{machine_id}/connection-descriptor", requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", requireWorkspaceSelection(opts.Workspaces, userMachineConnectionDescriptor(opts.Machines)))))
				mux.Handle("POST /v1/terminal-sessions/{session_id}/connection-descriptor", requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", requireWorkspaceSelection(opts.Workspaces, sharedTerminalConnectionDescriptor(opts.Machines)))))
				terminalRead := func(h http.Handler) http.Handler {
					return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:read", requireWorkspaceSelection(opts.Workspaces, h)))
				}
				terminalWrite := func(h http.Handler) http.Handler {
					return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:connect", requireCSRF(opts.Auth, requireWorkspaceSelection(opts.Workspaces, h))))
				}
				mux.Handle("GET /v1/terminal-sessions", terminalRead(terminalSessionCatalog(opts.Machines)))
				mux.Handle("POST /v1/terminal-sessions/details", terminalWrite(terminalSessionDetails(opts.Machines)))
				mux.Handle("GET /v1/terminal-sessions/{session_id}/sharing", terminalRead(terminalSessionSharing(opts.Machines)))
				mux.Handle("POST /v1/terminal-sessions/{session_id}/sharing", terminalWrite(terminalSessionGrant(opts.Machines)))
				mux.Handle("DELETE /v1/terminal-sessions/{session_id}/sharing", terminalWrite(terminalSessionEndSharing(opts.Machines)))
				mux.Handle("POST /v1/terminal-sessions/{session_id}/participants/{account_id}/remove", terminalWrite(terminalSessionRemoveParticipant(opts.Machines)))
				mux.Handle("POST /v1/machines/{machine_id}/exec-descriptor", requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", requireWorkspaceSelection(opts.Workspaces, userMachineExecDescriptor(opts.Machines)))))
				mux.Handle("POST /v1/machines/{machine_id}/ssh-descriptor", requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", requireWorkspaceSelection(opts.Workspaces, userMachineSSHDescriptor(opts.Machines)))))
				mux.Handle("POST /v1/machines/{machine_id}/file-transfer-descriptor", requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", requireWorkspaceSelection(opts.Workspaces, userMachineFileTransferDescriptor(opts.Machines)))))
				mux.Handle("POST "+fileTransferReleasePath, requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", releaseFileTransferSessions(opts.Machines))))
				mux.Handle("POST "+operationAccessReleasePath, requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", releaseOperationAccess(opts.Machines))))
				if opts.TeamInbox != nil {
					mux.Handle("POST /v1/team-inbox/files", terminalWrite(teamInboxFiles(opts.Machines)))
				}
				if opts.TeamInbox != nil && opts.AccountPreferences != nil {
					mux.Handle("POST /v1/sends/prepare", requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", requireWorkspaceSelection(opts.Workspaces, sendPrepare(opts.Machines, opts.TeamInbox, opts.AccountPreferences)))))
				}
				registerAppDeliveryRoutes(mux, opts)
				mux.Handle("GET /v1/machines/{machine_id}/connection-readiness", requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", requireWorkspaceSelection(opts.Workspaces, userMachineConnectionReadiness(opts.Machines)))))
			}
			mux.Handle("GET /v1/terminal-sessions/{session_id}/browser-access-policy", requireAuth(opts.Auth, terminalBrowserAccessPolicyGet(opts.Machines)))
			mux.Handle("PUT /v1/terminal-sessions/{session_id}/browser-access-policy", requireAuth(opts.Auth, requireCSRF(opts.Auth, terminalBrowserAccessPolicyPut(opts.Machines))))
			mux.Handle("GET /v1/terminal-sessions/{session_id}/code-access", requireAuth(opts.Auth, terminalCodeAccessGet(opts.Machines)))
			mux.Handle("PUT /v1/terminal-sessions/{session_id}/code-access", requireAuth(opts.Auth, requireCSRF(opts.Auth, terminalCodeAccessPut(opts.Machines))))
			mux.HandleFunc("GET /v1/terminal-sessions/{session_id}/browser-session", terminalBrowserSession(opts.Machines, opts.Auth))
			mux.HandleFunc("POST /v1/terminal-sessions/{session_id}/code-join", terminalCodeJoin(opts.Machines, opts.Auth))
			if opts.BrowserTerminal != nil {
				mux.HandleFunc("POST /v1/terminal-sessions/{session_id}/guest-browser-ticket", terminalGuestBrowserTicket(opts.Machines, opts.Auth, opts.BrowserTerminal, opts.PeerIdentity))
				mux.Handle("POST /v1/terminal-sessions/{session_id}/browser-ticket", requireAuth(opts.Auth, requireCSRF(opts.Auth, terminalBrowserTicket(opts.BrowserTerminal, opts.PeerIdentity))))
				mux.Handle("POST /v1/machines/{machine_id}/browser-ticket", requireAuth(opts.Auth, requireCSRF(opts.Auth, requireWorkspaceSelection(opts.Workspaces, machineBrowserTicket(opts.BrowserTerminal, opts.PeerIdentity)))))
				mux.Handle("POST /v1/inspector/browser-ticket", requireAuth(opts.Auth, requireCSRF(opts.Auth, inspectorBrowserTicket(opts.BrowserTerminal, opts.PeerIdentity))))
			}
			mux.Handle("GET /v1/machines/{machine_id}/terminal-sessions", userMachineAuth("machines:read", userMachineTerminalSessionsList(opts.Machines)))
			mux.Handle("POST /v1/machines/{machine_id}/terminal-sessions", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineTerminalSessionsCreate(opts.Machines))))
			mux.Handle("PATCH /v1/machines/{machine_id}/terminal-sessions/{session_id}", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineTerminalSessionsRename(opts.Machines))))
			mux.Handle("POST /v1/machines/{machine_id}/terminal-sessions/{session_id}/close", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineTerminalSessionsClose(opts.Machines))))
			mux.Handle("POST /v1/machines/{machine_id}/terminal-sessions/{session_id}/adopt", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineTerminalSessionsAdopt(opts.Machines))))
			mux.Handle("DELETE /v1/machines/{machine_id}/terminal-sessions/{session_id}", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineTerminalSessionsDelete(opts.Machines))))
			mux.HandleFunc("POST /v1/machines/pairings/installation", userMachineInstallationConsume(opts.Machines))
			mux.Handle("POST /v1/machines/{machine_id}/disconnect", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineDisconnect(opts.Machines))))
			mux.Handle("DELETE /v1/machines/{machine_id}", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineDelete(opts.Machines, opts.DeviceAuth))))
			mux.Handle("POST /v1/machines/{machine_id}/replace", userMachineAuth("machines:connect", requireCSRF(opts.Auth, userMachineReplace(opts.Machines))))
			if opts.DeviceAuth != nil {
				mux.Handle("GET /v1/machines", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:read", requireWorkspaceSelection(opts.Workspaces, machinesList(opts.Machines)))))
				mux.Handle("GET /v1/machines/summary", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:read", requireWorkspaceSelection(opts.Workspaces, machinesSummary(opts.Machines)))))
				mux.Handle("GET /v1/machines/running-counts", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:read", requireWorkspaceSelection(opts.Workspaces, machineRunningCounts(opts.Machines, opts.PreviewLeases, opts.Tunnels)))))
			} else {
				mux.Handle("GET /v1/machines", requireAuth(opts.Auth, requireWorkspaceSelection(opts.Workspaces, machinesList(opts.Machines))))
				mux.Handle("GET /v1/machines/summary", requireAuth(opts.Auth, requireWorkspaceSelection(opts.Workspaces, machinesSummary(opts.Machines))))
				mux.Handle("GET /v1/machines/running-counts", requireAuth(opts.Auth, requireWorkspaceSelection(opts.Workspaces, machineRunningCounts(opts.Machines, opts.PreviewLeases, opts.Tunnels))))
			}
		}
		if opts.ManagedSSH != nil && opts.RuntimeIdentity != nil {
			mux.HandleFunc("PUT /v1/machines/{machine_id}/ssh-host-keys", managedSSHHostKeysObserve(opts.ManagedSSH, opts.RuntimeIdentity))
			mux.HandleFunc("POST /v1/machines/{machine_id}/ssh-user-cas", managedSSHUserCAs(opts.ManagedSSH, opts.RuntimeIdentity, opts.MintKeys))
		}
		if opts.PeerIdentity != nil && opts.RuntimeIdentity != nil {
			mux.HandleFunc("POST /v1/machine-peer-identity", machineEndpointRequest(opts.PeerIdentity, opts.RuntimeIdentity))
			mux.HandleFunc("POST /v1/machine-peer-identity/status", machineEndpointStatus(opts.PeerIdentity, opts.RuntimeIdentity))
		}
		if opts.Machines != nil && opts.RuntimeIdentity != nil {
			mux.HandleFunc("POST /v1/machine-control-credentials", machineControlInitial(opts.Machines, opts.RuntimeIdentity))
		}
		if opts.PeerNetwork != nil && opts.RuntimeIdentity != nil {
			mux.HandleFunc("POST /v1/machine-peer-network/register", machinePeerNetworkRegister(opts.PeerNetwork, opts.RuntimeIdentity))
			mux.HandleFunc("POST /v1/machine-peer-network/config", machinePeerNetworkConfig(peerNet, opts.RuntimeIdentity, ratelimit.New(opts.Config.RateLimits.MachinePeerNetworkConfigPerMinute, opts.Config.RateLimits.MachinePeerNetworkConfigBurst, opts.Config.RateLimits.MaxClients)))
		}
		if opts.WorkspaceBilling != nil {
			mux.Handle("POST /v1/teams", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:connect", requireCSRF(opts.Auth, paidTeamCreation(opts.WorkspaceBilling, opts.Config.HTTP.AllowedOrigins)))))
			mux.Handle("GET /v1/billing/workspaces/personal", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("account:read", workspaceBillingOverview(opts.WorkspaceBilling))))
			mux.Handle("GET /v1/billing/workspaces/personal/products", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("account:read", workspaceBillingProducts(opts.WorkspaceBilling))))
			mux.Handle("POST /v1/billing/workspaces/personal/topups", requireAuth(opts.Auth, requireCSRF(opts.Auth, workspaceBillingMutation(opts.WorkspaceBilling, opts.Config.HTTP.AllowedOrigins, false))))
			mux.Handle("POST /v1/billing/workspaces/personal/checkout", requireAuth(opts.Auth, requireCSRF(opts.Auth, workspaceBillingMutation(opts.WorkspaceBilling, opts.Config.HTTP.AllowedOrigins, false))))
			mux.Handle("POST /v1/billing/workspaces/personal/portal", requireAuth(opts.Auth, requireCSRF(opts.Auth, workspaceBillingMutation(opts.WorkspaceBilling, opts.Config.HTTP.AllowedOrigins, true))))
			mux.Handle("GET /v1/billing/workspaces/teams/{team_id}/seats/preview", requireAuth(opts.Auth, workspaceSeatChange(opts.WorkspaceBilling, true)))
			mux.Handle("PUT /v1/billing/workspaces/teams/{team_id}/addon", requireAuth(opts.Auth, requireCSRF(opts.Auth, workspaceAddonChange(opts.WorkspaceBilling))))
			mux.Handle("POST /v1/billing/workspaces/teams/{team_id}/seats", requireAuth(opts.Auth, requireCSRF(opts.Auth, workspaceSeatChange(opts.WorkspaceBilling, false))))
			mux.Handle("GET /v1/billing/workspaces/teams/{team_id}", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("account:read", workspaceBillingOverview(opts.WorkspaceBilling))))
			mux.Handle("GET /v1/billing/workspaces/teams/{team_id}/products", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("account:read", workspaceBillingProducts(opts.WorkspaceBilling))))
			mux.Handle("POST /v1/billing/workspaces/teams/{team_id}/topups", requireAuth(opts.Auth, requireCSRF(opts.Auth, workspaceBillingMutation(opts.WorkspaceBilling, opts.Config.HTTP.AllowedOrigins, false))))
			mux.Handle("POST /v1/billing/workspaces/teams/{team_id}/checkout", requireAuth(opts.Auth, requireCSRF(opts.Auth, workspaceBillingMutation(opts.WorkspaceBilling, opts.Config.HTTP.AllowedOrigins, false))))
			mux.Handle("POST /v1/billing/workspaces/teams/{team_id}/portal", requireAuth(opts.Auth, requireCSRF(opts.Auth, workspaceBillingMutation(opts.WorkspaceBilling, opts.Config.HTTP.AllowedOrigins, true))))
			mux.HandleFunc("POST /v1/webhooks/stripe", stripeWorkspaceWebhook(opts.WorkspaceBilling, opts.Config.Secrets.StripeWebhookSecret))
		}
		if opts.MeteringRepo != nil {
			mux.HandleFunc("POST /v1/runtime-observations", runtimeObservation(opts.MeteringRepo, opts.RuntimeIdentity, opts.Config.ConfigSync.SummaryLimit, opts.Machines, opts.EnvironmentVariables, opts.LazyActivation, opts.MachineServices))
		}
		if opts.Auth != nil {
			// Registered even without the secret (503 until it is set) so WorkOS reaches a handler, never a 404.
			mux.HandleFunc("POST /v1/webhooks/workos/registration", workOSRegistrationAction(opts.Auth, opts.Config.Secrets.WorkOSActionsSecret, time.Now))
		}
		if opts.AbuseReports != nil {
			mux.HandleFunc("POST /v1/abuse-reports", abuseReportSubmit(opts.AbuseReports, ratelimit.New(opts.Config.RateLimits.AbuseReportsPerMinute, opts.Config.RateLimits.AbuseReportsBurst, opts.Config.RateLimits.MaxClients)))
		}
		if opts.MCPVerifier != nil && opts.MCPAuthorizer != nil {
			registerMCPRoutes(mux, opts, workspaceQueryContext(mux))
		}
		mux.HandleFunc("/", notFound)
		handler, routes = matchedRoute(mux), mux
	}
	if opts.Machines != nil {
		handler = withPhoneNames(opts.Machines.PhoneName, handler)
	}
	handler = clientUpdatePolicyGuard(opts.ClientUpdatePolicy, time.Now, handler)
	tokenFailures := ratelimit.New(opts.Config.RateLimits.TokenFailuresPerMinute, opts.Config.RateLimits.TokenFailuresBurst, opts.Config.RateLimits.MaxClients)
	handler = apiTokenAuth(opts.APITokens, tokenFailures, handler)
	handler = workspaceQueryContext(handler)
	handler = commitPosition(opts.Database, opts.Config.RegionalDomain != "", handler)
	handler = secureHeaders(handler)
	handler = compressResponses(handler)
	handler = cors(opts.Config.HTTP.AllowedOrigins, handler)
	handler = bodyLimit(opts.Config.HTTP.MaxBodyBytes, handler)
	handler = signInLimit(ratelimit.New(opts.Config.RateLimits.SignInPerMinute, opts.Config.RateLimits.SignInBurst, opts.Config.RateLimits.MaxClients), handler)
	handler = markResendable(handler)
	handler = timeout(opts.Config.HTTP.RequestTimeout, opts.Logger, handler)
	handler = recoverer(opts.Logger, handler)
	if opts.TelemetryHTTP != nil {
		// Observe outside timeout and panic recovery so recorded status/outcome
		// reflects the response the caller actually received.
		handler = opts.TelemetryHTTP.WrapFunc(telemetryRouteFamily, handler)
	}
	handler = accessLogWithHealth(opts.Logger, routes, newRouteHealth(opts.SupportReports, opts.Logger), handler)
	handler = consoleClientNetwork(opts.Config.Secrets.ConsoleClientIPKey, time.Now, handler)
	handler = trustedClientNetwork(opts.Config.HTTP.TrustedProxyCIDRs, handler)
	handler = supportMiddleware(opts.SupportReports, opts.Logger, handler)
	handler = correlationID(handler)
	handler = requestID(handler)
	return handler
}

// matchedRoute tells the telemetry observer around the router which registered pattern serves the request.
func matchedRoute(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := mux.Handler(r)
		telemetry.SetMatchedRoute(r, pattern)
		if sc, ok := r.Context().Value(supportContextKey{}).(supportContext); ok && sc.request != nil {
			sc.request.route.Store(&pattern)
		}
		mux.ServeHTTP(w, r)
		// The mux sets path values on r itself; session ids are not secret (they are in the URL).
		if sc, ok := r.Context().Value(supportContextKey{}).(supportContext); ok && sc.request != nil {
			if id := r.PathValue("session_id"); id != "" {
				sc.request.session.Store(&id)
			}
		}
	})
}

func telemetryRouteFamily(r *http.Request) string {
	path := r.URL.Path
	switch {
	case path == "/healthz", path == "/readyz", path == "/metrics", path == telemetryDiagnosticsPath:
		return "health"
	case strings.HasPrefix(path, "/v1/edge/"):
		return "edge_control"
	case strings.HasPrefix(path, "/tuf/"), strings.HasPrefix(path, "/helper-releases/"):
		return "release"
	case strings.HasPrefix(path, "/v1/"), strings.HasPrefix(path, "/.well-known/"):
		return "public_api"
	default:
		return "other"
	}
}

func correlationID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		correlationID := serverdiagnostics.NormalizeRequestID(r.Header.Get("Correlation-Id"))
		if correlationID == "" {
			correlationID = serverdiagnostics.RequestID(r.Context())
		}
		w.Header().Set("Correlation-Id", correlationID)
		next.ServeHTTP(w, r.WithContext(serverdiagnostics.WithCorrelationID(r.Context(), correlationID)))
	})
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{
		"status": "healthy",
	}})
}

// serverVersion tells release tooling which build is deployed, so a client is never released
// ahead of the server commits it depends on.
func serverVersion(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{
		"version": buildinfo.Version,
		"commit":  buildinfo.Commit,
	}})
}

func metrics(diagnostics *controlplane.DiagnosticsService, typed, routes *sharedmetrics.Metrics) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !localCaller(r) {
			writeError(w, r, http.StatusForbidden, "forbidden", "Metrics are available only from localhost.")
			return
		}
		legacy := serverdiagnostics.MetricsSnapshot()
		if diagnostics != nil {
			durable, err := diagnostics.Metrics(r.Context())
			if err != nil {
				writeError(w, r, http.StatusServiceUnavailable, "provider_unavailable", "Control-plane diagnostics are unavailable.", err)
				return
			}
			for key, value := range durable {
				legacy[key] = value
			}
		}
		result := make(map[string]any, len(legacy)+1)
		for key, value := range legacy {
			result[key] = value
		}
		if typed != nil {
			result["typed"] = telemetry.TypedSamples(typed)
		}
		if routes != nil {
			result["typed_routes"] = routes.Snapshot()
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: result})
	}
}

func ready(checker ReadinessChecker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if checker == nil {
			writeError(w, r, http.StatusServiceUnavailable, "provider_unavailable", "Readiness checks are not configured.")
			return
		}
		if err := checker.Ready(r.Context()); err != nil {
			if errors.Is(err, ErrNotReady) {
				httpaccess.NoteCode(r.Context(), "provider_unavailable")
				httpaccess.MarkReported(r.Context()) // warming up or draining: expected, not a failure
				writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: APIError{Code: "provider_unavailable", Message: "Service dependencies are not ready.", RequestID: requestIDFromContext(r.Context()), Details: map[string]any{}}})
				return
			}
			writeError(w, r, http.StatusServiceUnavailable, "provider_unavailable", "Service dependencies are not ready.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{
			"status": "ready",
		}})
	}
}

func notFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusNotFound, "not_found", "The requested endpoint was not found.")
}

func registerAuthRoutes(mux *http.ServeMux, opts Options) {
	if opts.SupportReports != nil {
		var uploadLookup supportUploadLookup // a nil *Service must not become a non-nil interface
		if opts.DiagnosticUploads != nil {
			uploadLookup = opts.DiagnosticUploads
		}
		mux.Handle("GET /v1/admin/support/{reference}", operatorRoute(opts, supportLookup(opts.SupportReports, uploadLookup, true, opts.Config.Reporting.IssueURL)))
		mux.Handle("GET /v1/support/{reference}", requireAnyAuth(opts.Auth, opts.DeviceAuth, supportLookup(opts.SupportReports, uploadLookup, false, "")))
	}
	userAuth := func(scope string, next http.Handler) http.Handler {
		next = requireWorkspaceSelection(opts.Workspaces, next)
		if opts.DeviceAuth != nil {
			return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope(scope, next))
		}
		return requireAuth(opts.Auth, next)
	}
	accountRead := func(next http.Handler) http.Handler {
		next = requireWorkspaceSelection(opts.Workspaces, next)
		if opts.DeviceAuth != nil {
			return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("account:read", next))
		}
		return requireAuth(opts.Auth, next)
	}
	// accountWrite makes or ends what acts for the account later (API tokens, recipes and their ENV vaults): pb and the
	// console, never the app, whose sign-in holds no clients:revoke.
	accountWrite := func(next http.Handler) http.Handler {
		next = requireWorkspaceSelection(opts.Workspaces, requireCSRF(opts.Auth, next))
		if opts.DeviceAuth != nil {
			return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("clients:revoke", next))
		}
		return requireAuth(opts.Auth, next)
	}
	if opts.BrowserAccess != nil {
		viewerPolicyPath := "/v1/browser-access/policies/{resource_kind}/{resource_id}/{route_id}"
		mux.Handle("GET "+viewerPolicyPath, viewerPolicyAuth(opts.Auth, opts.DeviceAuth, "read", http.HandlerFunc(opts.BrowserAccess.ViewerPolicyGet)))
		mux.Handle("PUT "+viewerPolicyPath, viewerPolicyAuth(opts.Auth, opts.DeviceAuth, "write", requireCSRF(opts.Auth, http.HandlerFunc(opts.BrowserAccess.ViewerPolicyPut))))
		mux.Handle("POST /v1/browser-access/machine-credentials", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:connect", requireCSRF(opts.Auth, http.HandlerFunc(opts.BrowserAccess.MachineCredential)))))
		mux.Handle("POST /v1/browser-access/issue", requireAuth(opts.Auth, requireCSRF(opts.Auth, http.HandlerFunc(opts.BrowserAccess.Issue))))
		mux.HandleFunc("POST /v1/edge/browser-access/{operation}", opts.BrowserAccess.EdgeRequest)
		mux.HandleFunc("POST /v1/browser-access/ingress/authorize", opts.BrowserAccess.MachineRequest)
	}
	if opts.Inspector != nil {
		mux.Handle("POST /v1/inspector/targets", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:connect", requireCSRF(opts.Auth, http.HandlerFunc(opts.Inspector.Targets)))))
		mux.Handle("POST /v1/inspector/access", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:connect", requireCSRF(opts.Auth, http.HandlerFunc(opts.Inspector.ResolveAccess)))))
		mux.Handle("POST /v1/inspector/credentials", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:connect", requireCSRF(opts.Auth, http.HandlerFunc(opts.Inspector.IssueCredential)))))
		mux.Handle("POST /v1/inspector/credentials/{credential_id}/renew", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:connect", requireCSRF(opts.Auth, http.HandlerFunc(opts.Inspector.RenewCredential)))))
		mux.Handle("DELETE /v1/inspector/credentials/{credential_id}", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:connect", requireCSRF(opts.Auth, http.HandlerFunc(opts.Inspector.RevokeCredential)))))
		mux.HandleFunc("POST /v1/inspector/authorize", opts.Inspector.Authorize)
	}
	mux.HandleFunc("GET /v1/auth/workos/state", workOSState(opts.Auth))
	mux.HandleFunc("POST /v1/auth/workos/callback", workOSCallback(opts.Auth))
	mux.HandleFunc("POST /v1/auth/logout", logout(opts.Auth))
	mux.Handle("GET /v1/auth/csrf", requireAuth(opts.Auth, csrf(opts.Auth)))
	meHandler := requireAuth(opts.Auth, me(opts.Auth))
	if opts.DeviceAuth != nil {
		meHandler = requireAnyAuth(opts.Auth, opts.DeviceAuth, me(opts.Auth))
	}
	mux.Handle("GET /v1/me", meHandler)
	if opts.AccountPreferences != nil && opts.Auth != nil {
		withAuth := func(next http.Handler) http.Handler { return requireAuth(opts.Auth, next) }
		if opts.DeviceAuth != nil {
			withAuth = func(next http.Handler) http.Handler { return requireAnyAuth(opts.Auth, opts.DeviceAuth, next) }
		}
		mux.Handle("GET /v1/me/preferences", withAuth(accountPreferencesGet(opts.AccountPreferences)))
		mux.Handle("PATCH /v1/me/preferences", withAuth(requireCSRF(opts.Auth, accountPreferencesPatch(opts.AccountPreferences))))
	}
	if opts.Announcements != nil && opts.Auth != nil {
		mux.Handle("GET /v1/announcements", requireAuth(opts.Auth, announcementsGet(opts.Announcements)))
		mux.Handle("POST /v1/announcements/read", requireAuth(opts.Auth, requireCSRF(opts.Auth, announcementsRead(opts.Announcements))))
		mux.Handle("POST /v1/announcements/{announcement_id}/dismiss", requireAuth(opts.Auth, requireCSRF(opts.Auth, announcementsDismiss(opts.Announcements))))
	}
	if opts.AccountDeletion != nil && opts.Auth != nil {
		mux.Handle("GET /v1/account/deletion-preview", accountDeletionBrowserOnly(opts.AccountDeletion, requireAuth(opts.Auth, accountDeletionPreview(opts.AccountDeletion))))
		mux.Handle("DELETE /v1/account", accountDeletionBrowserOnly(opts.AccountDeletion, requireAuth(opts.Auth, requireCSRF(opts.Auth, accountDelete(opts.Auth, opts.AccountDeletion)))))
	}
	if opts.APITokens != nil {
		mux.Handle("POST /v1/workspaces/{ws}/api-tokens", accountWrite(apiTokenCreate(opts.APITokens)))
		mux.Handle("GET /v1/workspaces/{ws}/api-tokens", accountRead(apiTokenList(opts.APITokens)))
		mux.Handle("DELETE /v1/workspaces/{ws}/api-tokens/{id}", accountWrite(apiTokenRevoke(opts.APITokens)))
		if opts.DeviceAuth != nil {
			mux.Handle("POST /v1/auth/api-token-sessions", apiTokenSessionCreate(opts.DeviceAuth))
		}
	}
	if opts.Recipes != nil {
		registerRecipeRoutes(mux, opts.Recipes, accountRead, accountWrite, opts.DeviceAuth)
	}
	if opts.Auth != nil && opts.Workspaces != nil {
		mux.Handle("GET /v1/search", requireAuth(opts.Auth, requireWorkspaceSelection(opts.Workspaces, search(opts))))
	}
	if opts.Favorites != nil {
		mux.Handle("GET /v1/favorites", accountRead(favoritesList(opts.Favorites)))
		mux.Handle("PUT /v1/favorites", accountRead(requireCSRF(opts.Auth, favoriteSet(opts.Favorites))))
	}
	if opts.ConfigStatuses != nil {
		mux.Handle("GET /v1/config-sync/status", accountRead(configSyncStatus(opts.ConfigStatuses)))
		mux.Handle("GET /v1/config-sync/environments/{environment_id}/status", accountRead(configSyncEnvironmentStatus(opts.ConfigStatuses)))
	}
	if opts.ConfigConflicts != nil {
		if opts.Machines != nil {
			mux.Handle("POST /v1/config-sync/environments/{environment_id}/conflicts/{conflict_revision}/connection", userAuth("machines:connect", requireCSRF(opts.Auth, configCompareConnection(opts.ConfigConflicts, opts.Machines))))
		}
		mux.Handle("POST /v1/config-sync/environments/{environment_id}/conflict-resolutions", userAuth("machines:connect", requireCSRF(opts.Auth, configConflictRequest(opts.ConfigConflicts))))
		mux.Handle("POST /v1/config-sync/environments/{environment_id}/force", userAuth("machines:connect", requireCSRF(opts.Auth, configForceRequest(opts.ConfigConflicts))))
	}
	if opts.DeviceAuth != nil {
		mux.HandleFunc("POST /v1/auth/device/authorize", deviceAuthorize(opts.DeviceAuth, resolvedRequestNetwork))
		mux.HandleFunc("POST /v1/auth/device/token", deviceToken(opts.DeviceAuth, resolvedRequestNetwork))
		mux.HandleFunc("POST /v1/auth/device/cancel", deviceCancel(opts.DeviceAuth, resolvedRequestNetwork))
		mux.Handle("GET /v1/auth/device/requests/{user_code}", requireBrowserSession(opts.Auth, deviceRequest(opts.DeviceAuth, opts.Config.HTTP.PublicBaseURL)))
		mux.Handle("POST /v1/auth/device/requests/{user_code}/approve", requireBrowserSession(opts.Auth, requireCSRF(opts.Auth, deviceDecision(opts.DeviceAuth, opts.Config.HTTP.PublicBaseURL, true))))
		mux.Handle("POST /v1/auth/device/requests/{user_code}/deny", requireBrowserSession(opts.Auth, requireCSRF(opts.Auth, deviceDecision(opts.DeviceAuth, opts.Config.HTTP.PublicBaseURL, false))))
		mux.HandleFunc("POST /v1/auth/token/refresh", tokenRefresh(opts.DeviceAuth))
		mux.HandleFunc("POST /v1/auth/token/revoke", tokenRevoke(opts.DeviceAuth))
		mux.Handle("GET /v1/auth/cli-client-sessions", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("account:read", cliClientSessionsList(opts.DeviceAuth))))
		mux.Handle("POST /v1/auth/cli-client-sessions/revoke-others", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireCSRF(opts.Auth, requireScope("clients:revoke", cliClientSessionsRevokeOthers(opts.DeviceAuth)))))
		mux.Handle("DELETE /v1/auth/cli-client-sessions/{cli_client_session_id}", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireCSRF(opts.Auth, requireScope("clients:revoke", cliClientSessionDelete(opts.DeviceAuth)))))
	}
	if opts.EdgeControlAdmin != nil {
		mux.Handle("GET /v1/admin/edge/usage-keys", operatorRoute(opts, adminListUsageKeys(opts.EdgeControlAdmin)))
		mux.Handle("GET /v1/admin/mint/signing-keys", operatorRoute(opts, adminListSigningKeys(opts.EdgeControlAdmin)))
		mux.Handle("POST /v1/admin/edge/usage-keys", operatorRoute(opts, adminProvisionUsageKey(opts.EdgeControlAdmin)))
		mux.Handle("POST /v1/admin/edge/usage-keys/{key_id}/revoke", operatorRoute(opts, adminRevokeUsageKey(opts.EdgeControlAdmin)))
		mux.Handle("POST /v1/admin/mint/signing-keys/{key_id}/revoke", operatorRoute(opts, adminRevokeSigningKey(opts.EdgeControlAdmin)))
	}
	if opts.OperationRecovery != nil {
		mux.Handle("POST /v1/admin/control-operations/{operation_id}/recover", operatorRoute(opts, adminRecoverControlOperation(opts.OperationRecovery)))
	}
	if opts.Operator != nil {
		mux.Handle("POST /v1/admin/transactional-mails/{mail_id}/redrive", operatorRoute(opts, adminRedriveMail(opts.Operator)))
	}
	if opts.WorkspaceBillingRecovery != nil {
		mux.Handle("POST /v1/admin/billing/workspace-operations/{operation_id}/retire", operatorRoute(opts, adminRetireWorkspaceBillingOperation(opts.WorkspaceBillingRecovery)))
		mux.Handle("POST /v1/admin/billing/workspace-operations/{operation_id}/reconcile-checkout", operatorRoute(opts, adminReconcileWorkspaceCheckout(opts.WorkspaceBillingRecovery)))
		mux.Handle("POST /v1/admin/billing/workspace-operations/{operation_id}/supersede-portal", operatorRoute(opts, adminSupersedeWorkspacePortal(opts.WorkspaceBillingRecovery)))
	}
	if opts.GitHub != nil {
		if opts.DeviceAuth != nil {
			nativeGitHubAuth := func(handler http.Handler) http.Handler {
				return requireBearerAuth(opts.DeviceAuth, requireScope("machines:connect", handler))
			}
			mux.Handle("POST /v1/github/native-links", nativeGitHubAuth(githubNativeStart(opts.GitHub)))
			mux.Handle("GET /v1/github/native-links/{link_id}", nativeGitHubAuth(githubNativeStatus(opts.GitHub, false)))
			mux.Handle("DELETE /v1/github/native-links/{link_id}", nativeGitHubAuth(githubNativeStatus(opts.GitHub, true)))
			decision := func(action string) http.Handler {
				return requireBrowserSession(opts.Auth, requireCSRF(opts.Auth, githubNativeDecision(opts.Auth, opts.GitHub, action)))
			}
			mux.Handle("POST /v1/github/native-links/{link_id}/review", decision("review"))
			mux.Handle("POST /v1/github/native-links/{link_id}/approve", decision("approve"))
			mux.Handle("POST /v1/github/native-links/{link_id}/cancel", decision("cancel"))
		}
		mux.Handle("GET /v1/github/status", requireAuth(opts.Auth, githubStatus(opts.GitHub)))
		mux.Handle("DELETE /v1/github/connection", requireBrowserSession(opts.Auth, requireCSRF(opts.Auth, githubDisconnect(opts.GitHub))))
		mux.Handle("GET /v1/github/repositories", userAuth("machines:read", githubRepositories(opts.GitHub)))
		mux.Handle("POST /v1/github/oauth/start", requireBrowserSession(opts.Auth, requireCSRF(opts.Auth, githubOAuthStart(opts.Auth, opts.GitHub))))
		mux.Handle("GET /v1/github/oauth/callback", githubOAuthBrowserCallback(opts.GitHub))
		mux.Handle("POST /v1/github/oauth/callback", requireBrowserSession(opts.Auth, requireCSRF(opts.Auth, githubOAuthCallback(opts.Auth, opts.GitHub))))
		mux.Handle("POST /v1/github/config-repositories/provision", requireAuth(opts.Auth, requireCSRF(opts.Auth, githubProvisionConfigRepo(opts.GitHub))))
	}
}

func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := serverdiagnostics.NormalizeRequestID(r.Header.Get("Request-Id"))
		if requestID == "" {
			requestID = newRequestID()
		}
		w.Header().Set("Request-Id", requestID)
		next.ServeHTTP(w, r.WithContext(serverdiagnostics.WithRequestID(r.Context(), requestID)))
	})
}

// logRoute is the path of the end line: the registered pattern that serves the request, never the request's own path,
// which carries ids and codes. A request refused before the router still names its pattern, looked up in routes.
func logRoute(r *http.Request, routes *http.ServeMux) string {
	pattern := routePattern(r, routes)
	if _, path, found := strings.Cut(pattern, " "); found {
		pattern = path
	}
	return pattern
}

// routePattern is the registered pattern, method included, that serves the request, or "unmatched".
func routePattern(r *http.Request, routes *http.ServeMux) string {
	pattern := ""
	if sc, ok := r.Context().Value(supportContextKey{}).(supportContext); ok && sc.request != nil {
		if matched := sc.request.route.Load(); matched != nil {
			pattern = *matched
		}
	}
	if pattern == "" && routes != nil {
		_, pattern = routes.Handler(r)
	}
	if _, path, _ := strings.Cut(pattern, " "); pattern == "" || pattern == "/" || path == "/" {
		return "unmatched"
	}
	return pattern
}

// accessLogWithHealth is accessLog that also counts each request towards its route's health.
func accessLogWithHealth(logger *slog.Logger, routes *http.ServeMux, health *routeHealth, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx, stages := serverdiagnostics.WithStages(r.Context())
		creds := captureCredentialLog(r)
		ctx = context.WithValue(ctx, credentialLogContextKey{}, creds)
		r = r.WithContext(ctx)
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK, ctx: r.Context()}
		next.ServeHTTP(rec, r)
		elapsed := time.Since(start)
		streaming := rec.hijacked.Load() || rec.status == http.StatusSwitchingProtocols || isStreamingRoute(r)
		defer health.observe(routePattern(r, routes), rec.status, elapsed, streaming)
		level := accessLogLevel(rec.status, elapsed, streaming)
		if !logger.Enabled(r.Context(), level) {
			return
		}
		sc, _ := r.Context().Value(supportContextKey{}).(supportContext)
		reference := supportReference(r.Context())
		attrs := []any{
			"support_reference", reference,
			"method", r.Method,
			"path", logRoute(r, routes),
			"status", rec.status,
			"duration_ms", elapsed.Milliseconds(),
			// Body bytes only (no headers or TLS): the per-client API byte budget is summed from these.
			"request_bytes", max(r.ContentLength, 0),
			"response_bytes", rec.bytes,
		}
		if ip := resolvedRequestNetwork(r); ip != "" {
			attrs = append(attrs, "client_ip", ip)
		}
		attrs = append(attrs, creds.attrs()...)
		if sc.request != nil {
			if id := sc.request.session.Load(); id != nil {
				attrs = append(attrs, "session_id", *id)
			}
		}
		attrs = append(attrs, "client", logClient(r.UserAgent()))
		if code := sc.marks().Code(); code != "" {
			// The code is otherwise only in the response body, which made account-wide 409s untraceable.
			attrs = append(attrs, "code", code)
		}
		// client stays last of the fixed fields: tools/loadtest/request_mix.py reads it at the end of the line.
		requestLogger(r.Context(), logger, reference).Log(r.Context(), level, "http_request", append(attrs, stages.Attrs()...)...)
	})
}

// slowRequest is the duration past which an answered request is logged like a failed one.
const slowRequest = time.Second

// accessLogLevel keeps failed and slow requests at Info; the rest, about 99% of them, is Debug, which production does not
// write (PAPERBOAT_LOG_LEVEL). As coder (coderd/httpmw/loggermw), netbird (management/server/telemetry/http_api_metrics.go)
// and tailscale (tsweb QuietLoggingIfSuccessful) do. A stream or long poll is held open on purpose, so it is never slow.
func accessLogLevel(status int, elapsed time.Duration, streaming bool) slog.Level {
	if status >= http.StatusBadRequest || elapsed > slowRequest && !streaming {
		return slog.LevelInfo
	}
	return slog.LevelDebug
}

// requestLogger is serverdiagnostics.LoggerWithRequest without a correlation_id equal to the line's support
// reference: the support middleware makes them the same unless the client sent its own, and the copy is dead weight.
func requestLogger(ctx context.Context, logger *slog.Logger, reference string) *slog.Logger {
	if requestID := serverdiagnostics.RequestID(ctx); requestID != "" {
		logger = logger.With("request_id", requestID)
	}
	if correlationID := serverdiagnostics.CorrelationID(ctx); correlationID != "" && correlationID != reference {
		logger = logger.With("correlation_id", correlationID)
	}
	return logger
}

// logClient is the caller's User-Agent for the access log ("paperboat/<version>" from pb, or a browser's), with
// only printable ASCII and at most 80 bytes: request rates per client version are how a polling client is found.
func logClient(userAgent string) string {
	out := make([]byte, 0, min(len(userAgent), 80))
	for i := 0; i < len(userAgent) && len(out) < 80; i++ {
		if c := userAgent[i]; c >= 0x20 && c < 0x7f {
			out = append(out, c)
		}
	}
	return string(out)
}
