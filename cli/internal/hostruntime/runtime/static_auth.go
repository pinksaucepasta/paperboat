package runtime

import (
	"context"
	"crypto/ed25519"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

var ErrStaticAuthInvalid = errors.New("invalid static authorization configuration")

type StaticAuthConfig struct {
	Issuer        string
	EnvironmentID string
	MachineID     string
	HelperID      string
	Keys          map[string]ed25519.PublicKey
	RevokedJTIs   []string
	Clock         auth.Clock
}

type CredentialAuthConfig struct {
	InstallationGeneration int64
	Issuer                 string
	EnvironmentID          string
	MachineID              string
	HelperID               string
	Verifier               server.CredentialVerifier
	Revocations            server.CredentialRevocationWatcher
}

func NewCredentialAuthorizer(config CredentialAuthConfig) (server.AuthorizerFactory, error) {
	return newCredentialAuthorizer(config, false)
}

// NewBrowserTerminalCredentialAuthorizer creates the credential factory used
// only by the E2EE browser-terminal transport. Plain /v1/runtime deliberately
// keeps using NewCredentialAuthorizer and therefore cannot accept browser
// terminal credentials.
func NewBrowserTerminalCredentialAuthorizer(config CredentialAuthConfig) (server.AuthorizerFactory, error) {
	return newCredentialAuthorizer(config, true)
}

func newCredentialAuthorizer(config CredentialAuthConfig, browserTerminalOnly bool) (server.AuthorizerFactory, error) {
	if config.Issuer == "" || config.EnvironmentID == "" || config.MachineID == "" || config.HelperID == "" || config.Verifier == nil {
		return nil, ErrStaticAuthInvalid
	}
	resolver := staticPolicyResolver{issuer: config.Issuer, environmentID: config.EnvironmentID, machineID: config.MachineID, helperID: config.HelperID, installationGeneration: config.InstallationGeneration, browserTerminalOnly: browserTerminalOnly}
	return func(token string) (server.Authorizer, error) {
		if token == "" || len(token) > 16<<10 {
			return nil, ErrStaticAuthInvalid
		}
		return &server.CredentialAuthorizer{Verifier: config.Verifier, Resolver: resolver, Token: token, Revocations: config.Revocations}, nil
	}, nil
}

type staticKeys struct{ keys map[string]ed25519.PublicKey }

func (s staticKeys) Lookup(_ context.Context, keyID string) (ed25519.PublicKey, bool, error) {
	key, ok := s.keys[keyID]
	return append(ed25519.PublicKey(nil), key...), ok, nil
}
func (staticKeys) Refresh(context.Context) error { return nil }

type staticRevocations map[string]bool

func (r staticRevocations) Revoked(claims auth.Claims) bool { return r[claims.JTI] }

type staticPolicyResolver struct {
	issuer                 string
	environmentID          string
	machineID              string
	installationGeneration int64
	helperID               string
	browserTerminalOnly    bool
}

func (r staticPolicyResolver) Policy(frame protocol.Frame) (auth.Policy, error) {
	base := auth.Policy{Issuer: r.issuer, Audience: "paperboat-machine", EnvironmentID: r.environmentID, MachineID: r.machineID}
	if r.browserTerminalOnly && frame.Type != "ack" && frame.Type != "detach" && frame.Capability != "terminal.v1" && frame.Capability != "file-transfer.v1" && frame.Capability != "inspector.v1" && frame.Capability != recording.Capability && frame.Capability != machinechannel.Capability && frame.Capability != server.BrowserAdmissionCapability {
		return auth.Policy{}, ErrStaticAuthInvalid
	}
	if !r.browserTerminalOnly && (frame.Capability == "inspector.v1" || frame.Capability == machinechannel.Capability || frame.Capability == server.BrowserAdmissionCapability) {
		return auth.Policy{}, ErrStaticAuthInvalid
	}
	if frame.Type == "ack" || frame.Type == "detach" {
		base.CredentialClass = r.terminalCredentialClass()
		base.AnyScopes = [][]string{{"terminal:operate"}, {"terminal:view"}, {"terminal:control"}}
		return base, nil
	}
	switch frame.Capability {
	case server.BrowserAdmissionCapability:
		// Pre-TLS admission accepts every browser class; every later frame
		// is checked against its own capability's exact class and scope.
		base.CredentialClass = "browser_terminal_operation"
		base.AllowedCredentialClasses = []string{"browser_inspector_operation", recording.CredentialClass, machinechannel.CredentialClass}
		base.AnyScopes = [][]string{{"terminal:operate"}, {"terminal:view"}, {"terminal:control"}, {"inspector:use"}, {recording.Scope}, machinechannel.Scopes(false), machinechannel.Scopes(true)}
	case "inspector.v1":
		base.CredentialClass = "browser_inspector_operation"
		base.Scopes = []string{"inspector:use"}
	case machinechannel.Capability:
		base.CredentialClass = machinechannel.CredentialClass
		base.AnyScopes = [][]string{machinechannel.Scopes(false), machinechannel.Scopes(true)}
	case recording.Capability:
		// A replay ticket: the server checked the replay rule and wrote the audit event before
		// minting it for exactly one recording, for minutes.
		base.CredentialClass = recording.CredentialClass
		base.Scopes = []string{recording.Scope}
		base.MaxLifetime = recording.TicketLifetime
	case terminaldetails.Capability:
		base.CredentialClass = terminaldetails.CredentialClass
		base.AnyScopes = [][]string{terminaldetails.Scopes(""), terminaldetails.Scopes(terminaldetails.ScopePeople), terminaldetails.Scopes(terminaldetails.ScopeOthers), {terminaldetails.ScopeFiles}}
		base.MaxLifetime = terminaldetails.GrantLifetime
	case "terminal.v1":
		base.CredentialClass = r.terminalCredentialClass()
		base.AnyScopes = [][]string{{"terminal:operate"}, {"terminal:view"}, {"terminal:control"}}
	case "health.v1":
		base.CredentialClass = "terminal_operation"
		base.AnyScopes = [][]string{{"terminal:operate"}, {"terminal:view"}, {"terminal:control"}}
	case "exec.v1":
		base.CredentialClass = "exec_operation"
		base.Scopes = []string{"exec:operate"}
		base.OperationID = frame.OperationID
	case "ssh.v1":
		base.CredentialClass = "ssh_operation"
		base.Scopes = []string{"ssh:operate"}
		base.OperationID = frame.OperationID
	case server.TunnelCreateCapability:
		base.CredentialClass = "tunnel_create"
		base.Scopes = []string{"tunnel:create"}
		base.OperationID = frame.OperationID
		base.SingleUse = true
	case server.ConfigPlanCapability:
		base.CredentialClass = "config_plan"
		base.Scopes = []string{"config:plan"}
		base.OperationID = frame.OperationID
		base.SingleUse = true
	case "inbox.read.v1":
		base.CredentialClass = "inbox_read"
		base.Scopes = []string{"inbox:read"}
		base.OperationID = frame.OperationID
		base.SingleUse = true
	case "inbox.size.v1":
		base.CredentialClass = "inbox_size"
		base.Scopes = []string{"inbox:size"}
		base.OperationID = frame.OperationID
		base.SingleUse = true
	case "inbox.list.v1":
		base.CredentialClass = "inbox_list"
		base.Scopes = []string{"inbox:list"}
		base.OperationID = frame.OperationID
		base.SingleUse = true
	case "inbox.delete.v1":
		base.CredentialClass = "inbox_delete"
		base.Scopes = []string{"inbox:delete"}
		base.OperationID = frame.OperationID
		base.SingleUse = true
	case "inbox.send.v1":
		base.CredentialClass = "inbox_send"
		base.Scopes = []string{"inbox:send"}
		base.OperationID = frame.OperationID
		base.SingleUse = true
	case "inbox.hold.v1":
		base.CredentialClass = "inbox_hold"
		base.Scopes = []string{"inbox:hold"}
		base.OperationID = frame.OperationID
		base.SingleUse = true
	case "private.access.v1":
		base.CredentialClass = "native_private"
		base.Scopes = []string{"private:native"}
		base.OperationID = frame.OperationID
	case "file-transfer.v1":
		if r.browserTerminalOnly {
			base.CredentialClass = "browser_terminal_operation"
			base.Scopes = []string{"terminal:operate"}
			return base, nil
		}
		base.CredentialClass = "file_transfer"
		base.Scopes = []string{"file:transfer"}
	case "config.compare.v1":
		base.CredentialClass = "config_compare"
		base.OperationID = frame.OperationID
		base.InstallationGeneration = r.installationGeneration
		base.Scopes = []string{"config:compare"}
	case "config.apply.v1":
		base.CredentialClass = "config_sync"
		base.Scopes = []string{"config:pull", "config:apply", "config:report"}
	default:
		return auth.Policy{}, ErrStaticAuthInvalid
	}
	return base, nil
}

func (r staticPolicyResolver) terminalCredentialClass() string {
	if r.browserTerminalOnly {
		return "browser_terminal_operation"
	}
	return "terminal_operation"
}
