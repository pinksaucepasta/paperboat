package tunnelv1

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"github.com/pinksaucepasta/paperboat/shared/paging"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"

	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/naming"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelendpoint"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	wire "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
)

var tunnelNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

type Service struct {
	repository         TunnelRepository
	endpoint           EndpointBuilder
	cursors            *tunnelCursorCodec
	now                func() time.Time
	newID              func(prefix string) (string, error)
	newEndpointID      func() (string, error)
	publicTCPPortMin   int32
	publicTCPPortMax   int32
	bandwidthThrottled func(ctx context.Context, accountID string, at time.Time) bool
	reserved           map[string]struct{}
	addressPolicy      AddressPolicy
}

// API is the narrow lifecycle surface consumed by the HTTP router. Route,
// domain, connector, events, and logs remain separate follow-up boundaries.
type API interface {
	CreateTunnel(context.Context, tunnelapi.RequestContext, CreateTunnelRequest) (MutationResult, error)
	MakeLasting(ctx context.Context, request tunnelapi.RequestContext, tunnelID, name string, input MutationInput) (MutationResult, error)
	ListTunnels(context.Context, tunnelapi.RequestContext, string, int) (TunnelPage, error)
	CountRunningTunnels(context.Context, tunnelapi.RequestContext) (*TunnelCounts, error)
	GetTunnel(context.Context, tunnelapi.RequestContext, string) (TunnelView, error)
	PatchTunnel(context.Context, tunnelapi.RequestContext, string, PatchTunnelRequest) (MutationResult, error)
	CheckSubdomain(ctx context.Context, request tunnelapi.RequestContext, tunnelID, label, protocol string) (SubdomainCheck, error)
	PauseTunnel(context.Context, tunnelapi.RequestContext, string, MutationInput) (MutationResult, error)
	ResumeTunnel(context.Context, tunnelapi.RequestContext, string, MutationInput) (MutationResult, error)
	DeleteTunnel(context.Context, tunnelapi.RequestContext, string, MutationInput) (MutationResult, error)
	Status(context.Context, tunnelapi.RequestContext, string) (HealthView, error)
}

func NewService(repository TunnelRepository, config Config) (*Service, error) {
	if repository == nil {
		return nil, errors.New("tunnel repository is required")
	}
	if config.EndpointBuilder == nil {
		return nil, errors.New("tunnel endpoint builder is required")
	}
	cursors, err := newTunnelCursorCodec(config.CursorKey)
	if err != nil {
		return nil, err
	}
	now := config.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	idGenerator := config.NewID
	if idGenerator == nil {
		idGenerator = randomID
	}
	endpointIDGenerator := config.NewEndpointID
	if endpointIDGenerator == nil {
		endpointIDGenerator = randomEndpointID
	}
	if config.PublicTCPPortMin == 0 && config.PublicTCPPortMax == 0 {
		config.PublicTCPPortMin, config.PublicTCPPortMax = edgeports.PublicTCPMin, edgeports.PublicTCPMax
	}
	if config.PublicTCPPortMin < 1024 || config.PublicTCPPortMax > 65535 || config.PublicTCPPortMin > config.PublicTCPPortMax {
		return nil, errors.New("public TCP port range is invalid")
	}
	reserved, err := reservedSet(config.ReservedSubdomains)
	if err != nil {
		return nil, err
	}
	return &Service{addressPolicy: config.AddressPolicy, reserved: reserved, repository: repository, endpoint: config.EndpointBuilder, cursors: cursors, now: now, newID: idGenerator, newEndpointID: endpointIDGenerator, publicTCPPortMin: config.PublicTCPPortMin, publicTCPPortMax: config.PublicTCPPortMax, bandwidthThrottled: config.BandwidthThrottled}, nil
}

// NewEndpointBuilder creates a deployment-specific stable hostname builder.
// The base URL must be HTTPS and must not include credentials, a port, path,
// query, or fragment. The readable hostname is random and independent of both
// the endpoint UUID and the user-controlled tunnel name.
func NewEndpointBuilder(baseURL string) (EndpointBuilder, error) {
	return newEndpointBuilder(baseURL, rand.Reader)
}

func newEndpointBuilder(baseURL string, random io.Reader) (EndpointBuilder, error) {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.Port() != "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return nil, errors.New("tunnel endpoint base URL must be an HTTPS origin without credentials, port, or path")
	}
	baseHost := strings.ToLower(parsed.Hostname())
	if err := validateDNSName(baseHost); err != nil {
		return nil, fmt.Errorf("invalid tunnel endpoint base host: %w", err)
	}
	return func(_ string, stableEndpointID string) (string, error) {
		if err := validateEndpointID(stableEndpointID); err != nil {
			return "", fmt.Errorf("tunnel endpoint identity is invalid: %w", err)
		}
		label, err := naming.PublicSlug(random)
		if err != nil {
			return "", err
		}
		return "https://" + label + "." + baseHost, nil
	}, nil
}

// ValidateCreateRequest checks a create request's own fields before a machine is asked to make it.
func ValidateCreateRequest(input CreateTunnelRequest) error {
	if err := input.atService(); err != nil {
		return err
	}
	if _, err := validateTunnelName(input.Name); err != nil {
		return err
	}
	if input.AccessMode != "" {
		if _, err := normalizeAccessMode(input.AccessMode); err != nil {
			return err
		}
	}
	origin, err := normalizeOriginRequest(input.Origin)
	if err != nil {
		return err
	}
	if input.UDPOrigin != nil {
		if _, err := normalizeOriginRequest(*input.UDPOrigin); err != nil {
			return err
		}
		if err := checkTargetHere("udp", "udp", input.UDPOrigin.Address); err != nil {
			return err
		}
	}
	accessMode := strings.ToLower(strings.TrimSpace(input.AccessMode))
	if accessMode != "" || origin.Scheme != "tcp" { // the default access is known only when the machine creates it
		if err := checkTargetHere(createProtocol(accessMode, origin.Scheme), origin.Scheme, origin.Address); err != nil {
			return err
		}
	}
	return checkAddressChoice(input, origin.Scheme)
}

