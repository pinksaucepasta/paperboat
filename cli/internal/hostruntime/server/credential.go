package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

var ErrCredentialPolicy = errors.New("credential policy unavailable")

// BrowserAdmissionCapability names the pre-TLS policy of the E2EE browser
// endpoint. It admits either browser credential class; it is never a frame
// capability, and every application frame is authorized by its own policy.
const BrowserAdmissionCapability = "browser.admission"

type CredentialVerifier interface {
	Verify(context.Context, string, auth.Policy) (auth.Claims, error)
}

type CredentialRevocationWatcher interface {
	Watch(string) (*atomic.Bool, <-chan struct{}, func(), error)
}

type PolicyResolver interface {
	Policy(protocol.Frame) (auth.Policy, error)
}

type CredentialAuthorizer struct {
	Verifier    CredentialVerifier
	Resolver    PolicyResolver
	Token       string
	Revocations CredentialRevocationWatcher
	// browserCarrier is set once by BindBrowserCarrier before the connection is served.
	browserCarrier string
	// channelUsed is set once by BindChannelUse before the connection is served.
	channelUsed   func()
	mu            sync.Mutex
	verified      *auth.Claims
	jti           string
	revoked       *atomic.Bool
	revokedSignal <-chan struct{}
	release       func()
}

func (a *CredentialAuthorizer) Authorize(ctx context.Context, frame protocol.Frame) (Authorization, error) {
	if a.Verifier == nil || a.Resolver == nil || a.Token == "" {
		return Authorization{}, ErrCredentialPolicy
	}
	if frame.Capability == BrowserAdmissionCapability {
		return Authorization{}, ErrCredentialPolicy
	}
	policy, err := a.Resolver.Policy(frame)
	if err != nil {
		return Authorization{}, err
	}
	claims, err := a.verifiedClaims(ctx, policy)
	if err != nil {
		return Authorization{}, err
	}
	if frame.Capability == "file-transfer.v1" && claims.SourceMachineID == "" && claims.CredentialClass != "browser_terminal_operation" {
		return Authorization{}, ErrCredentialPolicy
	}
	role := terminalRole(claims)
	if claims.CredentialClass == "terminal_operation" && (role == "" || claims.SessionID == "" || claims.CLIClientSessionID == "" || role != TerminalRoleOwner && (claims.AccountID == "" || claims.ExpectedGeneration < 1)) {
		return Authorization{}, ErrCredentialPolicy
	}
	browserTerminal := claims.CredentialClass == "browser_terminal_operation"
	terminalFrame := frame.Capability == "terminal.v1" || frame.Type == "ack" || frame.Type == "detach"
	browserUpload := frame.Capability == "file-transfer.v1" && role == TerminalRoleOwner
	if browserTerminal && ((!terminalFrame && !browserUpload) || !validBrowserTerminalClaims(claims)) {
		return Authorization{}, ErrCredentialPolicy
	}
	browserInspector := claims.CredentialClass == "browser_inspector_operation"
	if (browserInspector || frame.Capability == "inspector.v1") && (frame.Capability != "inspector.v1" || frame.Type == "ack" || frame.Type == "detach" || !validBrowserInspectorClaims(claims)) {
		return Authorization{}, ErrCredentialPolicy
	}
	if claims.CredentialClass == "config_compare" {
		if frame.Capability != "config.compare.v1" || !validConfigCompareClaims(claims) {
			return Authorization{}, ErrCredentialPolicy
		}
	}
	replay := claims.CredentialClass == recording.CredentialClass
	if (replay || frame.Capability == recording.Capability) && (frame.Capability != recording.Capability || frame.Type == "ack" || frame.Type == "detach" || !validRecordingReplayClaims(claims)) {
		return Authorization{}, ErrCredentialPolicy
	}
	browserRecording := replay && claims.BrowserAttachmentID != ""
	browserMachine := claims.CredentialClass == machinechannel.CredentialClass
	if (browserMachine || frame.Capability == machinechannel.Capability) && (frame.Capability != machinechannel.Capability || frame.Type == "ack" || frame.Type == "detach" || !validBrowserMachineClaims(claims)) {
		return Authorization{}, ErrCredentialPolicy
	}
	details := claims.CredentialClass == terminaldetails.CredentialClass
	if (details || frame.Capability == terminaldetails.Capability) && (frame.Capability != terminaldetails.Capability || frame.Type == "ack" || frame.Type == "detach" || !validTerminalDetailsClaims(claims)) {
		return Authorization{}, ErrCredentialPolicy
	}
	var revoked *atomic.Bool
	if a.Revocations != nil {
		a.mu.Lock()
		if a.jti != "" && a.jti != claims.JTI {
			a.mu.Unlock()
			return Authorization{}, ErrCredentialPolicy
		}
		if a.revoked == nil {
			a.revoked, a.revokedSignal, a.release, err = a.Revocations.Watch(claims.JTI)
			a.jti = claims.JTI
		}
		revoked = a.revoked
		a.mu.Unlock()
		if revoked != nil && revoked.Load() {
			return Authorization{}, &auth.Error{Code: auth.Revoked}
		}
		if err != nil {
			return Authorization{}, err
		}
	}
	binding, err := stableClaimsBinding(claims)
	if err != nil {
		return Authorization{}, err
	}
	resourceID := claims.AssignmentID
	accountID := claims.AccountID
	if accountID == "" && role == TerminalRoleOwner {
		accountID = claims.UserID
	}
	clientID := claims.CLIClientSessionID
	if browserTerminal || browserInspector || browserRecording || browserMachine {
		clientID = claims.BrowserAttachmentID
	}
	if replay {
		resourceID = claims.ResourceID // the one recording the ticket opens
	}
	return Authorization{
		WorkspaceID:         claims.WorkspaceID,
		ActorAccountID:      claims.ActorAccountID,
		JournalBinding:      binding,
		EnvironmentID:       claims.EnvironmentID,
		MachineID:           claims.MachineID,
		SourceMachineID:     claims.SourceMachineID,
		DeliveryClientID:    claims.DeliveryClientID,
		TransferDirection:   claims.TransferDirection,
		UserID:              claims.UserID,
		AccountID:           accountID,
		Sender:              inbox.Sender{Name: claims.Name, Machine: claims.SourceMachineName},
		ClientID:            clientID,
		SessionID:           claims.SessionID,
		TerminalRole:        role,
		TerminalGeneration:  uint64(claims.ExpectedGeneration),
		BrowserTerminal:     browserTerminal,
		BrowserInspector:    browserInspector,
		BrowserRecording:    browserRecording,
		BrowserMachine:      browserMachine,
		BrowserInbox:        browserMachine && slices.Contains(claims.Scope, machinechannel.ScopeInbox),
		BrowserAttachmentID: claims.BrowserAttachmentID,
		BrowserCarrier:      a.browserCarrier,
		PolicyGeneration:    uint64(claims.PolicyGeneration),
		ResourceID:          resourceID,
		OperationID:         claims.OperationID,
		RequestID:           claims.RequestID,
		RequestHash:         claims.RequestHash,
		IdempotencyKey:      claims.IdempotencyKey,
		ApprovedFiles:       claims.ApprovedFiles,
		ApprovedBytes:       claims.ApprovedBytes,
		ExpiresAt:           time.Unix(claims.ExpiresAt, 0).UTC(),
		Revoked:             revoked,
		ChannelUsed:         a.channelUsed,
		RevokedSignal:       a.revokedSignal,
		Value:               claims,
	}, nil
}

