package nativeprivateaccess

import (
	"context"
	"errors"
	"net"
	"reflect"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
)

var ErrDenied = errors.New("native private access denied")
var ErrInvalid = errors.New("native private access request invalid")
var ErrAuthorityUnavailable = errors.New("machine service current announcement is unavailable")

// ErrServiceNotAnnounced means policy allows the port, but the machine's current service announcement does not
// list it yet (a service started moments ago). Retryable: the host announces new listeners within seconds.
var ErrServiceNotAnnounced = errors.New("the machine has not announced this port yet")

// ErrMachineOffline means the access is allowed, but the machine is not connected now. It is no refusal: an exit node in use
// is still tried under its last access.
var ErrMachineOffline = errors.New("the machine is offline")

// ErrServiceNotPublished means the LAN service the grant names is not (or no longer) published on that machine.
var ErrServiceNotPublished = errors.New("the service is not published on this machine")

// ErrPortNotAllowed means policy lets the caller reach the LAN service, but not on this port (the client shows "No
// access" naming the port: an access rule must allow it).
var ErrPortNotAllowed = errors.New("policy does not allow this port of the service")

// ErrDeniedByRule means a deny rule covers the target: on the service itself, or on a published host or subnet that this
// service or exit node would be a way around.
var ErrDeniedByRule = errors.New("an access rule blocks this target")

// portBlocked: a deny rule closes this port of a machine the caller may use otherwise.
func portBlocked(err error) bool {
	return errors.Is(err, machineservices.ErrPortBlockedByOwner) || errors.Is(err, machineservices.ErrPortBlockedByTeam)
}

type Target struct {
	CLIClientSessionID string `json:"cli_client_session_id,omitempty"`

	InstallationGeneration int64  `json:"installation_generation,omitempty"`
	BootID                 string `json:"boot_id,omitempty"`
	PolicyGeneration       int64  `json:"policy_generation,omitempty"`
	AnnouncementGeneration int64  `json:"announcement_generation,omitempty"`
	AccountID              string `json:"account_id"`
	UserID                 string `json:"user_id"`
	EnvironmentID          string `json:"environment_id"`
	MachineID              string `json:"machine_id"`
	AccessSessionID        string `json:"access_session_id"`
	ResourceKind           string `json:"resource_kind"`
	ResourceID             string `json:"resource_id"`
	ResourceGeneration     int64  `json:"resource_generation"`
	RouteID                string `json:"route_id"`
	RouteGeneration        int64  `json:"route_generation"`
	TargetGeneration       int64  `json:"target_generation"`
	Protocol               string `json:"protocol"`
	TargetScheme           string `json:"target_scheme"`
	TargetAddress          string `json:"target_address"`
	// Email and Name are the person who connects, TokenName the API token or recipe that does instead. Only a grant for
	// the machine's own port carries them, inside its credential.
	Email     string `json:"-"`
	Name      string `json:"-"`
	TokenName string `json:"-"`
}

// Request asks for one grant. ResourceKind is machine_service (a port of the machine), machine_lan_service (ServiceID,
// a published host or subnet service, at TargetAddress) or machine_exit (TargetAddress through the machine as an exit
// node). ResourceID is the machine; RouteID is tcp:<target port> or udp:<target port>.
type Request struct {
	AccountID, UserID, CLIClientSessionID, OperationID, ResourceKind, ResourceID, RouteID, Protocol string
	ServiceID, TargetAddress                                                                        string
	// Workspace is whose offer of the exit node is used, "personal" or a team: an exit grant names it.
	Workspace string
}

// validRequest checks a request's shape: a machine service names neither a service nor a target, a LAN service both,
// an exit grant a target and a workspace, and a LAN or exit target is never loopback, link-local or metadata (mint).
func validRequest(r Request) bool {
	switch r.ResourceKind {
	case "machine_service":
		return r.ServiceID == "" && r.TargetAddress == ""
	case "machine_lan_service":
		return r.ServiceID != "" && len(r.ServiceID) <= 128 && mint.ValidNativeTarget(r.ResourceKind, r.TargetAddress)
	case "machine_exit":
		return r.ServiceID == "" && r.Workspace != "" && mint.ValidNativeTarget(r.ResourceKind, r.TargetAddress)
	}
	return false
}

// routeOf reports whether route is a port of protocol.
func routeOf(route, protocol string) bool {
	named, _, err := wire.ParseRoute(route)
	return err == nil && named == protocol
}

type Resolver interface {
	ResolveNativePrivate(context.Context, Request) (Target, error)
}
type Signer interface {
	SignCredential(mint.CredentialInput) (string, error)
}
type Service struct {
	Audit    *audit.Writer
	Resolver Resolver
	Signer   Signer
	Issuer   string
	Now      func() time.Time
}

type Grant struct {
	Target     Target    `json:"target"`
	Credential string    `json:"credential"`
	ExpiresAt  time.Time `json:"expires_at"`
}