func (s *Service) CreateTunnel(ctx context.Context, request tunnelapi.RequestContext, input CreateTunnelRequest) (MutationResult, error) {
	if err := s.authorize(request, true, "write"); err != nil {
		return MutationResult{}, err
	}
	now := s.now().UTC()
	if err := s.repository.VerifyHost(ctx, request.Actor.Authority(), request.Actor.HostID); err != nil {
		return MutationResult{}, err
	}
	name, err := validateTunnelName(input.Name)
	if err != nil {
		return MutationResult{}, err
	}
	if err := input.atService(); err != nil {
		return MutationResult{}, err
	}
	if strings.TrimSpace(input.AccessMode) == "" {
		if input.AccessMode, err = s.defaultAccessMode(ctx, request.Actor.Authority(), input.Origin.Scheme); err != nil {
			return MutationResult{}, err
		}
	}
	accessMode, err := normalizeAccessMode(input.AccessMode)
	if err != nil {
		return MutationResult{}, err
	}
	origin, err := normalizeOriginRequest(input.Origin)
	if err != nil {
		return MutationResult{}, err
	}
	input.Origin = origin
	if err := checkAddressChoice(input, origin.Scheme); err != nil {
		return MutationResult{}, err
	}
	if accessMode != AccessPublic && input.Region != "" {
		return MutationResult{}, regionChoiceError{"A region can be chosen for public TCP and UDP tunnels only."}
	}
	if input.UDPOrigin != nil {
		if origin, err = normalizeOriginRequest(*input.UDPOrigin); err != nil {
			return MutationResult{}, err
		}
		input.UDPOrigin = &origin
	}
	if input.Subdomain != "" {
		if err := validateSubdomain(input.Subdomain, s.reserved); err != nil {
			return MutationResult{}, err
		}
	}
	if input.ExpiresAt != nil && !input.ExpiresAt.After(now) {
		return MutationResult{}, fmt.Errorf("%w: expires_at must be in the future", ErrInvalidInput)
	}
	if err := validateMutationInput(input.MutationInput, false); err != nil {
		return MutationResult{}, err
	}
	tunnelID, err := s.newID("tunnel")
	if err != nil {
		return MutationResult{}, fmt.Errorf("allocate tunnel identity: %w", err)
	}
	endpointID, err := s.newEndpointID()
	if err != nil {
		return MutationResult{}, fmt.Errorf("allocate tunnel endpoint identity: %w", err)
	}
	if err := validateEndpointID(endpointID); err != nil {
		return MutationResult{}, fmt.Errorf("allocate tunnel endpoint identity: %w", err)
	}
	endpoint, err := s.endpoint(name, endpointID)
	if err != nil {
		return MutationResult{}, fmt.Errorf("allocate stable tunnel endpoint: %w", err)
	}
	if input.Subdomain != "" {
		endpoint = "https://" + addressHost(endpoint, input.Subdomain)
	}
	if err := validateStableEndpointForID(endpoint, endpointID); err != nil {
		return MutationResult{}, err
	}
	operationID, err := s.newID("operation")
	if err != nil {
		return MutationResult{}, fmt.Errorf("allocate tunnel operation identity: %w", err)
	}
	auditID, err := s.newID("event")
	if err != nil {
		return MutationResult{}, fmt.Errorf("allocate tunnel audit identity: %w", err)
	}
	request, err = normalizeRequestContext(request, s.newID)
	if err != nil {
		return MutationResult{}, err
	}
	var expiresAt sql.NullTime
	if input.ExpiresAt != nil {
		expiresAt = sql.NullTime{Time: input.ExpiresAt.UTC(), Valid: true}
	}
	for attempt := 0; attempt < 8; attempt++ {
		if attempt > 0 {
			endpoint, err = s.endpoint(name, endpointID)
			if err != nil {
				return MutationResult{}, fmt.Errorf("allocate stable tunnel endpoint: %w", err)
			}
			if err = validateStableEndpointForID(endpoint, endpointID); err != nil {
				return MutationResult{}, err
			}
		}
		result, err := s.repository.Create(ctx, CreateRecord{
			OperationID: operationID, TunnelID: tunnelID, StableEndpointID: endpointID, StableEndpoint: endpoint,
			AccountID: request.Actor.AccountID, Name: name, AccessMode: accessMode, Origin: input.Origin, UDPOrigin: input.UDPOrigin, Service: input.Service, Region: input.Region, ChosenAddress: input.Subdomain != "",
			ExpiresAt: expiresAt, IdempotencyKey: input.IdempotencyKey, RequestHash: input.RequestHash,
			ActorID: request.Actor.ActorID, AuditActorID: request.Actor.ActorID, ActorType: auditActorType(request.Actor), HostID: request.Actor.HostID, OnTeamHost: request.Actor.HostTeamID != "",
			RequestID: request.RequestID, CorrelationID: request.CorrelationID, SourceMachineID: request.Actor.MachineID,
			AuditEventID: auditID, PublicTCPPortMin: s.publicTCPPortMin, PublicTCPPortMax: s.publicTCPPortMax, NewID: s.newID,
		})
		if errors.Is(err, ErrEndpointConflict) {
			if input.Subdomain != "" {
				return MutationResult{}, ErrSubdomainTaken
			}
			continue
		}
		if err != nil {
			return MutationResult{}, err
		}
		return s.describedMutation(ctx, result, request.RequestID), nil
	}
	return MutationResult{}, ErrEndpointConflict
}

