// Package app assembles the control-plane server process. New wires the configured database,
// authentication, tunnel, certificate and DNS services, and what the build's edition adds, into one App, and its lifecycle runs
// the supervised background workers (including the leader-elected reconciliation loops), reports
// operational health, and drains dependencies on shutdown. A worker panic becomes a supervised failure
// rather than a crash.
package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
	"github.com/pinksaucepasta/paperboat/server/internal/installation"
	"github.com/pinksaucepasta/paperboat/server/internal/ownstorage"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"log/slog"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/abusereports"
	"github.com/pinksaucepasta/paperboat/server/internal/accessrules"
	"github.com/pinksaucepasta/paperboat/server/internal/accountdeletion"
	"github.com/pinksaucepasta/paperboat/server/internal/accountprefs"
	"github.com/pinksaucepasta/paperboat/server/internal/activity"
	"github.com/pinksaucepasta/paperboat/server/internal/agenttokens"
	"github.com/pinksaucepasta/paperboat/server/internal/analytics"
	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/breakglass"
	"github.com/pinksaucepasta/paperboat/server/internal/browseraccess"
	"github.com/pinksaucepasta/paperboat/server/internal/browseringress"
	"github.com/pinksaucepasta/paperboat/server/internal/browserterminal"
	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/server/internal/carrierauth"
	"github.com/pinksaucepasta/paperboat/server/internal/clientupdate"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/customernotices"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/diagnosticuploads"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
	"github.com/pinksaucepasta/paperboat/server/internal/environment"
	"github.com/pinksaucepasta/paperboat/server/internal/favorites"
	"github.com/pinksaucepasta/paperboat/server/internal/filestorage"
	"github.com/pinksaucepasta/paperboat/server/internal/flowlog"
	pbgithub "github.com/pinksaucepasta/paperboat/server/internal/github"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
	"github.com/pinksaucepasta/paperboat/server/internal/inboxdispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/inspectaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/lazyaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/machinelatency"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/maintenance"
	"github.com/pinksaucepasta/paperboat/server/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/metering"
	"github.com/pinksaucepasta/paperboat/server/internal/mintwithdrawal"
	"github.com/pinksaucepasta/paperboat/server/internal/nativeprivateaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/nodeauth"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/operator"
	"github.com/pinksaucepasta/paperboat/server/internal/operatoractions"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorinfra"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorreporting"
	"github.com/pinksaucepasta/paperboat/server/internal/passkeys"
	"github.com/pinksaucepasta/paperboat/server/internal/peeridentity"
	"github.com/pinksaucepasta/paperboat/server/internal/peersessions"
	"github.com/pinksaucepasta/paperboat/server/internal/phonewake"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/posthogcapture"
	"github.com/pinksaucepasta/paperboat/server/internal/posthogquery"
	"github.com/pinksaucepasta/paperboat/server/internal/privateaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/problems"
	"github.com/pinksaucepasta/paperboat/server/internal/productusage"
	"github.com/pinksaucepasta/paperboat/server/internal/recipes"
	"github.com/pinksaucepasta/paperboat/server/internal/recordings"
	"github.com/pinksaucepasta/paperboat/server/internal/resourceusage"
	"github.com/pinksaucepasta/paperboat/server/internal/retention"
	"github.com/pinksaucepasta/paperboat/server/internal/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/server/internal/signin"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/server/internal/tunneldispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/updates"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
	"github.com/pinksaucepasta/paperboat/shared/configsync"
	installed "github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