func (s Service) Issue(ctx context.Context, request Request) (grant Grant, returnErr error) {
	defer func() {
		if ctx == nil {
			return
		}
		outcome := "authorized"
		if returnErr != nil {
			var limit *planlimits.SDKLimitError
			outcome = "uncertain"
			if errors.As(returnErr, &limit) || errors.Is(returnErr, ErrDenied) || errors.Is(returnErr, ErrInvalid) || errors.Is(returnErr, ErrServiceNotPublished) || errors.Is(returnErr, ErrPortNotAllowed) || errors.Is(returnErr, machineservices.ErrTeamPrivateAccessOff) || errors.Is(returnErr, teams.ErrSSORequired) || portBlocked(returnErr) {
				outcome = "denied"
			}
		}
		write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		auditErr := auth.RecordSDKAuthorization(write, s.Audit, request.UserID, request.CLIClientSessionID, request.ResourceID, request.OperationID, "private_access", outcome)
		if auditErr != nil {
			if returnErr == nil {
				grant = Grant{}
			}
			returnErr = errors.Join(returnErr, auditErr)
		}
	}()

	if ctx == nil || s.Resolver == nil || s.Signer == nil || s.Issuer == "" || !mint.ValidOperationID(request.OperationID) || !validRequest(request) || !routeOf(request.RouteID, request.Protocol) {
		return Grant{}, ErrInvalid
	}
	target, err := s.Resolver.ResolveNativePrivate(ctx, request)
	if err != nil {
		if err == machineservices.ErrTeamPrivateAccessOff || err == ErrServiceNotPublished || err == ErrPortNotAllowed || err == ErrDeniedByRule || portBlocked(err) {
			return Grant{}, err
		}
		if pureNativeRejection(err, ErrDenied) {
			return Grant{}, ErrDenied
		}
		return Grant{}, err
	}
	if !matchesRequest(target, request) || !validTarget(target) {
		return Grant{}, ErrDenied
	}
	target.CLIClientSessionID = request.CLIClientSessionID
	now := time.Now().UTC()
	if s.Now != nil {
		now = s.Now().UTC()
	}
	// JWT NumericDate is second-granular. Return the identical instant in the
	// stream binding so host comparison cannot reject a valid grant because the
	// JSON timestamp retained sub-second precision.
	issuer, err := admission.New(s.Signer, 0)
	if err != nil {
		return Grant{}, err
	}
	selected := "personal"
	if scope, ok := workspace.FromContext(ctx); ok && scope.TeamID != "" {
		selected = scope.TeamID
	}
	credential, err := issuer.Issue(mint.CredentialInput{WorkspaceID: selected, ActorAccountID: target.UserID, Issuer: s.Issuer, Audience: "paperboat-machine", Subject: target.UserID, JTI: "token_" + uuid.NewString(), IssuedAt: now, CredentialClass: "native_private", Scopes: []string{"private:native"}, EnvironmentID: target.EnvironmentID, AccountID: target.AccountID, MachineID: target.MachineID, UserID: target.UserID, CLIClientSessionID: request.CLIClientSessionID, AssignmentID: target.AccessSessionID, OperationID: request.OperationID, ResourceKind: target.ResourceKind, ResourceID: target.ResourceID, RouteID: target.RouteID, Protocol: target.Protocol, TargetScheme: target.TargetScheme, TargetAddress: target.TargetAddress, ExpectedGeneration: target.ResourceGeneration, RouteGeneration: target.RouteGeneration, TargetGeneration: target.TargetGeneration, InstallationGeneration: target.InstallationGeneration, BootID: target.BootID, PolicyGeneration: target.PolicyGeneration, AnnouncementGeneration: target.AnnouncementGeneration,
		Email: target.Email, Name: target.Name, TokenName: target.TokenName})
	if err != nil {
		return Grant{}, err
	}
	return Grant{Target: target, Credential: credential.Token, ExpiresAt: credential.ExpiresAt}, nil
}

// A credential or resource rejection is expected only when its complete,
// bounded unwrap tree contains no independent operational cause.
func pureNativeRejection(err, expected error) (rejected bool) {
	defer func() {
		if recover() != nil {
			rejected = false
		}
	}()
	if err == nil || expected == nil {
		return false
	}
	nodes, matched := 0, false
	var visit func(error, int) bool
	visit = func(current error, depth int) bool {
		if current == nil || depth >= 8 || nodes >= 32 {
			return false
		}
		typ := reflect.TypeOf(current)
		value := reflect.ValueOf(current)
		if typ == nil || (value.Kind() == reflect.Ptr || value.Kind() == reflect.Interface || value.Kind() == reflect.Map || value.Kind() == reflect.Slice || value.Kind() == reflect.Func) && value.IsNil() {
			return false
		}
		nodes++
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) == 0 {
				return false
			}
			for _, child := range children {
				if !visit(child, depth+1) {
					return false
				}
			}
			return true
		}
		if wrapped, ok := current.(interface{ Unwrap() error }); ok {
			return visit(wrapped.Unwrap(), depth+1)
		}
		if !typ.Comparable() || typ != reflect.TypeOf(expected) || current != expected {
			return false
		}
		matched = true
		return true
	}
	return visit(err, 0) && matched
}

func matchesRequest(t Target, r Request) bool {
	return t.AccountID == r.AccountID && t.UserID == r.UserID && t.ResourceKind == r.ResourceKind && t.ResourceID == r.ResourceID && t.RouteID == r.RouteID && t.Protocol == r.Protocol && (r.TargetAddress == "" || t.TargetAddress == r.TargetAddress)
}

// validTarget: a machine service is the machine's own loopback port, a LAN or exit target never is (mint).
func validTarget(t Target) bool {
	_, port, err := net.SplitHostPort(t.TargetAddress)
	scheme := (t.Protocol == wire.TCP || t.Protocol == wire.UDP) && t.TargetScheme == t.Protocol
	return t.AccountID != "" && t.UserID != "" && t.EnvironmentID != "" && t.MachineID != "" && t.AccessSessionID != "" && t.ResourceID == t.MachineID && t.RouteID == t.Protocol+":"+port && t.InstallationGeneration > 0 && t.BootID != "" && t.PolicyGeneration > 0 && t.AnnouncementGeneration > 0 && t.ResourceID != "" && t.ResourceGeneration > 0 && t.RouteGeneration > 0 && t.TargetGeneration > 0 && scheme && err == nil && mint.ValidNativeTarget(t.ResourceKind, t.TargetAddress)
}