// describedMutation is the mutation's view with who can open the tunnel now. Best effort: the change is done, and a failed
// read only leaves the fields out.
func (s *Service) describedMutation(ctx context.Context, result MutationRecord, requestID string) MutationResult {
	view := s.mutationView(result, requestID)
	if views, err := tunnelViews(ctx, s.repository, "", []dbsqlc.Tunnel{result.Tunnel}); err == nil {
		view.Tunnel.EffectiveAccess, view.Tunnel.UpgradeURL, view.Tunnel.Region = views[0].EffectiveAccess, views[0].UpgradeURL, views[0].Region
		view.Tunnel.AllowedViewers, view.Tunnel.OpenToAccessRules = views[0].AllowedViewers, views[0].OpenToAccessRules
	}
	return view
}

// defaultAccessMode is who can open a tunnel whose creator did not choose: the workspace policy's default_access.
// TCP serves no team, so there a team default is private.
func (s *Service) defaultAccessMode(ctx context.Context, account, scheme string) (string, error) {
	if strings.EqualFold(strings.TrimSpace(scheme), "udp") {
		return AccessPublic, nil // the only kind of UDP tunnel there is
	}
	reader, ok := s.repository.(interface {
		DefaultTunnelAccess(context.Context, string) (string, error)
	})
	if !ok { // unit fakes without a workspace policy
		return AccessPublic, nil
	}
	mode, err := reader.DefaultTunnelAccess(ctx, account)
	if err == nil && mode == AccessTeam && strings.EqualFold(strings.TrimSpace(scheme), "tcp") {
		mode = AccessPrivate
	}
	return mode, err
}

func (s *Service) ListTunnels(ctx context.Context, request tunnelapi.RequestContext, rawCursor string, limit int) (TunnelPage, error) {
	ctx = inWorkspace(ctx)
	if err := s.authorize(request, false, "read"); err != nil {
		return TunnelPage{}, err
	}
	if limit < 1 || limit > paging.MaximumLimit {
		return TunnelPage{}, fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidInput, paging.MaximumLimit)
	}
	var after *ListPosition
	if strings.TrimSpace(rawCursor) != "" {
		position, err := s.cursors.Decode(rawCursor, workspaceCursorPrincipal(ctx, request.Actor.AccountID))
		if err != nil {
			return TunnelPage{}, err
		}
		after = &position
	}
	rows, err := s.repository.List(ctx, request.Actor.AccountID, after, limit)
	if err != nil {
		return TunnelPage{}, err
	}
	page := TunnelPage{Total: rows.Total, Counts: rows.Counts}
	if page.Items, err = tunnelViews(ctx, s.repository, "", rows.Rows); err != nil {
		return TunnelPage{}, err
	}
	if rows.More && len(rows.Rows) > 0 {
		last := rows.Rows[len(rows.Rows)-1]
		position := ListPosition{CreatedAt: last.CreatedAt, ID: last.ID,
			Paused: last.DesiredState == DesiredPaused && workspace.InventoryFiltersFromContext(ctx).State == StateCurrent}
		if page.NextCursor, err = s.cursors.Encode(workspaceCursorPrincipal(ctx, request.Actor.AccountID), position); err != nil {
			return TunnelPage{}, err
		}
	}
	return page, nil
}

// CountRunningTunnels counts the live and the paused tunnels, whatever state the filters ask for.
func (s *Service) CountRunningTunnels(ctx context.Context, request tunnelapi.RequestContext) (*TunnelCounts, error) {
	if err := s.authorize(request, false, "read"); err != nil {
		return nil, err
	}
	return s.repository.CountRunning(inWorkspace(ctx), request.Actor.AccountID)
}

// inWorkspace is the request's workspace, the personal one when it names none.
func inWorkspace(ctx context.Context) context.Context {
	if _, selected := workspace.FromContext(ctx); !selected {
		return workspace.WithContext(ctx, workspace.Scope{ID: "personal"})
	}
	return ctx
}

func (s *Service) GetTunnel(ctx context.Context, request tunnelapi.RequestContext, tunnelID string) (TunnelView, error) {
	if err := s.authorize(request, false, "read"); err != nil {
		return TunnelView{}, err
	}
	viewer := request.Actor.AccountID
	ctx, request, _, scopeErr := scopeTunnelManagement(endingTunnel(ctx), s.repository, request, tunnelID)
	if scopeErr != nil {
		return TunnelView{}, scopeErr
	}
	tunnel, err := s.repository.Get(ctx, request.Actor.AccountID, tunnelID)
	if err != nil {
		return TunnelView{}, err
	}
	views, err := tunnelViews(ctx, s.repository, viewer, []dbsqlc.Tunnel{tunnel})
	if err != nil {
		return TunnelView{}, err
	}
	if views[0].AccessChoices, err = s.repository.AccessChoices(ctx, viewer, tunnelID); err != nil {
		return TunnelView{}, err
	}
	if !tunnel.OwnerTeamID.Valid { // "My team" is a choice for a team's tunnel
		views[0].AccessChoices = slices.DeleteFunc(views[0].AccessChoices, func(choice string) bool { return choice == AccessTeam })
	}
	return views[0], nil
}

// viewFactsReader is the part of Repository a view needs beyond its row.
type viewFactsReader interface {
	ViewFacts(ctx context.Context, accountIDs, tunnelIDs []string) (ViewFacts, error)
}