func New(opts Options) (*App, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	certificateRuntime := opts.CertificateRuntime
	runtimeTransferred := false
	defer func() {
		if !runtimeTransferred && certificateRuntime != nil {
			_ = certificateRuntime.Close()
		}
	}()
	if certificateRuntime != nil && !opts.Config.Certificates.Enabled {
		return nil, fmt.Errorf("%w: injected runtime requires managed certificates to be enabled", tunnelv1.ErrCertificateRuntimeUnavailable)
	}
	if certificateRuntime != nil && (opts.CertificateWorker != nil || opts.CertificateDistribution != nil) {
		return nil, fmt.Errorf("certificate runtime cannot be combined with legacy certificate options")
	}
	store, err := db.Open(opts.Config.Database)
	if err != nil {
		return nil, err
	}
	store.SetEncryptionKey(opts.Config.Secrets.EncryptionKey)
	if certificateRuntime == nil && opts.Config.Certificates.Enabled {
		certificateRuntime, err = newCertificateRuntime(context.Background(), store, opts.Config)
		if err != nil {
			_ = store.Close()
			return nil, err
		}
	}
	if certificateRuntime != nil {
		opts.CertificateRuntime = certificateRuntime
		opts.CertificateWorker = certificateRuntime.Worker
		opts.CertificateDistribution = certificateRuntime.Distribution.Handler()
	}
	auditWriter := audit.NewWriter(store)
	var parts Parts
	if opts.Edition.Parts != nil {
		if parts, err = opts.Edition.Parts(Core{Config: opts.Config, Store: store, Audit: auditWriter}); err == nil {
			err = parts.check()
		}
		if err != nil {
			_ = store.Close()
			return nil, err
		}
	}
	claim, cancelClaim := context.WithTimeout(context.Background(), opts.Config.HTTP.RequestTimeout)
	err = claimEdition(claim, store, opts.Edition.Parts != nil)
	cancelClaim()
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	if opts.Edition.Parts == nil {
		opts.Config, parts.Billing = opts.Config.WithoutPlans(), planlimits.Everything{}
	}
	if parts.SignIn == nil {
		opts.Logger.Info("people sign in with this server's own accounts")
	}
	tunnelStore, err := tunnelstore.New(store)
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure temporary tunnel store: %w", err)
	}
	cursorKey := sha256.Sum256([]byte("paperboat.tunnel.cursor\x00" + secrets.Split(opts.Config.Secrets.EncryptionKey)[0]))
	tunnelStore.ConfigureTunnelHealth(func(ctx context.Context, accountID, tunnelID string) error {
		return tunnelv1.RefreshHealth(ctx, store.Pool(), accountID, []string{tunnelID}, time.Now().UTC())
	})
	tunnelAPI, err := tunnelapi.NewService(tunnelStore, cursorKey[:])
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure temporary tunnel API: %w", err)
	}
	tunnelRepository, err := tunnelv1.NewRepository(store)
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure tunnel repository: %w", err)
	}
	tunnelStore.ConfigureLeaseDomains(tunnelRepository)
	tunnelLeaseService, err := tunnellease.NewService(tunnelStore, tunnellease.Config{
		EndpointDomain: opts.Config.Tunnel.BaseDomain,
		Tunnels:        tunnelRepository,
	})
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure tunnel lease service: %w", err)
	}
	lazyPolicyService, err := lazyaccess.NewService(store, opts.Config.Tunnel.BaseDomain)
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure lazy policy service: %w", err)
	}
	tunnelEndpointBuilder, err := tunnelv1.NewEndpointBuilder("https://" + opts.Config.Tunnel.BaseDomain)
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure tunnel endpoint builder: %w", err)
	}
	var bandwidthThrottled func(context.Context, string, time.Time) bool // nil without plans
	if parts.PlanSpeeds.Workspace != nil {
		bandwidthThrottled = parts.PlanSpeeds.Workspace.Denied
	}
	tunnelService, err := tunnelv1.NewService(tunnelRepository, tunnelv1.Config{
		EndpointBuilder:    tunnelEndpointBuilder,
		CursorKey:          cursorKey[:],
		BandwidthThrottled: bandwidthThrottled,
		ReservedSubdomains: opts.Config.Tunnel.ReservedSubdomains,
		AddressPolicy:      tunnelv1.AddressPolicy{MoveTimeout: opts.Config.Tunnel.AddressMoveTimeout, Cooldown: opts.Config.Tunnel.AddressCooldown},
	})
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure tunnel service: %w", err)
	}
	tunnelResourceService, err := tunnelv1.NewResourceService(tunnelRepository, tunnelv1.ResourceConfig{
		CursorKey:          cursorKey[:],
		ReservedSubdomains: opts.Config.Tunnel.ReservedSubdomains,
	})
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure tunnel resource service: %w", err)
	}
	trustedLoginOrigins := opts.Config.HTTP.TrustedBrowserOrigins()
	if len(trustedLoginOrigins) == 0 && len(opts.Config.HTTP.AllowedOrigins) == 1 {
		trustedLoginOrigins = opts.Config.HTTP.AllowedOrigins
	}
	secureAuthCookies := publicURLSecure(opts.Config.HTTP.PublicBaseURL)
	if len(trustedLoginOrigins) > 0 {
		secureAuthCookies = publicURLSecure(trustedLoginOrigins[0])
	}
	if opts.Config.Environment == config.EnvironmentProduction {
		secureAuthCookies = true
	}
	authService := auth.NewService(store, auditWriter, parts.SignIn, opts.Config.Secrets.SessionKeys, secureAuthCookies, trustedLoginOrigins...)
	ownAccounts := parts.SignIn == nil
	if ownAccounts {
		authService.UseOwnAccounts()
	} else {
		authService.RequireProviderSessions(opts.Config.Secrets.EncryptionKey)
	}
	// Product analytics: off unless a capture host and key are configured; never blocks a request.
	analyticsCapture := posthogcapture.New(posthogcapture.Config{Current: func(ctx context.Context) (string, string, error) {
		s, err := analytics.Read(ctx, store.Pool())
		return s.EventsHost, s.EventsKey, err
	}})
	authService.SetAnalytics(analyticsCapture)
	if err := authService.ConfigureSessions(opts.Config.BrowserSessions); err != nil {
		_ = store.Close()
		return nil, err
	}
	// Operator credentials and sessions are independent of customer identities.
	deviceAuthService := auth.NewDeviceService(store, auditWriter, opts.Config.CLIAuth, opts.Config.Secrets.SessionKeys)
	deviceAuthService.ConfigureAuthorizationEncryptionKey(opts.Config.Secrets.EncryptionKey)
	if ownAccounts {
		deviceAuthService.UseOwnAccounts()
	}
	githubService := pbgithub.NewService(store, auditWriter, githubClient(opts.Config), opts.Config)
	if opts.Config.Secrets.GitHubAppPrivateKey != "" {
		appTokens, err := pbgithub.NewAppTokens(opts.Config.Providers.GitHub.BaseURL, opts.Config.GitHub.AppID, opts.Config.Secrets.GitHubAppPrivateKey, ProviderHTTPClient("github", opts.Config.HTTP.RequestTimeout))
		if err != nil {
			_ = store.Close()
			return nil, err
		}
		githubService.SetAppTokens(appTokens)
	}
	if ownAccounts {
		githubService.UseStoredApp(ProviderHTTPClient("github", opts.Config.HTTP.RequestTimeout))
	}
	mintKeys, err := mintKeyProvider(opts.Config)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	// Read before the first request: a server that starts while maintenance is on refuses from the start.
	maintenanceMode := maintenance.New(store, opts.Config.StateDirectory, opts.Logger)
	maintenanceContext, cancelMaintenance := context.WithTimeout(context.Background(), opts.Config.HTTP.RequestTimeout)
	err = maintenanceMode.Refresh(maintenanceContext)
	cancelMaintenance()
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	mintWithdrawals := mintwithdrawal.NewWatcher(store.Pool(), store.Direct(), mintKeys)
	withdrawalContext, cancelWithdrawals := context.WithTimeout(context.Background(), opts.Config.HTTP.RequestTimeout)
	err = mintWithdrawals.Apply(withdrawalContext)
	cancelWithdrawals()
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	inboxDispatcher, err := inboxdispatch.New(inboxdispatch.Config{
		DB:     store,
		Signer: mintKeys,
		Issuer: normalizeHelperIssuer(opts.Config.HTTP.PublicBaseURL),
		Client: helperHTTPClient(store, opts.Config.HTTP.RequestTimeout),
	})
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure inbox dispatcher: %w", err)
	}
	tunnelDispatcher, err := tunneldispatch.New(tunneldispatch.Config{
		DB:     store,
		Signer: mintKeys,
		Issuer: normalizeHelperIssuer(opts.Config.HTTP.PublicBaseURL),
		Client: helperHTTPClient(store, opts.Config.HTTP.RequestTimeout),
	})
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure tunnel dispatcher: %w", err)
	}
	draining := new(atomic.Bool)
	warmed := new(atomic.Bool)
	checker := readinessChecker{edition: parts.Ready, db: store, maintenance: maintenanceMode, draining: draining, warmed: warmed}
	flowLog := flowlog.New(store, opts.Config.Business)
	userMachineService := usermachines.New(store, auditWriter, usermachines.Policy{Flows: flowLog, ExpiredAccessSessionRetention: opts.Config.UserMachines.ExpiredAccessSessionRetention, PairingLifetime: opts.Config.UserMachines.PairingLifetime, OfflineAfter: opts.Config.UserMachines.OfflineAfter, AllowedPlatforms: opts.Config.UserMachines.AllowedPlatforms, TerminalCreateMaxAttempts: opts.Config.TerminalSessions.MaxAttemptsBeforeAlert, TerminalOperationMaxAge: opts.Config.TerminalSessions.OperationMaxAge}, parts.Billing)
	teamInboxService, err := teaminbox.New(store, opts.Config.Access.FileTransfer)
	deviceAuthService.SetEnroller(usermachines.DeviceEnroller{Service: userMachineService})
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure Team Inbox: %w", err)
	}
	teamInboxService.ConfigureVaultIssuer(config.NormalizeIssuer(opts.Config.HTTP.PublicBaseURL))
	userMachineService.ConfigureTeamInbox(teamInboxService)
	mailService := &transactionalmail.Service{DB: store, Policy: opts.Config.Mail}
	teamInboxReceiptWorker, err := teaminbox.NewReceiptWorker(teamInboxService, &teaminbox.SMTPReceiptSender{Mail: mailService}, time.Second)
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure Team Inbox receipt delivery: %w", err)
	}
	userMachineService.ConfigureInstallationEncryption(opts.Config.Secrets.EncryptionKey)
	phoneWaker, err := phonewake.New(opts.Config.Secrets.EncryptionKey, config.NormalizeIssuer(opts.Config.HTTP.PublicBaseURL))
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure app wake-ups: %w", err)
	}
	userMachineService.ConfigurePhoneWaker(phoneWaker.Wake)
	if len(opts.Config.Secrets.SessionKeys) > 0 {
		userMachineService.ConfigureCLIAuth(opts.Config.CLIAuth.ClientID, opts.Config.CLIAuth.AllowedScopes, opts.Config.CLIAuth.AccessTokenLifetime, opts.Config.CLIAuth.RefreshTokenLifetime, opts.Config.Secrets.SessionKeys[0])
	}
	userMachineService.ConfigureFileTransfer(opts.Config.Access.FileTransfer.Published())
	userMachineService.ConfigureTerminalSessions(mintKeys, helperHTTPClient(store, opts.Config.TerminalSessions.OperationTimeout))
	userMachineService.ConfigureMachineControl(mintKeys, normalizeHelperIssuer(opts.Config.HTTP.PublicBaseURL))
	publicBaseURL := strings.TrimRight(config.NormalizeIssuer(opts.Config.HTTP.PublicBaseURL), "/")
	userMachineService.ConfigureBootstrapCommand(opts.Config.InstallCommand())
	if err := userMachineService.ConfigureRuntimeRoute(opts.Config.RuntimeBaseDomain, opts.Config.UserMachines.RuntimeListenPort); err != nil {
		return nil, err
	}

	var releaseFileHandler http.Handler
	if strings.TrimSpace(opts.Config.ReleaseDirectory) != "" {
		releaseFileHandler, err = httpapi.NewReleaseFiles(opts.Config.ReleaseDirectory)
		if err != nil {
			return nil, fmt.Errorf("configure release directory: %w", err)
		}
	}
	enrollmentService := controlplane.NewEnrollmentService(store, mintKeys, auditWriter, config.NormalizeIssuer(opts.Config.HTTP.PublicBaseURL), opts.Config.Secrets.EncryptionKey)
	machineEventHub := machineevents.NewHub(store.Pool(), store.Direct())
	deviceAuthService.EndHeldPollsOn(machineEventHub.DrainSignal())
	machineEventSigning, err := httpapi.NewMachineEventSigning(mintKeys, publicBaseURL)
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure machine event signing: %w", err)
	}
	runtimeRepository := metering.NewRuntimeRepository(store, opts.Config.UserMachines.OfflineAfter/2, opts.Config.ConfigSync.StaleHeartbeatAfter)
	runtimeRepository.Events = machineEventHub
	enrollmentService.RememberWaitIdentities(machineEventHub)
	machineEventsHandler, err := httpapi.NewMachineEventsHandler(machineEventHub, enrollmentService, machineEventSigning, runtimeRepository)
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure machine events: %w", err)
	}
	userMachineService.ConfigureHelperEnrollment(func(ctx context.Context, actorID, operationKey, environmentID string, lifetime time.Duration) (usermachines.HelperEnrollmentGrant, error) {
		grant, err := enrollmentService.Issue(ctx, actorID, operationKey, environmentID, lifetime)
		return usermachines.HelperEnrollmentGrant{EnrollmentID: grant.EnrollmentID, HelperID: grant.HelperID, Credential: grant.Credential, ExpiresAt: grant.ExpiresAt}, err
	})
	userMachineService.ConfigureHelperRecovery(func(ctx context.Context, actorID, operationKey, environmentID, helperID string, lifetime time.Duration) (usermachines.HelperEnrollmentGrant, error) {
		grant, err := enrollmentService.RecoverHelper(ctx, actorID, operationKey, environmentID, helperID, lifetime)
		return usermachines.HelperEnrollmentGrant{EnrollmentID: grant.EnrollmentID, HelperID: grant.HelperID, Credential: grant.Credential, ExpiresAt: grant.ExpiresAt}, err
	})
	userMachineService.ConfigureAuthenticatedHelperEnrollment(
		func(ctx context.Context, actorID, operationKey, environmentID string, lifetime time.Duration, guard usermachines.HelperEnrollmentAuthorityGuard) (usermachines.HelperEnrollmentGrant, error) {
			return usermachines.PersistAuthenticatedHelperEnrollment(ctx, store, environmentID, guard, func(ctx context.Context) (usermachines.HelperEnrollmentGrant, error) {
				grant, err := enrollmentService.Issue(ctx, actorID, operationKey, environmentID, lifetime)
				return usermachines.HelperEnrollmentGrant{EnrollmentID: grant.EnrollmentID, HelperID: grant.HelperID, Credential: grant.Credential, ExpiresAt: grant.ExpiresAt}, err
			})
		},
		func(ctx context.Context, actorID, operationKey, environmentID, helperID string, lifetime time.Duration, guard usermachines.HelperEnrollmentAuthorityGuard) (usermachines.HelperEnrollmentGrant, error) {
			return usermachines.PersistAuthenticatedHelperEnrollment(ctx, store, environmentID, guard, func(ctx context.Context) (usermachines.HelperEnrollmentGrant, error) {
				grant, err := enrollmentService.RecoverHelper(ctx, actorID, operationKey, environmentID, helperID, lifetime)
				return usermachines.HelperEnrollmentGrant{EnrollmentID: grant.EnrollmentID, HelperID: grant.HelperID, Credential: grant.Credential, ExpiresAt: grant.ExpiresAt}, err
			})
		},
	)
	configAssignmentService := controlplane.NewConfigAssignmentService(store, auditWriter, opts.Config.ConfigSync.WarningRevision)
	configAssignmentService.SetTeamRepositoryCheck(func(ctx context.Context, userID, repositoryID, token string) (controlplane.TeamRepositoryGrant, error) {
		if token != "" {
			repository, err := githubService.TeamTokenRepository(ctx, repositoryID, token)
			return controlplane.TeamRepositoryGrant{SealedToken: repository.Sealed, TokenExpiresAt: repository.ExpiresAt, RepositoryID: repository.ID, DisplayName: repository.Owner + "/" + repository.Name,
				CloneURL: repository.CloneURL, Branch: repository.DefaultBranch}, err
		}
		repository, err := githubService.TeamRepository(ctx, userID, repositoryID)
		return controlplane.TeamRepositoryGrant{InstallationID: repository.InstallationID, RepositoryID: repository.ID, DisplayName: repository.Owner + "/" + repository.Name,
			CloneURL: repository.CloneURL, Branch: repository.DefaultBranch}, err
	})
	configAssignmentService.SetRepositoryResolver(controlplane.ConfigRepositoryResolverFunc(func(ctx context.Context, userID, provider, externalID string) (controlplane.ConfigRepositoryConnection, error) {
		if provider != "github" || githubService == nil {
			return controlplane.ConfigRepositoryConnection{}, controlplane.ErrAssignmentForbidden
		}
		repository, accountID, resolveErr := githubService.ResolvePrivateRepository(ctx, userID, externalID)
		if resolveErr != nil {
			return controlplane.ConfigRepositoryConnection{}, resolveErr
		}
		return controlplane.ConfigRepositoryConnection{
			ProviderAccountID: accountID, ExternalRepositoryID: repository.ID,
			DisplayName: repository.Owner + "/" + repository.Name, CloneURL: repository.CloneURL, PublishURL: repository.CloneURL,
			DefaultBranch: repository.DefaultBranch, AuthorizationRef: "github-user:" + userID,
			CredentialCapability: "provider_user_repository",
		}, nil
	}))
	configAssignmentService.SetRepositoryCatalog(func(ctx context.Context, userID, cursor string, limit int) (controlplane.ConfigRepositoryCandidatePage, error) {
		if githubService == nil {
			return controlplane.ConfigRepositoryCandidatePage{}, controlplane.ErrAssignmentUnavailable
		}
		listed, err := githubService.RepositoryInventory(ctx, userID, cursor, limit, true)
		if err != nil {
			return controlplane.ConfigRepositoryCandidatePage{}, err
		}
		page := controlplane.ConfigRepositoryCandidatePage{Items: make([]controlplane.ConfigRepositoryCandidate, 0, len(listed.Items)), NextCursor: listed.NextCursor, Failed: listed.Failed}
		for _, repository := range listed.Items {
			page.Items = append(page.Items, controlplane.ConfigRepositoryCandidate{Provider: "github", ExternalID: repository.ID, DisplayName: repository.Owner + "/" + repository.Name, DefaultBranch: repository.DefaultBranch})
		}
		return page, nil
	})
	configCredentialService := controlplane.NewConfigCredentialService(store, mintKeys, config.NormalizeIssuer(opts.Config.HTTP.PublicBaseURL), opts.Config.Secrets.EncryptionKey)
	configCredentialService.SetWarningRevision(opts.Config.ConfigSync.WarningRevision)
	configLeaseService := controlplane.NewConfigLeaseService(store, auditWriter)
	configLeaseService.ConfigureAuthentication(enrollmentService, mintKeys, config.NormalizeIssuer(opts.Config.HTTP.PublicBaseURL), opts.Config.ConfigSync.WarningRevision)
	configStatusService := controlplane.NewConfigStatusService(store, enrollmentService, opts.Config.ConfigSync.SummaryLimit)
	configStatusService.SetAccountPolicy(opts.Config.ConfigSync)
	configRepositoryAccessService := controlplane.NewConfigRepositoryAccessService(store, configLeaseService,
		controlplane.ConfigRepositoryAccessIssuerFuncs{
			Issue: func(ctx context.Context, userID, providerAccountID, repositoryID, contentsPermission string) (controlplane.ScopedRepositoryCredential, error) {
				issued, issueErr := githubService.IssueUserRepositoryAccess(ctx, userID, providerAccountID, repositoryID, contentsPermission)
				if errors.Is(issueErr, pbgithub.ErrRepositoryUnreachable) {
					issueErr = errors.Join(controlplane.ErrConfigRepositoryUnreachable, issueErr)
				}
				return controlplane.ScopedRepositoryCredential{Token: issued.Token, ExpiresAt: issued.ExpiresAt}, issueErr
			},
			ReadShared: func(ctx context.Context, userID, providerAccountID, repositoryID, branch string) (*configsync.SharedFile, error) {
				file, ok, readErr := githubService.ReadRepositoryFile(ctx, userID, providerAccountID, repositoryID, branch, configsync.SharedFilePath)
				if errors.Is(readErr, pbgithub.ErrRepositoryUnreachable) {
					readErr = errors.Join(controlplane.ErrConfigRepositoryUnreachable, readErr)
				}
				if !ok || readErr != nil {
					return nil, readErr
				}
				return &configsync.SharedFile{Revision: file.Commit, Content: file.Content}, nil
			},
			ReadSharedWithToken: func(ctx context.Context, token, repositoryID, branch string) (*configsync.SharedFile, error) {
				file, readErr := githubService.ReadRepositoryFileWithToken(ctx, token, repositoryID, branch, configsync.SharedFilePath)
				if errors.Is(readErr, pbgithub.ErrRepositoryUnreachable) {
					readErr = errors.Join(controlplane.ErrConfigRepositoryUnreachable, readErr)
				}
				if readErr != nil {
					return nil, readErr
				}
				return &configsync.SharedFile{Revision: file.Commit, Content: file.Content}, nil
			},
			IssueTeamToken: func(ctx context.Context, sealedToken []byte, repositoryID string) (controlplane.ScopedRepositoryCredential, error) {
				issued, issueErr := githubService.IssueTeamTokenAccess(ctx, sealedToken, repositoryID)
				if errors.Is(issueErr, pbgithub.ErrRepositoryUnreachable) {
					issueErr = errors.Join(controlplane.ErrConfigRepositoryUnreachable, issueErr)
				}
				return controlplane.ScopedRepositoryCredential{Token: issued.Token, ExpiresAt: issued.ExpiresAt}, issueErr
			},
			ReadTeamShared: func(ctx context.Context, sealedToken []byte, repositoryID, branch string) (*configsync.SharedFile, error) {
				file, readErr := githubService.ReadTeamTokenFile(ctx, sealedToken, repositoryID, branch, configsync.SharedFilePath)
				if errors.Is(readErr, pbgithub.ErrRepositoryUnreachable) {
					readErr = errors.Join(controlplane.ErrConfigRepositoryUnreachable, readErr)
				}
				if readErr != nil {
					return nil, readErr
				}
				return &configsync.SharedFile{Revision: file.Commit, Content: file.Content}, nil
			},
			IssueTeam: func(ctx context.Context, installationID int64, repositoryID string) (controlplane.ScopedRepositoryCredential, error) {
				issued, issueErr := githubService.IssueTeamRepositoryAccess(ctx, installationID, repositoryID)
				if errors.Is(issueErr, pbgithub.ErrRepositoryUnreachable) {
					issueErr = errors.Join(controlplane.ErrConfigRepositoryUnreachable, issueErr)
				}
				return controlplane.ScopedRepositoryCredential{Token: issued.Token, ExpiresAt: issued.ExpiresAt}, issueErr
			},
		}, opts.Config.Secrets.EncryptionKey)
	configRuntimeService := controlplane.NewConfigRuntimeService(store, configLeaseService, opts.Config.ConfigSync)
	configConflictService := controlplane.NewConfigConflictService(store, configLeaseService, auditWriter)
	controlDiagnostics := controlplane.NewDiagnosticsService(store)
	operationRecovery := controlplane.NewOperationRecoveryService(store, auditWriter)
	peerIdentityRepository, err := peeridentity.NewSQLRepository(store, auditWriter)
	if err != nil {
		return nil, err
	}
	peerIdentityService, err := peeridentity.NewService(peerIdentityRepository)
	if err != nil {
		return nil, err
	}
	// Environment management reuses only the public account-root resolver. The general
	// server encryption key is deliberately never passed to ENV code.
	environmentVariableService := environment.NewService(store, config.NormalizeIssuer(opts.Config.HTTP.PublicBaseURL))
	peerNetworkService, err := peersessions.NewNetworkService(store, mintKeys, config.NormalizeIssuer(opts.Config.HTTP.PublicBaseURL))
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure peer network authority: %w", err)
	}
	nativePrivateResolver, err := nativeprivateaccess.NewSQLResolver(store)
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure native private target resolver: %w", err)
	}
	nativePrivateResolver.AdmissionLifetime = opts.Config.CLIAuth.MintProofLifetime
	nativePrivateResolver.Flows = flowLog
	nativePrivateService := &nativeprivateaccess.Service{Audit: auditWriter, Resolver: nativePrivateResolver, Signer: mintKeys, Issuer: config.NormalizeIssuer(opts.Config.HTTP.PublicBaseURL)}
	managedSSHRepository, err := managedssh.NewSQLRepository(store, auditWriter)
	if err != nil {
		return nil, err
	}
	managedSSHRepository.WithMachineReplacer(userMachineService)
	managedSSHService, err := managedssh.NewService(managedSSHRepository, managedssh.CertificateConfig{EncryptionKey: opts.Config.Secrets.EncryptionKey, Validity: opts.Config.ManagedSSH.CertificateValidity})
	if err != nil {
		return nil, err
	}
	fileStorage := &ownstorage.Storage{DB: store, Timeout: opts.Config.HTTP.RequestTimeout}
	if d := opts.Config.Diagnostics; d.ObjectEndpoint != "" {
		fileStorage.Here = &ownstorage.Place{Endpoint: d.ObjectEndpoint, Region: d.ObjectRegion, Bucket: d.ObjectBucket, PathStyle: d.ForcePathStyle,
			AccessKey: opts.Config.Secrets.DiagnosticsAccessKey, SecretKey: opts.Config.Secrets.DiagnosticsSecretKey, InternalAddress: d.ObjectInternalAddress}
	}
	diagnosticRepository, err := diagnosticuploads.NewSQLRepository(store, auditWriter)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	diagnosticUploadService, err := diagnosticuploads.New(diagnosticRepository, diagnosticuploads.ServerStorage{Storage: fileStorage})
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	if err = diagnosticUploadService.SetDailyByteLimits(diagnosticuploads.DailyByteLimits{Machine: opts.Config.RateLimits.DiagnosticUploadMachineBytesPerDay, Account: opts.Config.RateLimits.DiagnosticUploadAccountBytesPerDay}); err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("diagnostic upload daily byte limits must each fit one %d-byte bundle: %w", diagnosticuploads.MaximumBundleBytes, err)
	}
	selfhostService := selfhost.New(store, opts.Config.Secrets.EncryptionKey)
	if opts.Config.SelfhostAllowPrivateIngress {
		selfhostService.AllowPrivateIngress()
	}
	selfhostService.ControlURL = publicBaseURL
	selfhostService.Global = selfhost.GlobalNode{TunnelDomain: opts.Config.Tunnel.BaseDomain, RuntimeDomain: opts.Config.RuntimeBaseDomain}
	if opts.Config.Certificates.Enabled && opts.Config.Certificates.ManageEdgeWildcards && opts.Config.UsesDNS() {
		publisher, err := NewEdgeDNSReconciler(store, opts.Config)
		if err != nil {
			return nil, err
		}
		selfhostService.Names = newNodeNames(store, opts.Config, publisher)
	}
	trustService := controlplane.NewEdgeService(store, opts.Config.Secrets.EdgeControlCredential)
	trustService.SetSigner(mintKeys)
	selfhostService.TrustDocuments = trustService.TrustDocuments
	infrastructureService := operatorinfra.NewService(store, opts.Config.Secrets.EncryptionKey)
	nodeCredentials := nodeauth.Composite{selfhostService}
	var edgeControlHandler http.Handler
	var edgeControlService *controlplane.EdgeService
	if opts.Config.Secrets.EdgeControlCredential != "" {
		edgeControlService = controlplane.NewEdgeService(store, opts.Config.Secrets.EdgeControlCredential)
		edgeControlService.SetNodeCredentials(nodeCredentials)
		distribution := opts.CertificateDistribution
		if distribution == nil {
			distribution = tunnelcert.DisabledDistributionHandler()
		}
		edgeControlService.SetCertificateDistribution(distribution)
		edgeControlService.SetMissing(http.HandlerFunc(httpapi.NotOnThisServer))
		if opts.CertificateRuntime != nil && opts.CertificateRuntime.HTTP01 != nil {
			edgeControlService.SetHTTP01Responses(opts.CertificateRuntime.HTTP01)
		}
		edgeControlService.SetScopedBandwidthDebiter(parts.Billing)
		edgeControlService.SetAuditWriter(auditWriter)
		edgeControlService.SetSigner(mintKeys)
		edgeControlHandler = edgeControlService.Handler()
	}
	leaseAttachmentMachineVerifier, err := httpapi.NewLeaseAttachmentMachineProofVerifier(enrollmentService)
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure tunnel carrier machine verifier: %w", err)
	}
	lazyActivator := &lazyaccess.Activator{DB: store, Leases: tunnelLeaseService, Tunnels: tunnelService, OwnerLease: machineservices.LeaseFor(opts.Config.UserMachines.OfflineAfter)}
	inspectorHandlers := &httpapi.InspectorHandlers{Access: inspectaccess.NewService(store), Machine: leaseAttachmentMachineVerifier}
	var browserAccessHandlers *httpapi.BrowserAccessHandlers
	var runtimeAttachmentHandler http.Handler
	var privateAccessAuthorizeHandler http.Handler
	var privateAccessGrantHandler http.Handler
	var privateAccessRoutesHandler http.Handler
	if opts.Config.Secrets.EdgeControlCredential != "" {
		leaseEdgeVerifier, verifierErr := carrierauth.NewDBLeaseEdgeRequestVerifier(store, opts.Config.Secrets.EdgeControlCredential)
		if verifierErr != nil {
			_ = store.Close()
			return nil, fmt.Errorf("configure tunnel carrier edge verifier: %w", verifierErr)
		}
		leaseEdgeVerifier.SetNodeCredentials(nodeCredentials)
		runtimeAttachmentHandler = &runtimeattachment.Handler{Service: &runtimeattachment.Service{DB: store, Events: machineEventHub, CarrierDown: func(ctx context.Context, tx *db.Tx, accountID string, tunnelIDs []string) error {
			return tunnelv1.RefreshHealth(ctx, tx, accountID, tunnelIDs, time.Now().UTC())
		}}, Machine: leaseAttachmentMachineVerifier, Edge: leaseEdgeVerifier, OriginHealth: tunnelRepository,
			Attachments: ratelimit.New(opts.Config.RateLimits.MachineCarrierAttachmentPerMinute, opts.Config.RateLimits.MachineCarrierAttachmentBurst, opts.Config.RateLimits.MaxClients), Loops: ratelimit.NewPerHour(1, 1, opts.Config.RateLimits.MaxClients)}
		if len(trustedLoginOrigins) > 0 {
			newBrowserService := browseraccess.NewService
			if opts.Config.Environment != config.EnvironmentProduction {
				newBrowserService = browseraccess.NewDevelopmentService
			}
			browserService, browserErr := newBrowserService(store, trustedLoginOrigins[0])
			if browserErr != nil {
				_ = store.Close()
				return nil, fmt.Errorf("configure browser authority: %w", browserErr)
			}
			if err := browserService.ConfigureSessions(opts.Config.BrowserSessions); err != nil {
				_ = store.Close()
				return nil, err
			}
			browserService.MachineServiceDomain = opts.Config.Tunnel.BaseDomain
			browserService.ConfigureBegin(opts.Config.RateLimits)
			browserAccessHandlers = &httpapi.BrowserAccessHandlers{Lazy: lazyActivator, Access: browserService, Ingress: &browseringress.Service{DB: store, Access: browserService, Quota: parts.Billing, Visitor: mintKeys, Issuer: config.NormalizeIssuer(opts.Config.HTTP.PublicBaseURL)}, Edge: leaseEdgeVerifier, Machine: leaseAttachmentMachineVerifier}
		}
		privateAccessProduction, productionErr := privateaccess.NewProduction(
			store, mintKeys,
			config.NormalizeIssuer(opts.Config.HTTP.PublicBaseURL), enrollmentService,
			privateaccess.LeaseEdgeVerifierAdapter{Verifier: leaseEdgeVerifier},
			privateaccess.AuditWriterSink{Writer: auditWriter}, parts.Billing,
		)
		if productionErr != nil {
			_ = store.Close()
			return nil, fmt.Errorf("configure private access: %w", productionErr)
		}
		if browserAccessHandlers != nil {
			browserAccessHandlers.Ingress.Native = privateAccessProduction.Service
		}
		privateAccessAuthorizeHandler = privateAccessProduction.AuthorizeHTTP
		privateAccessGrantHandler = privateAccessProduction.GrantIssueHTTP
		privateAccessRoutesHandler = privateAccessProduction.AccessorRoutes
	}
	telemetryMetrics := telemetry.NewMetrics()
	serverdiagnostics.Bind(telemetryMetrics)
	nodeFloors := map[string]*clientupdate.Service{}
	nodeFloorAPIs := map[string]httpapi.ClientUpdatePolicyAPI{}
	for _, component := range []string{"pbh", "edge", "relay"} {
		nodeFloors[component] = clientupdate.NewNode(store, auditWriter, opts.Config.ReleaseDirectory, component)
		nodeFloorAPIs[component] = nodeFloors[component]
	}
	if edgeControlService != nil {
		edgeControlService.SetUpdateFloors(map[string]controlplane.NodeUpdateFloor{"edge": nodeFloors["edge"], "relay": nodeFloors["relay"]})
		edgeControlService.SetRelayMetrics(telemetryMetrics)
		edgeControlService.SetIngressLimits(opts.Config.EdgeIngressLimits)
		edgeControlService.SetFairUse(opts.Config.Billing.FairUse)
		edgeControlService.SetPlanSpeeds(parts.PlanSpeeds)
	}
	telemetryHealth, telemetryErr := telemetry.NewHealthTracker(time.Now)
	if telemetryErr != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure telemetry health: %w", telemetryErr)
	}
	telemetryRouteMetrics := telemetry.NewMetricsWithLimit(4096)
	telemetryHTTP := &telemetry.HTTPObserver{
		Metrics: telemetryMetrics,
		Routes:  telemetryRouteMetrics,
		Identity: func(ctx context.Context) (string, string) {
			return serverdiagnostics.RequestID(ctx), serverdiagnostics.CorrelationID(ctx)
		},
	}
	telemetryProducer := &telemetry.Producer{Metrics: telemetryMetrics, Health: telemetryHealth, Now: time.Now}
	telemetryDiagnostics, telemetryErr := telemetry.NewDiagnostics(telemetry.DiagnosticsConfig{
		Metrics: telemetryMetrics,
		Health:  telemetryHealth,
		Now:     time.Now,
	})
	if telemetryErr != nil {
		_ = store.Close()
		return nil, fmt.Errorf("configure telemetry diagnostics: %w", telemetryErr)
	}
	if opts.CertificateWorker != nil {
		if err = opts.CertificateWorker.SetTelemetryObserver(certificateTelemetry(telemetryProducer)); err != nil {
			_ = store.Close()
			return nil, fmt.Errorf("configure certificate telemetry: %w", err)
		}
	}
	if certificateRuntime != nil && certificateRuntime.PlatformWorker != nil {
		if err = certificateRuntime.PlatformWorker.SetTelemetryObserver(certificateTelemetry(telemetryProducer)); err != nil {
			_ = store.Close()
			return nil, fmt.Errorf("configure platform certificate telemetry: %w", err)
		}
	}
	machineServices := machineservices.New(store, opts.Config.LocalAccessBaseDomain)
	machineServices.Lease = machineservices.LeaseFor(opts.Config.UserMachines.OfflineAfter)
	supportStore, err := supportreport.NewSQLStore(store)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	trackerTransport := operatorreporting.Inside(opts.Config.Reporting.TrackerHost, opts.Config.Reporting.InternalAddress)
	supportService, err := supportreport.New(supportStore, supportreport.Config{Transport: trackerTransport, Projects: opts.Config.Secrets.SentryProjectDSNs, Enabled: opts.Config.Reporting.Enabled, DSN: opts.Config.Secrets.SentryDSN, Release: opts.Config.Reporting.Release, Environment: string(opts.Config.Environment), Region: opts.Config.Reporting.Region, Instance: opts.Config.Reporting.Instance, LogsEnabled: opts.Config.Reporting.LogsEnabled, MetricsEnabled: opts.Config.Reporting.MetricsEnabled, TracesSampleRate: opts.Config.Reporting.TracesSampleRate, PlatformMetricNames: serverdiagnostics.MetricNames()})
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	supportService.SetLogger(opts.Logger)
	if edgeControlService != nil {
		edgeControlService.SetNodeReports(supportService)
	}
	reporterTransferred := false
	defer func() {
		if !reporterTransferred {
			supportService.Close()
		}
	}()
	store.SetQueryObserver(func(ctx context.Context) (context.Context, func(string)) {
		return supportService.Begin(ctx, "database_operation", "", "")
	})
	supportService.SetSnapshot(func() {
		supportService.RegistrySnapshot(telemetry.TypedSamples(telemetryMetrics))
		supportService.PlatformSnapshot(serverdiagnostics.MetricsSnapshot())
		stats := store.Pool().Stat()
		supportService.Gauge("paperboat.database.connections", float64(stats.TotalConns()))
		supportService.Gauge("paperboat.database.acquired", float64(stats.AcquiredConns()))
		supportService.Gauge("paperboat.database.idle", float64(stats.IdleConns()))
		supportService.Gauge("paperboat.database.acquire_wait_seconds_snapshot", stats.AcquireDuration().Seconds())
		supportService.Gauge("paperboat.database.acquire_canceled_snapshot", float64(stats.CanceledAcquireCount()))
		supportService.Gauge("paperboat.runtime.goroutines", float64(runtime.NumGoroutine()))
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		supportService.Gauge("paperboat.runtime.heap_bytes", float64(memory.HeapAlloc))
	})
	teamService := teams.NewService(store)
	teamService.ConfigureMail(opts.Config.Mail)
	teamService.ConfigurePolicy(opts.Config.WorkspacePolicy)
	operatorActions := operatoractions.NewService(store)
	operatorActions.ConfigureMail(opts.Config.Mail)
	var abuseReports *abusereports.Service
	if !ownAccounts {
		abuseReports = abusereports.New(store)
		abuseReports.ConfigureMail(opts.Config.Mail)
	}
	customerNotices := customernotices.New(store)
	customerNotices.ConfigureMail(opts.Config.Mail)
	emailpolicy.Configure(opts.Config.HTTP.BrowserLoginOrigin)
	planlimits.Configure(opts.Config.Billing.Limits, consoleBillingURL(opts.Config.Mail.ConsoleOrigin))
	planlimits.ConfigureSDKRates(opts.Config.RateLimits)
	userMachineService.ConfigureRuntimeQuota(parts.Billing)

	operatorService := operator.NewService(store)
	if err := operatorService.SetHostStaleAfter(opts.Config.UserMachines.OfflineAfter); err != nil {
		_ = store.Close()
		return nil, err
	}
	operatorService.SetNodeCapacity(opts.Config.NodeCapacity)
	operatorService.SetReleaseDirectory(opts.Config.ReleaseDirectory)
	resourceUsageService := resourceusage.New(store)
	resourceUsageService.Analytics = analyticsCapture
	productUses := productusage.NewRecorder(store)
	analyticsSources := analytics.Sources{Own: productusage.NewReader(store),
		PostHog: &posthogquery.Live{Current: func(ctx context.Context) (posthogquery.Config, error) { return analytics.Query(ctx, store) }}}
	resourceUsageService.Uses = productUses
	resourceUsageService.Debiter = parts.Billing
	recordingService := recordings.New(store, opts.Config.Recordings, mintKeys, config.NormalizeIssuer(opts.Config.HTTP.PublicBaseURL))
	teamBuckets := teambucket.New(store, opts.Config.Secrets.EncryptionKey)
	fileStorageSetting := &filestorage.Service{Storage: fileStorage, Logger: opts.Logger}
	if opts.Config.Billing.Limits.NoPlans {
		teamBuckets.WithoutPlans(fileStorage)
		fileStorageSetting.Origins = opts.Config.HTTP.AllowedOrigins // browsers read recordings straight from the bucket
	}
	recordingService.SetBuckets(teamBuckets)
	teamInboxService.SetBuckets(teamBuckets)
	browserTerminalGateway := &browserterminal.Gateway{
		AdmissionLifetime: opts.Config.CLIAuth.MintProofLifetime,
		MaxPerSession:     func() int { return planlimits.TeamCeiling(planlimits.BrowserTerminals) },
		RecordUsageAdmission: func(ctx context.Context, attachment, machine, terminal, node, actor string, expires time.Time) error {
			// File transfers through the terminal count toward the workspace's allowance: the edge reports their bytes under this attachment.
			if err := userMachineService.AdmitBrowserTerminalIngress(ctx, attachment, machine, actor, node, expires); err != nil {
				return err
			}
			return resourceUsageService.RecordBrowserAdmission(ctx, attachment, machine, terminal, node, actor, expires)
		},
		RecordUsageAttached: resourceUsageService.RecordBrowserAttached,
		RecordChannelUsage: func(ctx context.Context, attachment, machine, node, actor string, expires time.Time) error {
			if err := userMachineService.AdmitBrowserTerminalIngress(ctx, attachment, machine, actor, node, expires); err != nil {
				return err
			}
			return resourceUsageService.RecordBrowserChannel(ctx, attachment, machine, node, actor, expires)
		},
		RecordChannelFlow: func(ctx context.Context, attachment, machine, node, actor string, expires time.Time) {
			flowLog.Later(ctx, "http_terminal", func(ctx context.Context) error {
				return resourceUsageService.RecordBrowserFlow(ctx, attachment, machine, node, actor, expires)
			})
		},
		RecordUsageResumed: func(ctx context.Context, attachment, terminal, node string, since, until time.Time) error {
			err := resourceUsageService.ResumeBrowserAttached(ctx, attachment, terminal, node, since, until)
			if errors.Is(err, resourceusage.ErrDenied) {
				return browserterminal.ErrForbidden
			}
			return err
		},
		RecordUsageDetached: resourceUsageService.RecordBrowserDetached,
		Tickets:             browserterminal.TicketStore{DB: store},
		HoldsCarrier:        browserterminal.CarrierHolder{DB: store}.Holds,
		Authorizer:          browserterminal.MachineAuthorizer{Service: userMachineService, Inspector: inspectorHandlers.Access, Recordings: recordingService},
		SenderNames:         userMachineService.SenderNames,
		Signer:              mintKeys,
		Issuer:              normalizeHelperIssuer(opts.Config.HTTP.PublicBaseURL),
		AllowedOrigins:      append([]string(nil), opts.Config.HTTP.AllowedOrigins...),
	}
	if edgeControlService != nil {
		edgeControlService.SetBrowserTerminalGateway(browserTerminalGateway)
	}
	activityLog := activity.New(store, opts.Config.Business)
	apiTokens := apitokens.New(store, auditWriter, opts.Config.APITokens, opts.Config.Secrets.EncryptionKey)
	recipeService := recipes.New(store, auditWriter, userMachineService.Delete)
	accountDeletion := accountdeletion.New(store, userMachineService, opts.Config.Mail)
	accountDeletionOutbox := accountDeletion.Worker(parts.SignIn, parts.Subscriptions)
	clientUpdatePolicy := clientupdate.New(store, auditWriter, buildinfo.Version)
	operatorAuthService := &operatorauth.Service{Store: store, BootstrapEmail: opts.Config.OperatorBootstrapEmail, SecretKey: opts.Config.Secrets.EncryptionKey, OwnAccounts: ownAccounts}
	// The panel's address is optional; without one, and at an IP address, it has no passkeys.
	if operatorAuthService.Passkeys, err = passkeys.Admin(opts.Config.HTTP.AdminOrigin); err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("passkeys of the admin panel: %w", err)
	}
	userMachineService.Notice = (&signin.Service{Mail: opts.Config.Mail, ConsoleOrigin: opts.Config.HTTP.BrowserLoginOrigin, OutsideProvider: !ownAccounts}).NoticeTx
	var signIn *signin.Service
	if ownAccounts {
		signIn = &signin.Service{Store: store, Auth: authService, Devices: deviceAuthService, Operators: operatorAuthService, Teams: teamService, Key: opts.Config.Secrets.EncryptionKey, Mail: opts.Config.Mail,
			ConsoleOrigin: opts.Config.HTTP.BrowserLoginOrigin, AdminOrigin: opts.Config.HTTP.AdminOrigin, Accounts: accountDeletion, PublicBaseURL: opts.Config.HTTP.PublicBaseURL, OIDC: &oidclogin.Client{HTTP: signin.ProviderClient(), Key: opts.Config.Secrets.EncryptionKey}}
		if signIn.Passkeys, err = passkeys.Console(opts.Config.HTTP.BrowserLoginOrigin); err != nil {
			_ = store.Close()
			return nil, fmt.Errorf("passkeys of the console: %w", err)
		}
		operatorAuthService.Changed, operatorAuthService.Notice = signIn.OperatorChangedTx, signIn.AdminPanelNoticeTx
		operatorActions.UseOwnAccounts(signIn.OperatorChangedTx)
		teamService.UseLinks()
		apiTokens.UseOwnAccounts()
		parts.Features = append(parts.Features, serverfeature.OwnAccounts, serverfeature.ClientReports)
	}
	if opts.Config.Environment == config.EnvironmentProduction { // what pbh sets
		parts.Features = append(parts.Features, serverfeature.Pbh)
	}
	restart := make(chan struct{})
	var ownKeys *breakglass.OwnKeys
	if opts.Config.ReplaceableKeys() {
		var once sync.Once
		alone := func(err error) error {
			if errors.Is(err, config.ErrStateShared) {
				return breakglass.ErrUpdating
			}
			return err
		}
		ownKeys = &breakglass.OwnKeys{Add: func() error { return alone(opts.Config.AddKeys(time.Now())) }, DropOld: func() error { return alone(opts.Config.DropOldKeys()) },
			Restart: func() { once.Do(func() { close(restart) }) }}
	}
	var panelAppCredential []breakglass.Provider
	if ownAccounts && opts.Config.GitHubTokens() {
		panelAppCredential = []breakglass.Provider{{Name: "GitHub", What: "client secret and private key of the app made in this panel, if there is one", Where: "Settings, GitHub: remove the app, delete it on GitHub, then make a new one"}}
	}
	breakGlass, err := breakglass.New(breakglass.Config{
		OwnKeys: ownKeys,
		Store:   store, SSH: managedSSHService, Mint: mintKeys, Floor: clientUpdatePolicy, TOTP: operatorAuthService,
		EncryptionKey: opts.Config.Secrets.EncryptionKey, SessionKeys: opts.Config.Secrets.SessionKeys,
		PickupThreshold: opts.Config.BreakGlass.PickupThreshold, PickupTimeout: opts.Config.BreakGlass.PickupTimeout,
		OnlineWindow: opts.Config.BreakGlass.OnlineWindow, MintDrain: opts.Config.BreakGlass.MintDrain, Batch: opts.Config.BreakGlass.Batch,
		Credentials: slices.Concat(parts.Credentials, breakglass.ThirdParty(opts.Config), panelAppCredential),
	})
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	// The hosted MCP endpoint is on when a token issuer is configured (config.MCP) and a sign-in provider backs it.
	var mcpVerifier httpapi.MCPTokenVerifier
	var mcpAuthorizer httpapi.MCPAuthorizer
	var mcpAgents httpapi.MCPAgents
	var agentTokens *agenttokens.Service
	if ownAccounts {
		// This server gives out the tokens itself, so it is its own authorization server.
		opts.Config.MCP.AuthorizationServer = config.NormalizeIssuer(opts.Config.HTTP.PublicBaseURL)
		agentTokens = &agenttokens.Service{DB: store, Issuer: opts.Config.MCP.AuthorizationServer, ConsoleOrigin: opts.Config.HTTP.BrowserLoginOrigin, Resource: httpapi.MCPResource(opts.Config)}
		authorizer := &mcpauth.Authorizer{DB: store, Audit: auditWriter, Revoker: agentTokens, MaxAge: opts.Config.MCP.MaxAuthorizationAge}
		mcpVerifier, mcpAuthorizer, mcpAgents = agentTokens, authorizer, authorizer
	} else if strings.TrimSpace(opts.Config.MCP.AuthorizationServer) != "" {
		mcpVerifier = mcpauth.NewVerifier(opts.Config.MCP.AuthorizationServer, httpapi.MCPResource(opts.Config), parts.SignInClient)
		authorizer := &mcpauth.Authorizer{DB: store, Audit: auditWriter, Revoker: parts.SignIn, MaxAge: opts.Config.MCP.MaxAuthorizationAge}
		mcpAuthorizer, mcpAgents = authorizer, authorizer
	}
	installationMachines := &installation.Machines{Store: store, Nodes: selfhostService, Now: time.Now,
		TunnelDomain: opts.Config.Tunnel.BaseDomain, RuntimeDomain: opts.Config.RuntimeBaseDomain, ClientAddressKey: opts.Config.Secrets.ConsoleClientIPKey,
		OwnTracker: opts.Config.Secrets.SentryDSN != "" && opts.Config.Reporting.TrackerHost == "",
		UseStorage: func(ctx context.Context, operator string, keys installed.StorageKeys, given func(context.Context, *db.Tx) error) error {
			return fileStorageSetting.UseMachine(ctx, operator, "https://"+installationNames(opts.Config)[installed.Storage], keys, given)
		}}
	installationCertificates, err := newInstallationCertificates(opts.Config, installationMachines)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	installationProblems := &problems.Service{Store: store, Audit: auditWriter, Mail: opts.Config.Mail,
		Counts: operatorService.StatusCounts, ConsoleOrigin: opts.Config.HTTP.BrowserLoginOrigin, AdminOrigin: opts.Config.HTTP.AdminOrigin, Files: fileStorage, DatabaseDSN: opts.Config.Database.DSN, Version: buildinfo.Version,
		Plans: !opts.Config.Billing.Limits.NoPlans}
	if edgeControlService != nil {
		installationProblems.Managed = edgeControlService.ListStatusMachines
	}
	accountPreferences := accountprefs.New(store)
	// Where the relays are the owner's own, a file transfer is always Unlimited and there is nothing to choose.
	if slices.Contains(parts.Features, serverfeature.OwnAccounts) {
		accountPreferences.UseOwnRelays()
		peerNetworkService.UseOwnRelays()
	}
	errorTracker := operatorreporting.New(operatorreporting.Config{Transport: trackerTransport, BaseURL: opts.Config.Reporting.APIBaseURL, Organization: opts.Config.Reporting.Organization, Projects: opts.Config.Reporting.Projects, Token: opts.Config.Secrets.SentryAPIToken})
	if errorTracker != nil {
		installationProblems.Tracker = errorTracker.Latest
	}
	installationUpdates := &updates.Service{Store: store, Machines: installationMachines, Audit: auditWriter, Answers: selfhostService.VerifyIngress, Version: buildinfo.Version, Now: time.Now}
	maintenanceMode.Also(updates.Channel, installationUpdates.Wake)
	router := httpapi.NewRouter(httpapi.Options{
		SignIn:                   signIn,
		AgentTokens:              agentTokens,
		InstallationHealth:       installationProblems,
		InstallationMachines:     installationMachines,
		InstallationCertificates: installationCertificates,
		InstallationUpdates:      installationUpdates,
		MCPVerifier:              mcpVerifier,
		MCPAuthorizer:            mcpAuthorizer,
		MCPAgents:                mcpAgents,
		BreakGlass:               breakGlass,
		Maintenance:              maintenanceMode,
		ClientUpdatePolicy:       clientUpdatePolicy,
		NodeUpdatePolicies:       nodeFloorAPIs,
		SupportReports:           supportService,
		OperatorInfrastructure:   infrastructureService,
		Middleware:               parts.Middleware,
		OperatorAnalytics:        analyticsSources,
		ProductUsage:             productUses,
		OperatorReporting:        errorTracker,
		Operator:                 operatorService,
		OperatorAuth:             operatorAuthService,
		OperatorHealth:           telemetryHealth,
		OperatorActions:          operatorActions,
		AbuseReports:             abuseReports,
		IPRules:                  accessrules.New(store),
		OperatorAudit:            auditWriter,
		Selfhost:                 &httpapi.SelfhostHandlers{Service: selfhostService, Floors: map[string]httpapi.NodeUpdatePolicy{"pbh": nodeFloors["pbh"], "edge": nodeFloors["edge"], "relay": nodeFloors["relay"]}, PortProbeLimit: ratelimit.New(opts.Config.RateLimits.SelfhostPortProbePerMinute, opts.Config.RateLimits.SelfhostPortProbeBurst, opts.Config.RateLimits.MaxClients)},
		Config:                   opts.Config,
		Logger:                   opts.Logger,
		ReadinessChecker:         checker,
		Auth:                     authService,
		DeviceAuth:               deviceAuthService,
		GitHub:                   githubService,
		EnvironmentVariables:     environmentVariableService,
		Teams:                    teamService,
		Policy:                   teamService,
		TeamInbox:                teamInboxService,
		MeteringRepo:             runtimeRepository,
		RuntimeIdentity:          enrollmentService,
		Machines:                 userMachineService,
		Inbox:                    inboxDispatcher,
		MachineTunnels:           tunnelDispatcher,
		MachineConfig:            tunnelDispatcher,
		Workspaces:               workspace.New(store, opts.Config.LocalAccessBaseDomain),
		BrowserTerminal:          browserTerminalGateway,
		MintKeys:                 mintKeys,
		EdgeControl:              edgeControlHandler,
		EdgeControlAdmin:         edgeControlService,
		StatusNodesToken:         opts.Config.Secrets.StatusNodesToken,
		Enrollment:               enrollmentService,
		ConfigAssignments:        configAssignmentService,
		ConfigCredentials:        configCredentialService,
		ConfigLeases:             configLeaseService,
		ConfigStatuses:           configStatusService,
		ConfigRepositoryAccess:   configRepositoryAccessService,
		ConfigRuntime:            configRuntimeService,
		MachineLatency:           &machinelatency.Service{DB: store.SQL()},
		ConfigConflicts:          configConflictService,
		Favorites:                favorites.NewService(store),
		APITokens:                apiTokens,
		Recipes:                  recipeService,
		AccountDeletion:          accountDeletion,
		AccountPreferences:       accountPreferences,
		Announcements:            announcements.New(store),
		CustomerNotices:          customerNotices,
		Mail:                     mailService,
		SettingsStore:            store,
		ControlDiagnostics:       controlDiagnostics,
		OperationRecovery:        operationRecovery,
		PeerIdentity:             peerIdentityService,
		PeerNetwork:              peerNetworkService,
		MachineServices:          machineServices,
		ResourceUsage:            resourceUsageService,
		FlowLog:                  flowLog,
		Activity:                 activityLog,
		Flows:                    flowlog.NewReader(store, opts.Config.Business),
		Extend:                   parts.Routes,
		PurchaseConsent:          parts.PurchaseConsent,
		PushPublicKey:            phoneWaker.PublicKey(),
		Providers:                parts.Providers,
		Features:                 append(connected(opts.Config), parts.Features...),
		Recordings:               recordingService,
		TeamBuckets:              teamBuckets,
		NativePrivateAccess:      nativePrivateService,
		ManagedSSH:               managedSSHService,
		DiagnosticUploads:        diagnosticUploadService,
		FileStorage:              fileStorageSetting,
		ReleaseFiles:             releaseFileHandler,
		TunnelAPI:                tunnelAPI,
		LazyPolicies:             lazyPolicyService,
		LazyActivation:           lazyActivator,
		TunnelLeases:             tunnelLeaseService,
		Tunnels:                  tunnelService,
		TunnelResources:          tunnelResourceService,
		Domains:                  workspacedomain.New(store, workspaceDomainConfig(opts.Config)),
		RuntimeCarrierAttachment: runtimeAttachmentHandler,
		BrowserAccess:            browserAccessHandlers,
		Inspector:                inspectorHandlers,
		PrivateAccessAuthorize:   privateAccessAuthorizeHandler,
		PrivateAccessGrant:       privateAccessGrantHandler,
		PrivateAccessRoutes:      privateAccessRoutesHandler,
		MachineEvents:            machineEventsHandler,
		MachineEventWaiter:       machineEventHub,
		AccountEventWaiter:       machineEventHub,
		InventoryEventWaiter:     machineEventHub,
		MachineEventSigning:      machineEventSigning,
		TelemetryHTTP:            telemetryHTTP,
		TelemetryMetrics:         telemetryMetrics,
		TelemetryRouteMetrics:    telemetryRouteMetrics,
		TelemetryDiagnostics:     telemetryDiagnostics,
	})
	// Membership is authoritative; provider retries run outside its transaction.
	progress := workers.NewProgress(opts.Config.Reporting.WorkerStallTimeout)
	progress.OnIteration = func(name string, interval time.Duration) { // the F21-55 per-job run count
		opts.Logger.Debug("worker iteration", "worker", name, "interval", interval)
	}
	progress.Gate = maintenanceGate(maintenanceMode, progress)
	serverWorkers := []workers.Worker{
		observedWorker(supportService, "worker_transactional_mail", mailService.Run, progress),
		observedWorker(supportService, "worker_account_deletion", accountDeletionOutbox.Run, progress),
		observedWorker(supportService, "worker_operational_health", operationalHealthWorker(supportService, progress), progress),
		observedWorker(supportService, "worker_breakglass", func(ctx context.Context) error { return breakGlass.Run(ctx, opts.Config.BreakGlass.Interval) }, progress),
		observedWorker(supportService, "worker_machines", userMachineService.Worker(opts.Config.TerminalSessions.WorkerInterval), progress),
		observedWorker(supportService, "worker_config_warnings", configAssignmentService.WarningReconciliationWorker(opts.Config.TerminalSessions.WorkerInterval), progress),
		observedWorker(supportService, "worker_team_config_sync", periodicTunnelWorker(teamConfigSyncInterval, func(ctx context.Context) error {
			return configAssignmentService.ReconcileTeamSyncs(ctx, configRepositoryAccessService, func(ctx context.Context, account, machineID string, request configsync.PlanRequest) (configsync.Plan, string, error) {
				plan, err := tunnelDispatcher.PlanTeamConfigSync(ctx, account, machineID, request)
				var refused *tunneldispatch.Refusal
				if errors.As(err, &refused) {
					return plan, refused.Message, nil
				}
				if errors.Is(err, tunneldispatch.ErrMachineOffline) || errors.Is(err, tunneldispatch.ErrMachineUnreachable) {
					return plan, "", controlplane.ErrAssignmentConflict // it is asked again when it is back
				}
				return plan, "", err
			}, func(machineID string, err error) {
				opts.Logger.Warn("team config sync was not started or stopped", "machine_id", machineID, "error", err)
			})
		}), progress),
		observedWorker(supportService, "worker_config_revocation", configRepositoryAccessService.RevocationWorker(opts.Config.TerminalSessions.WorkerInterval, 25), progress),
		observedWorker(supportService, "worker_tunnel_leases", tunnelLeaseReconciliationWorker(tunnelLeaseService, opts.Config.TerminalSessions.WorkerInterval, telemetryProducer), progress),
		observedWorker(supportService, "worker_tunnel_expiry", tunnelExpiryReconciliationWorker(tunnelService, opts.Config.TerminalSessions.WorkerInterval), progress),
	}
	workspaceDomainWorker := (*workspacedomain.Worker)(nil)
	if certificateRuntime != nil {
		workspaceDomainWorker = certificateRuntime.WorkspaceDomains
	}
	if workspaceDomainWorker == nil { // managed certificates off: domains are checked, no certificate is issued
		if workspaceDomainWorker, err = workspacedomain.NewWorker(store, workspaceDomainConfig(opts.Config), workspacedomain.WorkerConfig{}); err != nil {
			return nil, fmt.Errorf("configure workspace domains: %w", err)
		}
	}
	serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_workspace_domains", periodicTunnelWorker(opts.Config.TerminalSessions.WorkerInterval, func(ctx context.Context) error { return workspaceDomainWorker.CheckDNS(ctx, 50) }), progress),
		observedWorker(supportService, "worker_domain_certificates", periodicTunnelWorker(opts.Config.TerminalSessions.WorkerInterval, func(ctx context.Context) error {
			return workspaceDomainWorker.IssueCertificates(ctx, 50)
		}), progress))
	if analyticsCapture != nil {
		serverWorkers = append(serverWorkers, progress.Gate("analytics_capture", analyticsCapture.Run),
			progress.Gate("analytics_tail", func(ctx context.Context) error { return posthogcapture.Tail(ctx, analyticsCapture, store.Pool()) }))
	}
	countUses := periodicTunnelWorker(productusage.Every, func(ctx context.Context) error {
		return productUses.Count(ctx, opts.Config.Retention.ProductUsage, analyticsSources.CountsOwn)
	})
	serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_installation_updates", func(ctx context.Context) error {
		return listenerWorker(24*time.Second, installationUpdates.Worker())(ctx)
	}, progress))
	// Owners (and operators, for global nodes) hear in the bell when a self-hosted node is outdated or below its floor.
	serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_node_update_notices", periodicTunnelWorker(10*time.Minute, func(ctx context.Context) error {
		return selfhostService.NotifyNodeUpdates(ctx, func(ctx context.Context, component, version string) (string, string) {
			release, ok := nodeFloors[component]
			if !ok {
				return "", ""
			}
			return controlplane.NodeUpdateState(ctx, release, component, version, time.Now())
		})
	}), progress))
	serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_github_token_notices", periodicTunnelWorker(time.Hour, githubService.NotifyTokenExpiry), progress))
	if signIn != nil {
		serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_people_waiting", periodicTunnelWorker(time.Hour, signIn.DeclineOld), progress))
	}
	// The Releases page's rollout chart: today's version counts, rewritten every 10 minutes (fleet_version_daily).
	serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_fleet_snapshot", periodicTunnelWorker(10*time.Minute, operatorService.SnapshotFleet), progress))
	serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_installation_health", periodicTunnelWorker(time.Minute, installationProblems.Check), progress))
	serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_recipe_machines", periodicTunnelWorker(time.Minute, recipeService.CollectMachines), progress))
	// The table policies find their rows by scanning past the ones still kept, so an idle pass costs the most on the largest
	// tables; every window is an hour or longer. A pass that spent its budget has a backlog and runs again next minute.
	const tableRetentionEvery = 10 * time.Minute
	var nextTableRetention time.Time
	serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_team_retention", periodicTunnelWorker(time.Minute, func(ctx context.Context) error {
		pruneContext, cancel := context.WithTimeout(ctx, opts.Config.Retention.Budget+opts.Config.HTTP.RequestTimeout)
		defer cancel()
		// Audit events past their plan's window, batch after batch until caught up (one batch a minute could not
		// keep up with the write rate); then every other table bounded by config.Retention.
		var err error
		start := time.Now()
		// Each log gets half the budget, so a standing backlog in one never starves the other.
		activityDeadline, deadline := start.Add(opts.Config.Retention.Budget/2), start.Add(opts.Config.Retention.Budget)
		for time.Now().Before(activityDeadline) {
			deleted, pruneErr := activityLog.Prune(pruneContext)
			if pruneErr != nil || deleted < activity.PruneBatch {
				err = pruneErr
				break
			}
		}
		// Then the ones past audit.PackAfter move into compressed chunks, a workspace a call.
		for err == nil && time.Now().Before(activityDeadline) {
			var packed int64
			if packed, err = activityLog.Pack(pruneContext); packed == 0 {
				break
			}
		}
		// Network flows past their plan's window, the same way.
		var flowErr error
		for time.Now().Before(deadline) {
			deleted, pruneErr := flowLog.Prune(pruneContext)
			if pruneErr != nil || deleted < flowlog.PruneBatch {
				flowErr = pruneErr
				break
			}
		}
		var retentionErr error
		if passStart := time.Now(); !passStart.Before(nextTableRetention) {
			_, retentionErr = retention.Run(pruneContext, store, opts.Config.Retention)
			if retentionErr == nil && time.Since(passStart) < opts.Config.Retention.Budget {
				nextTableRetention = passStart.Add(tableRetentionEvery)
			}
		}
		// Secrets held for API token create retries never outlive their window (F21-12).
		err = errors.Join(err, flowErr, retentionErr, recordingService.PruneArchive(pruneContext), teamBuckets.ClearRemoved(pruneContext), apiTokens.PruneCreateRequests(pruneContext), teamInboxService.PruneStored(pruneContext), enrollmentService.PruneProofNonces(pruneContext), privateaccess.PurgeIdempotency(pruneContext, store))
		workers.IterationFailure(ctx, "team_retention_cleanup", "team_retention_failed", err)
		outcome := "success"
		if err != nil {
			outcome = "failed"
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			outcome = "canceled"
		}
		supportService.Operation(ctx, "worker_team_retention", outcome, "", -1)
		return ctx.Err()
	}), progress))
	// Endpoint sets held back by the once-a-minute publication bound are published when it passes (N5).
	serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_peer_endpoints", periodicTunnelWorker(opts.Config.TerminalSessions.WorkerInterval, func(ctx context.Context) error {
		publishContext, cancel := context.WithTimeout(ctx, opts.Config.HTTP.RequestTimeout)
		defer cancel()
		_, err := peerNetworkService.PublishDueEndpoints(publishContext)
		workers.IterationFailure(ctx, "peer_endpoint_publication", "peer_endpoints_failed", err)
		return ctx.Err()
	}), progress))
	serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_team_entitlements", periodicTunnelWorker(opts.Config.TerminalSessions.WorkerInterval, func(ctx context.Context) error {
		expiryContext, cancel := context.WithTimeout(ctx, opts.Config.HTTP.RequestTimeout)
		defer cancel()
		_, err := store.SQL().ExecContext(expiryContext, `SELECT paperboat.expire_team_paid_entitlements()`)
		workers.IterationFailure(ctx, "team_entitlement_expiry", "team_entitlements_failed", err)
		outcome := "success"
		if err != nil {
			outcome = "failed"
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			outcome = "canceled"
		}
		supportService.Operation(ctx, "worker_team_entitlements", outcome, "", -1)
		return ctx.Err()
	}), progress))
	if len(fileStorageSetting.Origins) > 0 {
		refused := false
		serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_file_storage", periodicTunnelWorker(time.Minute, func(ctx context.Context) error {
			corsContext, cancel := context.WithTimeout(ctx, opts.Config.HTTP.RequestTimeout)
			defer cancel()
			err := fileStorageSetting.AllowBrowsers(corsContext)
			if err != nil && !refused && ctx.Err() == nil { // once: a key that may not change the rules stays that way
				opts.Logger.Warn(filestorage.BrowsersRefused, "error", err)
			}
			refused = err != nil
			return ctx.Err()
		}), progress))
	}
	var everyServer []workers.Worker
	for _, w := range parts.Workers {
		if w.EveryServer {
			everyServer = append(everyServer, observedWorker(supportService, w.Name, w.worker(supportService), progress))
		} else {
			serverWorkers = append(serverWorkers, observedWorker(supportService, w.Name, w.worker(supportService), progress))
		}
	}
	if teamInboxReceiptWorker != nil {
		serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_team_inbox", teamInboxReceiptWorker.Run, progress))
	}
	// Self-host ingress probes reach out from the server: one leader probes, not every instance (F21-55).
	serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_selfhost_ingress", periodicTunnelWorker(15*time.Second, func(ctx context.Context) error {
		probe, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		_ = selfhostService.ReconcileIngress(probe) // failures are reported inside, per installation
		recheck, cancelRecheck := context.WithTimeout(ctx, 15*time.Second)
		defer cancelRecheck()
		if err := selfhostService.RecheckIngress(recheck); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "selfhost_ingress_recheck_failed", "error", err)
		}
		return nil
	}), progress))
	// Managed edges are verified the same way, so a new or re-addressed node serves without an operator's click.
	serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_managed_ingress", periodicTunnelWorker(15*time.Second, func(ctx context.Context) error {
		probe, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		_ = infrastructureService.ReconcileIngress(probe) // failures are logged inside, per node, and back off
		if err := infrastructureService.ReconcileIngressIPv6(probe); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "managed_ingress_ipv6_check_failed", "error", err)
		}
		return nil
	}), progress))
	if edgeControlService != nil {
		serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_stale_nodes", edgeControlService.StaleNodeWorker(opts.Config.TerminalSessions.WorkerInterval, controlplane.ControlTunnelNodeStaleAfter()), progress))
	}
	// Every process listens for its own key withdrawals and event waits, leader or not: a retired
	// server keeps serving held connections after it hands over leadership (F21-04), and the new
	// one serves waits before it wins it.
	processListeners := workers.NewSupervisor(append(everyServer,
		observedWorker(supportService, "worker_mint_withdrawals", listenerWorker(24*time.Second, func(ctx context.Context) error {
			return mintWithdrawals.ListenFor(ctx, 24*time.Second)
		}), progress),
		observedWorker(supportService, "worker_machine_events", listenerWorker(24*time.Second, func(ctx context.Context) error {
			return machineEventHub.ListenFor(ctx, 24*time.Second)
		}), progress),
		observedWorker(supportService, "worker_maintenance", listenerWorker(24*time.Second, func(ctx context.Context) error {
			return maintenanceMode.ListenFor(ctx, 24*time.Second)
		}), progress),
		// Every replica keeps its own in-memory peer policy documents in sync from the same notifications.
		observedWorker(supportService, "worker_peer_policy", listenerWorker(24*time.Second, func(ctx context.Context) error {
			return peerNetworkService.ListenPolicy(ctx, store.Direct(), 24*time.Second)
		}), progress),
		// Every process claims the machines whose waits it holds and lets go of those that went quiet.
		observedWorker(supportService, "worker_presence", periodicTunnelWorker(metering.PresenceFlushEvery, runtimeRepository.FlushPresence), progress),
		// Every process writes the uses it noted itself. The Analytics page's own numbers are counted only while the page shows them:
		// nothing is counted twice with a PostHog connected.
		observedWorker(supportService, "worker_product_usage", func(ctx context.Context) error {
			return errors.Join(countUses(ctx), productUses.FlushLast(ctx, analyticsSources.CountsOwn))
		}, progress),
		// Each server process records its own CPU and memory for the operator capacity page.
		observedWorker(supportService, "worker_node_capacity", periodicTunnelWorker(30*time.Second, serverCapacityRecorder(store, opts.Config.Reporting.Instance)), progress),
		// Managed relays above the load-out percent leave the relay candidate list; whatever the wildcard DNS flag says.
		observedWorker(supportService, "worker_node_load", periodicTunnelWorker(10*time.Second, newRelayLoad(store, opts.Config).Sync), progress))...)
	sweeps := 0
	serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_edge_sets", periodicTunnelWorker(edgeset.SweepEvery, func(ctx context.Context) error {
		reconcileContext, cancel := context.WithTimeout(ctx, opts.Config.HTTP.RequestTimeout)
		defer cancel()
		sweeps++
		_, err := edgeset.Sweep(reconcileContext, store, time.Now().UTC(), (sweeps-1)%edgeset.FullSweepEvery == 0)
		workers.IterationFailure(ctx, "edge_set_reconcile", "edge_set_reconcile_failed", err)
		outcome := "success"
		if err != nil {
			outcome = "failed"
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			outcome = "canceled"
		}
		supportService.Operation(ctx, "worker_edge_sets", outcome, "", -1)
		return ctx.Err()
	}), progress))
	if opts.Config.UsesDNS() {
		dnsWorker, dnsErr := newEdgeDNSWorker(store, opts.Config, maintenanceMode.Settling)
		if dnsErr != nil {
			_ = store.Close()
			return nil, dnsErr
		}
		serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_edge_dns", dnsWorker, progress))
	}
	if installationCertificates != nil {
		serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_installation_certificates", periodicTunnelWorker(10*time.Second, func(ctx context.Context) error {
			workers.IterationFailure(ctx, "installation_certificates", "installation_certificate_failed", installationCertificates.Sync(ctx))
			return ctx.Err()
		}), progress))
	}
	serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_diagnostic_uploads", diagnosticUploadService.Worker(time.Minute), progress))
	if opts.CertificateWorker != nil {
		serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_certificates", opts.CertificateWorker.Worker(opts.Config.TerminalSessions.WorkerInterval, 100), progress))
	}
	if certificateRuntime != nil && certificateRuntime.PlatformWorker != nil {
		serverWorkers = append(serverWorkers, observedWorker(supportService, "worker_platform_certificates", certificateRuntime.PlatformWorker.Worker(opts.Config.TerminalSessions.WorkerInterval, 3), progress))
	}
	application := &App{
		restart:              restart,
		draining:             draining,
		maintenance:          maintenanceMode,
		updatePolicy:         clientUpdatePolicy,
		warmed:               warmed,
		warm:                 warmUp(store, edgeControlService, peerNetworkService, opts.Logger),
		machineEvents:        machineEventHub,
		supportReports:       supportService,
		cfg:                  opts.Config,
		logger:               opts.Logger,
		db:                   store,
		flowLog:              flowLog,
		server:               newHTTPServer(opts.Config.HTTP, router),
		worker:               workers.NewLeaderSupervisor(workerLeader(store, telemetryMetrics, opts.Logger), serverWorkers...),
		listeners:            processListeners,
		certificateRuntime:   certificateRuntime,
		serve:                parts.Serve,
		telemetryMetrics:     telemetryMetrics,
		telemetryHealth:      telemetryHealth,
		telemetryHTTP:        telemetryHTTP,
		telemetryDiagnostics: telemetryDiagnostics,
		telemetryProducer:    telemetryProducer,
	}
	reporterTransferred = true
	runtimeTransferred = true
	return application, nil
}

// newHTTPServer builds the public server. ReadTimeout bounds reading each request, headers and body, by
// the request timeout. WriteTimeout stays unset: streaming routes hold their responses open by design
// and do not extend a write deadline, so a server-wide one would cut them. Ordinary routes are bounded
// by the request timeout in the router instead.
func newHTTPServer(cfg config.HTTPConfig, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              cfg.Address,
		Handler:           handler,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.RequestTimeout,
		IdleTimeout:       cfg.IdleTimeout,
		MaxHeaderBytes:    cfg.MaxHeaderBytes,
	}
}

// consoleBillingURL is the console's Billing page, or empty when no console origin is configured.
func consoleBillingURL(origin string) string {
	if origin == "" {
		return ""
	}
	return strings.TrimRight(origin, "/") + "/billing"
}