// A CredentialAuthorizer belongs to one authenticated connection. Reusing its
// verified claims keeps accepted commands independent of token wall-clock TTL.
func (a *CredentialAuthorizer) verifiedClaims(ctx context.Context, policy auth.Policy) (auth.Claims, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.verified != nil {
		if err := auth.ValidateAdmitted(*a.verified, policy); err != nil {
			return auth.Claims{}, err
		}
		return *a.verified, nil
	}
	claims, err := a.Verifier.Verify(ctx, a.Token, policy)
	if err == nil {
		a.verified = &claims
	}
	return claims, err
}

// Browser channel kinds: what one browser E2E connection may carry.
const (
	BrowserChannelTerminal  = "terminal"
	BrowserChannelInspector = "inspector"
	BrowserChannelRecording = recording.TicketRole
	BrowserChannelMachine   = machinechannel.Role
)

// BindChannelUse sets what the machine channel calls when it reaches the Inbox.
func (a *CredentialAuthorizer) BindChannelUse(used func()) { a.channelUsed = used }

// BindBrowserCarrier records the runtime carrier the browser connection arrived on.
func (a *CredentialAuthorizer) BindBrowserCarrier(carrier string) { a.browserCarrier = carrier }

// BrowserTerminalPublicKeySHA256 verifies the browser terminal, inspector, recording replay or machine
// credential before TLS starts and returns its browser client certificate pin and its channel
// kind. The credential is verified again when ServeAuthenticated authorizes application frames.
func (a *CredentialAuthorizer) BrowserTerminalPublicKeySHA256(ctx context.Context) (string, string, error) {
	if a.Verifier == nil || a.Resolver == nil || a.Token == "" {
		return "", "", ErrCredentialPolicy
	}
	policy, err := a.Resolver.Policy(protocol.Frame{Capability: BrowserAdmissionCapability})
	if err != nil {
		return "", "", err
	}
	claims, err := a.verifiedClaims(ctx, policy)
	if err != nil {
		return "", "", err
	}
	switch {
	case claims.CredentialClass == "browser_terminal_operation" && validBrowserTerminalClaims(claims):
		return claims.BrowserPublicKeySHA256, BrowserChannelTerminal, nil
	case claims.CredentialClass == "browser_inspector_operation" && validBrowserInspectorClaims(claims):
		return claims.BrowserPublicKeySHA256, BrowserChannelInspector, nil
	case validBrowserMachineClaims(claims):
		return claims.BrowserPublicKeySHA256, BrowserChannelMachine, nil
	case claims.CredentialClass == recording.CredentialClass && validRecordingReplayClaims(claims) && claims.BrowserAttachmentID != "":
		return claims.BrowserPublicKeySHA256, BrowserChannelRecording, nil
	default:
		return "", "", ErrCredentialPolicy
	}
}