// tunnelViews describes the rows. It sets Target and RouteCount, AddressChange (tunnels that are moving to a new address or
// whose last move failed) and EffectiveAccess with UpgradeURL: a public tunnel with an HTTP route on the Free plan is signin_required_free
// (paperboat.workspace_navigation_gated, the edge snapshot's own test).
// A page can hold tunnels of several owners (a team's, one shared with the viewer).
//
// Region is set on tunnels with public TCP or UDP ports.
//
// Lease and Domains are set on temporary tunnels.
//
// AttachedTeamIDs is set only on a tunnel the viewer made; "" sets it on none.
func tunnelViews(ctx context.Context, repository viewFactsReader, viewer string, rows []dbsqlc.Tunnel) ([]TunnelView, error) {
	views := make([]TunnelView, 0, len(rows))
	for _, row := range rows {
		views = append(views, tunnelView(row))
	}
	owners, ids := make([]string, len(rows)), make([]string, len(rows))
	for i, row := range rows {
		owners[i], ids[i] = row.AccountID, row.ID
	}
	facts, err := repository.ViewFacts(ctx, owners, ids)
	if err != nil {
		return nil, err
	}
	for i := range views {
		views[i].EffectiveAccess, views[i].UpgradeURL = views[i].AccessMode, ""
		if facts.NavigationGated[views[i].ID] {
			views[i].EffectiveAccess, views[i].UpgradeURL = tunnelshared.EffectiveAccessSignInFree, planlimits.BillingURL()
		}
		if views[i].PausedByPlan {
			views[i].UpgradeURL = planlimits.BillingURL()
		}
		if change, ok := facts.AddressChanges[views[i].ID]; ok {
			views[i].AddressChange = &change
		}
		if region, ok := facts.EntryRegions[views[i].ID]; ok {
			views[i].Region = &region.Region
		}
		if count, ok := facts.AllowedViewers[views[i].ID]; ok {
			views[i].AllowedViewers = &count
		}
		views[i].OpenToAccessRules = facts.AccessRules[views[i].ID]
		if found, ok := facts.Targets[views[i].ID]; ok {
			views[i].Target, views[i].RouteCount, views[i].Protocols = &found.Target, found.Routes, found.Protocols
		}
		maker := rows[i].AccountID
		if rows[i].OwnerTeamID.Valid { // on a machine the team owns, the account is only the one that added the machine
			maker = rows[i].CreatedByActorID
		}
		if maker == viewer {
			views[i].AttachedTeamIDs = facts.AttachedTeams[views[i].ID]
		}
		if lease, ok := facts.Leases[views[i].ID]; ok {
			lease.describe(&views[i], facts.LeaseDomains[views[i].ID])
		}
	}
	return views, nil
}

func (s *Service) PatchTunnel(ctx context.Context, request tunnelapi.RequestContext, tunnelID string, input PatchTunnelRequest) (MutationResult, error) {
	if err := s.authorize(request, false, "write"); err != nil {
		return MutationResult{}, err
	}
	ctx, request, shared, scopeErr := scopeTunnelManagement(ctx, s.repository, request, tunnelID)
	if scopeErr != nil {
		return MutationResult{}, scopeErr
	}
	if shared && input.Subdomain != nil {
		return MutationResult{}, tunnelapi.ErrForbidden // a machine grant manages a tunnel; its owner picks the address
	}
	now := s.now().UTC()
	if err := validateMutationInput(input.MutationInput, true); err != nil {
		return MutationResult{}, err
	}
	if input.Name != nil {
		name, err := validateTunnelName(*input.Name)
		if err != nil {
			return MutationResult{}, err
		}
		input.Name = &name
	}
	if input.Subdomain != nil {
		if err := validateSubdomain(*input.Subdomain, s.reserved); err != nil {
			return MutationResult{}, err
		}
	}
	if input.AccessMode != nil {
		if strings.TrimSpace(*input.AccessMode) == "" {
			return MutationResult{}, fmt.Errorf("%w: access_mode cannot be empty", ErrInvalidInput)
		}
		mode, err := normalizeAccessMode(*input.AccessMode)
		if err != nil {
			return MutationResult{}, err
		}
		input.AccessMode = &mode
	}
	if input.ExpiresAt != nil && !input.ExpiresAt.After(now) {
		return MutationResult{}, fmt.Errorf("%w: expires_at must be in the future", ErrInvalidInput)
	}
	if input.Name == nil && input.AccessMode == nil && input.Subdomain == nil && !input.ExpirySet {
		return MutationResult{}, fmt.Errorf("%w: patch must contain a mutable field", ErrInvalidInput)
	}
	request, normalizeErr := normalizeRequestContext(request, s.newID)
	if normalizeErr != nil {
		return MutationResult{}, normalizeErr
	}
	var err error
	operationID, err := s.newID("operation")
	if err != nil {
		return MutationResult{}, err
	}
	auditID, err := s.newID("event")
	if err != nil {
		return MutationResult{}, err
	}
	result, err := s.repository.Patch(ctx, PatchRecord{
		OperationID: operationID, AuditEventID: auditID, TunnelID: tunnelID, AccountID: request.Actor.AccountID,
		Name: input.Name, AccessMode: input.AccessMode, Subdomain: input.Subdomain, AddressPolicy: s.addressPolicy, ExpiresAt: input.ExpiresAt, ExpirySet: input.ExpirySet,
		ExpectedGeneration: input.ExpectedGeneration, IdempotencyKey: input.IdempotencyKey, RequestHash: input.RequestHash,
		ActorID: request.Actor.ActorID, AuditActorID: request.Actor.ActorID, ActorType: auditActorType(request.Actor), RequestID: request.RequestID,
		CorrelationID: request.CorrelationID, SourceMachineID: request.Actor.MachineID, Now: now,
	})
	if err != nil {
		return MutationResult{}, err
	}
	return s.describedMutation(ctx, result, request.RequestID), nil
}

func (s *Service) PauseTunnel(ctx context.Context, request tunnelapi.RequestContext, tunnelID string, input MutationInput) (MutationResult, error) {
	return s.transition(ctx, request, tunnelID, DesiredPaused, input)
}

func (s *Service) ResumeTunnel(ctx context.Context, request tunnelapi.RequestContext, tunnelID string, input MutationInput) (MutationResult, error) {
	return s.transition(ctx, request, tunnelID, DesiredActive, input)
}

func (s *Service) DeleteTunnel(ctx context.Context, request tunnelapi.RequestContext, tunnelID string, input MutationInput) (MutationResult, error) {
	return s.transition(ctx, request, tunnelID, DesiredDeleted, input)
}

func (s *Service) transition(ctx context.Context, request tunnelapi.RequestContext, tunnelID, desiredState string, input MutationInput) (MutationResult, error) {
	if err := s.authorize(request, false, "write"); err != nil {
		return MutationResult{}, err
	}
	if desiredState == DesiredDeleted {
		ctx = endingTunnel(ctx)
	}
	ctx, request, _, scopeErr := scopeTunnelManagement(ctx, s.repository, request, tunnelID)
	if scopeErr != nil {
		return MutationResult{}, scopeErr
	}
	if err := validateMutationInput(input, true); err != nil {
		return MutationResult{}, err
	}
	request, normalizeErr := normalizeRequestContext(request, s.newID)
	if normalizeErr != nil {
		return MutationResult{}, normalizeErr
	}
	var err error
	operationID, err := s.newID("operation")
	if err != nil {
		return MutationResult{}, err
	}
	auditID, err := s.newID("event")
	if err != nil {
		return MutationResult{}, err
	}
	result, err := s.repository.Transition(ctx, StateRecord{
		OperationID: operationID, AuditEventID: auditID, TunnelID: tunnelID, AccountID: request.Actor.AccountID,
		DesiredState: desiredState, ExpectedGeneration: input.ExpectedGeneration, IdempotencyKey: input.IdempotencyKey,
		RequestHash: input.RequestHash, ActorID: request.Actor.ActorID, AuditActorID: request.Actor.ActorID, ActorType: auditActorType(request.Actor),
		RequestID: request.RequestID, CorrelationID: request.CorrelationID, SourceMachineID: request.Actor.MachineID,
	})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutationView(result, request.RequestID), nil
}

func (s *Service) Status(ctx context.Context, request tunnelapi.RequestContext, tunnelID string) (HealthView, error) {
	if err := s.authorize(request, false, "read"); err != nil {
		return HealthView{}, err
	}
	ctx, request, _, scopeErr := scopeTunnelManagement(endingTunnel(ctx), s.repository, request, tunnelID)
	if scopeErr != nil {
		return HealthView{}, scopeErr
	}
	tunnel, err := s.repository.Get(ctx, request.Actor.AccountID, tunnelID)
	if err != nil {
		return HealthView{}, err
	}
	request, err = normalizeRequestContext(request, s.newID)
	if err != nil {
		return HealthView{}, err
	}
	now := s.now().UTC()
	var protocols []string
	if tunnel.PausedByPlan {
		found, err := s.repository.ViewFacts(ctx, []string{tunnel.AccountID}, []string{tunnel.ID})
		if err != nil {
			return HealthView{}, err
		}
		protocols = found.Targets[tunnel.ID].Protocols
	}
	view := projectHealth(tunnel, protocols, request.CorrelationID, now)
	facts, err := s.repository.HealthFacts(ctx, request.Actor.AccountID, tunnelID, now)
	if err != nil {
		return HealthView{}, err
	}
	if s.bandwidthThrottled != nil {
		facts.BandwidthThrottled = s.bandwidthThrottled(ctx, request.Actor.AccountID, now)
	}
	view = explainHealth(view, facts)
	if facts.EdgeRefused > 0 {
		view.FloodProtection = &FloodProtection{Refused: facts.EdgeRefused, Since: facts.EdgeRefusedSince,
			Summary: fmt.Sprintf("Paperboat's flood protection refused %d requests or packets to this tunnel since %s UTC: some client addresses sent more than the edge allows.", facts.EdgeRefused, facts.EdgeRefusedSince.Format("15:04"))}
	}
	return view, nil
}

// ReconcileExpired performs the server-side expiry sweep. Expiry changes only
// the computed summary and operation/audit state; desired_state and stable
// identity remain available for an explicit extension or delete.
func (s *Service) ReconcileExpired(ctx context.Context, input ExpiryReconcileRequest) ([]MutationResult, error) {
	if input.Limit == 0 {
		input.Limit = 100
	}
	if input.Now.IsZero() {
		input.Now = s.now().UTC()
	}
	var err error
	request := tunnelapi.RequestContext{RequestID: input.RequestID, CorrelationID: input.CorrelationID}
	request, err = normalizeRequestContext(request, s.newID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.ActorID) == "" {
		return nil, fmt.Errorf("%w: expiry actor id is required", ErrInvalidInput)
	}
	if input.ActorType == "" {
		input.ActorType = "system"
	}
	records, err := s.repository.ReconcileExpired(ctx, ExpiryRecord{
		Now: input.Now, Limit: input.Limit, ActorID: input.ActorID, ActorType: input.ActorType,
		RequestID: request.RequestID, CorrelationID: request.CorrelationID, NewID: s.newID,
	})
	if err != nil {
		return nil, err
	}
	results := make([]MutationResult, 0, len(records))
	for _, record := range records {
		results = append(results, s.mutationView(record, request.RequestID))
	}
	return results, nil
}

// FollowServices points the tunnels of published services at the address their service has now: see SQLRepository.FollowServices.
func (s *Service) FollowServices(ctx context.Context, actorID string) error {
	return s.repository.FollowServices(ctx, actorID)
}

// SettleAddressMoves finishes (or undoes) the address changes in progress: see SQLRepository.SettleAddressMoves.
func (s *Service) SettleAddressMoves(ctx context.Context, input ExpiryReconcileRequest) error {
	if input.Limit == 0 {
		input.Limit = 100
	}
	if input.Now.IsZero() {
		input.Now = s.now().UTC()
	}
	if input.ActorType == "" {
		input.ActorType = "system"
	}
	return s.repository.SettleAddressMoves(ctx, AddressSettleRecord{
		Now: input.Now, Limit: input.Limit, Policy: s.addressPolicy, ActorID: input.ActorID, ActorType: input.ActorType,
		RequestID: input.RequestID, CorrelationID: input.CorrelationID, NewID: s.newID,
	})
}