// validRecordingReplayClaims accepts a replay ticket for exactly one recording on this machine,
// held by the viewer it names: natively by a CLI session, or by one browser and its key.
func validRecordingReplayClaims(c auth.Claims) bool {
	browser := c.BrowserAttachmentID != "" || c.BrowserPublicKeySHA256 != ""
	return c.CredentialClass == recording.CredentialClass && len(c.Scope) == 1 && c.Scope[0] == recording.Scope &&
		c.ResourceKind == recording.ResourceKind && recording.ValidRecordingID(c.ResourceID) && c.EnvironmentID != "" && c.MachineID != "" &&
		c.UserID != "" && c.AccountID == c.UserID && c.SessionID == "" && c.ExpectedGeneration == 0 &&
		(browser && c.BrowserAttachmentID != "" && c.BrowserPublicKeySHA256 != "" && c.CLIClientSessionID == "" || !browser && c.CLIClientSessionID != "")
}

// validBrowserInspectorClaims accepts a machine-scoped inspector channel: it
// names a browser and its key but no terminal session or generation.
func validBrowserInspectorClaims(claims auth.Claims) bool {
	return claims.CredentialClass == "browser_inspector_operation" && len(claims.Scope) == 1 && claims.Scope[0] == "inspector:use" && validBrowserChannelClaims(claims)
}

// validBrowserMachineClaims accepts the console's channel to this machine.
func validBrowserMachineClaims(claims auth.Claims) bool {
	return claims.CredentialClass == machinechannel.CredentialClass && (slices.Equal(claims.Scope, machinechannel.Scopes(false)) || slices.Equal(claims.Scope, machinechannel.Scopes(true))) && validBrowserChannelClaims(claims)
}

// validTerminalDetailsClaims accepts a grant that names a person, this machine and the terminals or file lists of one request.
func validTerminalDetailsClaims(claims auth.Claims) bool {
	return claims.CredentialClass == terminaldetails.CredentialClass && terminaldetails.ValidScopes(claims.Scope) &&
		claims.EnvironmentID != "" && claims.MachineID != "" && claims.UserID != "" && claims.AccountID == claims.UserID && claims.RequestHash != "" && claims.AssignmentID != "" &&
		claims.SessionID == "" && claims.ExpectedGeneration == 0 && claims.BrowserAttachmentID == ""
}

func validBrowserChannelClaims(claims auth.Claims) bool {
	return claims.EnvironmentID != "" && claims.UserID != "" && claims.AccountID == claims.UserID && claims.MachineID != "" && claims.BrowserAttachmentID != "" && claims.BrowserPublicKeySHA256 != "" && claims.SessionID == "" && claims.ExpectedGeneration == 0 && claims.PolicyGeneration == 0
}

func validBrowserTerminalClaims(claims auth.Claims) bool {
	return terminalRole(claims) != "" && claims.EnvironmentID != "" && claims.AccountID != "" && claims.UserID != "" && claims.MachineID != "" && claims.SessionID != "" && claims.BrowserAttachmentID != "" && claims.ExpectedGeneration > 0 && claims.PolicyGeneration > 0 && claims.BrowserPublicKeySHA256 != ""
}