func (s *Service) authorize(request tunnelapi.RequestContext, requireHost bool, action string) error {
	if err := tunnelapi.Authorize(request.Actor, tunnelapi.AccessRequest{
		AccountID: request.Actor.AccountID, Resource: "tunnels", Action: action, RequireHost: requireHost,
	}); err != nil {
		return err
	}
	if requireHost && request.Actor.MachineID != request.Actor.HostID {
		// The machine verifier supplies one structural machine identity. Keep
		// the two fields equal at this boundary so a caller cannot combine a
		// valid host ID with an unrelated machine/session identity.
		return tunnelapi.ErrHostActorRequired
	}
	return nil
}

func (s *Service) mutationView(record MutationRecord, requestID string) MutationResult {
	return MutationResult{
		Tunnel: tunnelView(record.Tunnel), Operation: tunnelapi.OperationView(record.Operation, requestID),
		Replayed: record.Replayed, Changed: record.Changed,
	}
}

func tunnelView(row dbsqlc.Tunnel) TunnelView {
	view := TunnelView{
		Schema: Schema, Kind: "tunnel", ID: row.ID, AccountID: row.AccountID, Name: row.Name,
		DesiredState: row.DesiredState, AccessMode: row.AccessMode, Generation: row.Generation,
		ETag: tunnelapi.ETag("tunnel", row.ID, row.Generation), StableEndpointID: row.StableEndpointID,
		StableEndpoint: row.StableEndpoint, CreatedByHostID: row.CreatedByHostID,
		CreatedByActorID: row.CreatedByActorID, SummaryCode: row.SummaryCode,
		CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(), OwnerTeamID: row.OwnerTeamID.String,
		PausedByPlan: row.PausedByPlan,
	}
	if row.ExpiresAt.Valid {
		expiresAt := row.ExpiresAt.Time.UTC()
		view.ExpiresAt = &expiresAt
	}
	return view
}

// projectHealth describes the tunnel; protocols are its routes', needed only for one its plan paused.
func projectHealth(tunnel dbsqlc.Tunnel, protocols []string, correlationID string, now time.Time) HealthView {
	if correlationID == "" {
		correlationID = "cor_unknown"
	}
	dimensions := HealthDimensions{
		Service:     HealthDimension{Status: "unknown", Code: "connector_pending"},
		Edge:        HealthDimension{Status: "unknown", Code: "edge_pending"},
		Config:      HealthDimension{Status: "ready", Code: "desired_state_persisted"},
		Route:       HealthDimension{Status: "ready", Code: "route_persisted"},
		Origin:      HealthDimension{Status: "unknown", Code: "origin_pending"},
		DNS:         HealthDimension{Status: "ready", Code: "managed_endpoint"},
		Certificate: HealthDimension{Status: "ready", Code: "edge_certificate"},
		Access:      HealthDimension{Status: "ready", Code: "access_" + tunnel.AccessMode},
		Update:      HealthDimension{Status: "not_applicable", Code: "no_update"},
	}
	overallCode := tunnel.SummaryCode
	if overallCode == "" || overallCode == "pending" {
		overallCode = "tunnel_pending"
	}
	summary := "Tunnel is waiting for a connector and origin readiness check."
	retrying := true
	repairAction := "Check that the Paperboat host service and local app are running, then wait for readiness."
	if tunnel.ExpiresAt.Valid && !tunnel.ExpiresAt.Time.After(now) && tunnel.DesiredState != DesiredDeleted {
		overallCode = "tunnel_expired"
		summary = "Tunnel expiry has passed; new traffic must be rejected."
		retrying = false
		repairAction = "Run `pb tunnel extend <tunnel> --ttl 24h`, or delete the tunnel."
		dimensions.Service = HealthDimension{Status: "down", Code: "tunnel_expired"}
		dimensions.Edge = HealthDimension{Status: "down", Code: "tunnel_expired"}
		dimensions.Route = HealthDimension{Status: "down", Code: "route_expired"}
		dimensions.Origin = HealthDimension{Status: "down", Code: "origin_blocked_expired"}
	} else if tunnel.DesiredState == DesiredDeleted {
		overallCode = "tunnel_deleted"
		summary = "Tunnel is deleted and no longer accepts traffic."
		retrying = false
		repairAction = "Create a new tunnel if the service should be exposed again."
		dimensions.Service = HealthDimension{Status: "down", Code: "tunnel_deleted"}
		dimensions.Edge = HealthDimension{Status: "down", Code: "tunnel_deleted"}
		dimensions.Config = HealthDimension{Status: "not_applicable", Code: "configuration_revoked"}
		dimensions.Route = HealthDimension{Status: "not_applicable", Code: "routes_revoked"}
		dimensions.Origin = HealthDimension{Status: "not_applicable", Code: "origin_not_reached"}
	} else if tunnel.DesiredState == DesiredPaused {
		overallCode = "tunnel_paused"
		summary = "Tunnel is paused; existing identity and routes are preserved."
		retrying = false
		repairAction = "Resume the tunnel when it should accept new traffic."
		if tunnel.PausedByPlan {
			summary = "Paused: over the Free plan's limit."
			repairAction = "It starts again by itself when you upgrade."
			if tunnelshared.RunsOnFree(protocols) {
				repairAction += " To run it on Free, pause another tunnel and resume this one."
			}
		}
		dimensions.Edge = HealthDimension{Status: "degraded", Code: "traffic_paused"}
		dimensions.Route = HealthDimension{Status: "degraded", Code: "route_paused"}
	} else if tunnel.SummaryCode == serviceUnavailable {
		overallCode = serviceUnavailable
		summary = "This tunnel is closed: the app or device it opens is no longer published, or a rule keeps its owner from it."
		retrying = false
		repairAction = "When a rule closed it, the tunnel comes back with the access. For an app or device published again, create a new tunnel and delete this one."
		dimensions.Route = HealthDimension{Status: "down", Code: serviceUnavailable}
		dimensions.Origin = HealthDimension{Status: "not_applicable", Code: "origin_not_reached"}
	} else if tunnel.SummaryCode == "custom_domain_required" {
		overallCode = "custom_domain_required"
		summary = "The self-hosted tunnel needs a verified custom domain before it can accept traffic."
		retrying = false
		repairAction = "Add a custom domain to the route and configure the shown DNS records."
		dimensions.DNS = HealthDimension{Status: "down", Code: "custom_domain_required"}
		dimensions.Certificate = HealthDimension{Status: "unknown", Code: "custom_domain_pending"}
		dimensions.Route = HealthDimension{Status: "down", Code: "custom_domain_required"}
	} else if tunnel.SummaryCode == "route_unavailable" {
		overallCode = "route_unavailable"
		summary = "The edge could not forward a tunnel route."
		repairAction = "Check the origin service and its configured address."
		dimensions.Service = HealthDimension{Status: "ready", Code: "connector_ready"}
		dimensions.Edge = HealthDimension{Status: "ready", Code: "edge_connected"}
		dimensions.Origin = HealthDimension{Status: "unknown", Code: "origin_unverified"}
	} else if tunnel.SummaryCode == "origin_unreachable" {
		overallCode = "origin_unreachable"
		summary = "The tunnel is connected but its local app is not reachable."
		repairAction = "The connector cannot reach the app behind this tunnel. Start it, then wait a few seconds."
		dimensions.Service = HealthDimension{Status: "ready", Code: "connector_ready"}
		dimensions.Edge = HealthDimension{Status: "ready", Code: "edge_connected"}
		dimensions.Origin = HealthDimension{Status: "down", Code: "origin_unreachable"}
	} else if tunnel.SummaryCode == "ready" {
		overallCode = "ready"
		summary = "Tunnel is ready to accept traffic."
		retrying = false
		repairAction = "No action required."
		dimensions.Service = HealthDimension{Status: "ready", Code: "connector_ready"}
		dimensions.Edge = HealthDimension{Status: "ready", Code: "edge_connected"}
		dimensions.Origin = HealthDimension{Status: "ready", Code: "origin_ready"}
	}
	since := tunnel.SummaryTransitionedAt.UTC()
	if since.IsZero() {
		since = tunnel.UpdatedAt.UTC()
	}
	return HealthView{
		Schema: Schema, Kind: "health", ResourceKind: "tunnel", ResourceID: tunnel.ID,
		OverallCode: overallCode, Dimensions: dimensions, Summary: summary, Since: since,
		Retrying: retrying, RepairAction: repairAction, CorrelationID: correlationID,
	}
}

func validateMutationInput(input MutationInput, requireGeneration bool) error {
	if strings.TrimSpace(input.IdempotencyKey) == "" || len(input.IdempotencyKey) > 256 {
		return fmt.Errorf("%w: idempotency key is required", ErrInvalidInput)
	}
	if input.RequestHash == ([sha256.Size]byte{}) {
		return fmt.Errorf("%w: request hash is required", ErrInvalidInput)
	}
	if requireGeneration && input.ExpectedGeneration < 1 {
		return fmt.Errorf("%w: expected generation is required", ErrInvalidInput)
	}
	return nil
}

func validateTunnelName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !tunnelNamePattern.MatchString(name) {
		return "", fmt.Errorf("%w: name must be 1-63 ASCII letters, digits, '.', '_' or '-' and cannot start with punctuation", ErrInvalidInput)
	}
	return name, nil
}

func normalizeAccessMode(value string) (string, error) {
	value = strings.TrimSpace(strings.ToLower(value))
	if value == "" {
		return AccessPublic, nil
	}
	if !validAccessMode(value) {
		return "", fmt.Errorf("%w: access_mode must be public, private or team", ErrInvalidInput)
	}
	return value, nil
}

// ErrTargetBlocked is a target no tunnel opens (lanaddr.TunnelBlocked); the text is for the person who asked for it.
var ErrTargetBlocked = errors.New("A tunnel can't point at this address: cloud metadata, link-local, multicast and reserved addresses are never opened. Use the app's own address, such as localhost:3000.")

// ErrTargetPB is an address pb gives another machine or a published service (lanaddr.PB). Which one it is depends on the
// workspace and the computer; a tunnel names the service instead, whose access is checked for as long as it serves.
var ErrTargetPB = errors.New("This address belongs to another machine or a published service. Choose the service itself (--service with pb), or make the tunnel on that machine.")

// ErrTargetElsewhere is a target on another device, which only a private TCP tunnel reaches: every edge refuses the others
// (connectorprotocol.IngressBinding.Validate). The text is for the person who asked for it.
var ErrTargetElsewhere = errors.New("A tunnel can only point at an app on the machine itself, such as localhost:3000.")

// checkTargetHere is for an address somebody typed; a service's is the server's own (serviceOriginsTx).
func checkTargetHere(protocol, scheme, address string) error {
	if protocol == "private_tcp" || scheme == "unix" || scheme == "file" || wire.OriginHostIsLoopback(address) {
		return nil
	}
	return ErrTargetElsewhere
}

// createProtocol is the route protocol createInitialRoute gives a new tunnel, as far as checkTargetHere asks.
func createProtocol(accessMode, scheme string) string {
	if accessMode == AccessPrivate && scheme == "tcp" {
		return "private_tcp"
	}
	return scheme
}