func terminalRole(claims auth.Claims) TerminalRole {
	if claims.CredentialClass != "terminal_operation" && claims.CredentialClass != "browser_terminal_operation" || len(claims.Scope) != 1 {
		return ""
	}
	switch claims.Scope[0] {
	case "terminal:operate":
		return TerminalRoleOwner
	case "terminal:view":
		return TerminalRoleViewer
	case "terminal:control":
		return TerminalRoleInteractive
	default:
		return ""
	}
}

func (a *CredentialAuthorizer) CloseAuthorization() {
	a.mu.Lock()
	if a.release != nil {
		a.release()
		a.release = nil
	}
	a.mu.Unlock()
}

func stableClaimsBinding(claims auth.Claims) (string, error) {
	// Native operation grants use AssignmentID for the renewable access-session
	// instance, not the durable resource. Normalize only this binding copy; the
	// original claims still identify the admitted grant for resource/revocation checks.
	switch claims.CredentialClass {
	case "terminal_operation", "exec_operation", "ssh_operation", "file_transfer":
		claims.AssignmentID = ""
	}
	// Exclude token-instance fields (JTI and timestamps) so a renewed credential
	// can retrieve the same durable operation result without crossing identity,
	// resource, class, or exact-scope boundaries.
	encoded, err := json.Marshal(struct {
		WorkspaceID            string   `json:"workspace_id"`
		ActorAccountID         string   `json:"actor_account_id"`
		Issuer                 string   `json:"issuer"`
		Subject                string   `json:"subject"`
		Class                  string   `json:"class"`
		Scopes                 []string `json:"scopes"`
		EnvironmentID          string   `json:"environment_id"`
		AccountID              string   `json:"account_id"`
		MachineID              string   `json:"machine_id"`
		SourceMachineID        string   `json:"source_machine_id"`
		UserID                 string   `json:"user_id"`
		ActorID                string   `json:"actor_id"`
		CLIClientSessionID     string   `json:"cli_client_session_id"`
		HelperID               string   `json:"helper_id"`
		SessionID              string   `json:"session_id"`
		BrowserAttachmentID    string   `json:"browser_attachment_id"`
		BrowserPublicKeySHA256 string   `json:"browser_public_key_sha256"`
		PolicyGeneration       int64    `json:"policy_generation"`
		OperationID            string   `json:"operation_id"`
		AssignmentID           string   `json:"assignment_id"`
		ExpectedGeneration     int64    `json:"expected_generation"`
		IdempotencyKey         string   `json:"idempotency_key"`
		RequestID              string   `json:"request_id"`
		CorrelationID          string   `json:"correlation_id"`
		RequestHash            string   `json:"request_hash"`
	}{claims.WorkspaceID, claims.ActorAccountID, claims.Issuer, claims.Subject, claims.CredentialClass, claims.Scope, claims.EnvironmentID, claims.AccountID, claims.MachineID, claims.SourceMachineID, claims.UserID, claims.ActorID, claims.CLIClientSessionID, claims.HelperID, claims.SessionID, claims.BrowserAttachmentID, claims.BrowserPublicKeySHA256, claims.PolicyGeneration, claims.OperationID, claims.AssignmentID, claims.ExpectedGeneration, claims.IdempotencyKey, claims.RequestID, claims.CorrelationID, claims.RequestHash})
	if err != nil {
		return "", err
	}
	if claims.CredentialClass == "config_compare" {
		tuple, err := json.Marshal(struct {
			Binding           json.RawMessage `json:"binding"`
			AssignmentVersion int64           `json:"assignment_version"`
			Path              string          `json:"path"`
			Conflict          string          `json:"conflict"`
			Remote            string          `json:"remote"`
			Generation        int64           `json:"generation"`
		}{encoded, claims.AssignmentVersion, claims.ConfigPath, claims.ConflictRevision, claims.ExpectedRemoteRevision, claims.InstallationGeneration})
		if err != nil {
			return "", err
		}
		encoded = tuple
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func validConfigCompareClaims(c auth.Claims) bool {
	if c.AssignmentID == "" || c.AssignmentVersion < 1 || c.ConfigPath == "" || c.ConflictRevision == "" || c.ExpectedRemoteRevision == "" || c.EnvironmentID == "" || c.MachineID == "" || c.InstallationGeneration < 1 || c.UserID == "" || c.AccountID == "" {
		return false
	}
	return c.CredentialClass == "config_compare" && c.SourceMachineID != "" && c.CLIClientSessionID != ""
}