func validateOriginRequest(origin OriginRequest) error {
	if len(origin.Address) == 0 || len(origin.Address) > 512 || origin.Address != strings.TrimSpace(origin.Address) || strings.ContainsAny(origin.Address, "\r\n\t\x00") {
		return fmt.Errorf("%w: origin.address is not canonical", ErrInvalidInput)
	}
	switch origin.Scheme {
	case "http", "https", "h2c", "tcp", "udp":
		if err := validateHostPort(origin.Address); err != nil {
			return fmt.Errorf("%w: origin.address: %v", ErrInvalidInput, err)
		}
		// A name is checked by the machine, at every connection.
		if ip, err := netip.ParseAddr(wire.OriginHost(origin.Address)); err == nil && lanaddr.PB(ip) {
			return ErrTargetPB
		} else if err == nil && lanaddr.TunnelBlocked(ip) {
			return ErrTargetBlocked
		}
	case "unix":
		if !strings.HasPrefix(origin.Address, "/") || path.Clean(origin.Address) != origin.Address {
			return fmt.Errorf("%w: origin.address must be a clean absolute Unix socket path", ErrInvalidInput)
		}
	default:
		return fmt.Errorf("%w: origin.scheme %q is not supported by tunnel v1 route persistence", ErrInvalidInput, origin.Scheme)
	}
	if origin.TLSPin != "" && (origin.Scheme != "https" || !wire.ValidOriginTLSPin(origin.TLSPin)) {
		return fmt.Errorf("%w: origin.tls_pin is sha256: and 64 hex digits, for an https origin", ErrInvalidInput)
	}
	if origin.HostOverride != nil {
		if err := validateHostOnly(*origin.HostOverride); err != nil {
			return fmt.Errorf("%w: origin.host_override: %v", ErrInvalidInput, err)
		}
	}
	return nil
}

func normalizeOriginRequest(origin OriginRequest) (OriginRequest, error) {
	origin.Scheme = strings.ToLower(strings.TrimSpace(origin.Scheme))
	if origin.HostOverride != nil {
		normalized := strings.ToLower(strings.TrimSpace(*origin.HostOverride))
		origin.HostOverride = &normalized
	}
	if err := validateOriginRequest(origin); err != nil {
		return OriginRequest{}, err
	}
	return origin, nil
}

func validateHostPort(address string) error {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return errors.New("must contain a host and a numeric port")
	}
	if portText == "" || (len(portText) > 1 && portText[0] == '0') {
		return errors.New("port must be canonical")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portText {
		return errors.New("port must be between 1 and 65535")
	}
	if err := validateHostOnly(host); err != nil {
		return err
	}
	return nil
}

func validateHostOnly(host string) error {
	if host == "" || host != strings.TrimSpace(host) || strings.ContainsAny(host, "\r\n\t /?#@") {
		return errors.New("host is invalid")
	}
	if net.ParseIP(host) != nil || strings.EqualFold(host, "localhost") {
		return nil
	}
	if len(host) > 253 || strings.HasSuffix(host, ".") {
		return errors.New("host is invalid")
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return errors.New("host is invalid")
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
				return errors.New("host is invalid")
			}
		}
	}
	return nil
}

func validateStableEndpoint(endpoint string) error {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.Port() != "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return fmt.Errorf("%w: stable endpoint must be an HTTPS host-only URL", ErrInvalidInput)
	}
	host := parsed.Hostname()
	if err := validateDNSName(host); err != nil {
		return fmt.Errorf("%w: stable endpoint host is invalid: %v", ErrInvalidInput, err)
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return fmt.Errorf("%w: stable endpoint must include a configured base domain", ErrInvalidInput)
	}

	return nil
}

func validateStableEndpointForID(endpoint, endpointID string) error {
	if err := validateEndpointID(endpointID); err != nil {
		return fmt.Errorf("%w: stable endpoint identity is invalid: %v", ErrInvalidInput, err)
	}
	if err := validateStableEndpoint(endpoint); err != nil {
		return err
	}

	return nil
}

func validateEndpointID(value string) error {
	return tunnelendpoint.ValidateID(value)
}

func validateDNSName(host string) error {
	if host == "" || len(host) > 253 || host != strings.ToLower(host) || net.ParseIP(host) != nil || strings.EqualFold(host, "localhost") {
		return errors.New("DNS name is invalid")
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return errors.New("DNS label must contain 1-63 characters and cannot start or end with '-'")
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return errors.New("DNS label contains an invalid character")
			}
		}
	}
	return nil
}

func randomID(prefix string) (string, error) {
	value, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return prefix + "_" + value.String(), nil
}

func randomEndpointID() (string, error) { return randomID("endpoint") }

// auditActorType: what pb asks for on a machine is its person's doing (SourceMachineID says where), not the machine's. A team's
// machine has no person: it acts itself, unless a person asked it.
func auditActorType(actor tunnelapi.Actor) string {
	if actor.HostTeamID != "" && actor.ActorID == actor.HostID {
		return "host"
	}
	if actor.Role == "system_worker" {
		return "system"
	}
	return "user"
}

type requestContextIDFailure struct{ cause error }

func (requestContextIDFailure) Error() string   { return "request context ID allocation failed" }
func (e requestContextIDFailure) Unwrap() error { return e.cause }

func normalizeRequestContext(request tunnelapi.RequestContext, newID func(prefix string) (string, error)) (tunnelapi.RequestContext, error) {
	if strings.TrimSpace(request.RequestID) == "" {
		value, err := newID("request")
		if err != nil {
			return tunnelapi.RequestContext{}, requestContextIDFailure{cause: err}
		}
		request.RequestID = value
	}
	if strings.TrimSpace(request.CorrelationID) == "" {
		value, err := newID("correlation")
		if err != nil {
			return tunnelapi.RequestContext{}, requestContextIDFailure{cause: err}
		}
		request.CorrelationID = value
	}
	return request, nil
}

func workspaceCursorPrincipal(ctx context.Context, account string) string {
	if scope, ok := workspace.FromContext(ctx); ok {
		return workspace.InventoryCursorPrincipal(ctx, account+"\x1f"+scope.ID)
	}
	return workspace.InventoryCursorPrincipal(ctx, account)
}
