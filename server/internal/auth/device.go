package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
	"github.com/pinksaucepasta/paperboat/server/internal/ipblocks"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/addrlimit"
)

type DeviceError struct {
	Code       string
	Interval   int
	RetryAfter int
}

func (e *DeviceError) Error() string { return e.Code }

type DeviceAuthorizationInput struct {
	ClientID, ClientLabel, DeviceType, OS string
	Scopes                                []string
	Network                               string
	// Enroll is set by a device that is not yet a machine: approving the login then also
	// enrolls it. EnrolledMachineID names the machine a device already is, so re-login only
	// signs it back in. Workspace is the destination the device asked for ("" = none).
	Enroll            bool
	EnrolledMachineID string
	Workspace         string
	// Installation is the random id one install of pb or the app keeps across sign-ins ("" = none): the session
	// this login makes replaces that installation's older ones, as a new Tailscale login replaces the node's key.
	Installation string
}

type DeviceAuthorization struct {
	DeviceCode, UserCode, VerificationURI, VerificationURIComplete string
	ExpiresIn, Interval                                            int
}

type DeviceTokenInput struct {
	ClientID, DeviceCode, Network string
	// Wait holds the poll of a pending grant until it is decided, at most MaxDevicePollWait.
	Wait time.Duration
}

const (
	// MaxDevicePollWait bounds a held sign-in poll below the request timeout and pb's own 15 s.
	MaxDevicePollWait = 10 * time.Second
	// devicePollCheck is how often a held poll reads the grant's state.
	devicePollCheck = 500 * time.Millisecond
)

type TokenSet struct {
	AccessToken, RefreshToken, TokenType, Scope, CLIClientSessionID string
	ExpiresIn                                                       int
	// Enrollment is the one-shot machine enrollment an approved device login mints; nil for
	// refreshes and for devices that are already machines.
	Enrollment *DeviceEnrollment
	// MachineID is a phone's own machine id; empty for a computer, which gets one when it enrolls.
	MachineID string
}

// DeviceEnrollment is returned only to the device that owns the approved grant.
type DeviceEnrollment struct {
	BootstrapToken string
	ServerURL      string
	ExpiresAt      time.Time
	WorkspaceID    string
	// Admission is "pending" when the chosen team must accept the machine, else "accepted".
	Admission string
}

// ErrWorkspaceForbidden means the account may not add machines to the chosen workspace.
var ErrWorkspaceForbidden = errors.New("workspace is unavailable for new machines")

// DeviceEnroller is the machine side of a device login: it checks the destination workspace
// at approval, mints the enrollment, and describes a machine that is already enrolled.
type DeviceEnroller interface {
	ValidateWorkspace(ctx context.Context, tx *db.Tx, userID, workspaceID string) error
	IssueEnrollment(ctx context.Context, userID, grantID, workspaceID string) (DeviceEnrollment, error)
	EnrolledMachine(ctx context.Context, userID, machineID string) (EnrolledMachine, bool, error)
	// Admission says whether a machine this account adds to the workspace is accepted at once or waits.
	Admission(ctx context.Context, userID, workspaceID string) (string, error)
}

// Admission reports what adding a machine to the workspace does for the account.
func (s *DeviceService) Admission(ctx context.Context, userID, workspaceID string) (string, error) {
	if s.enroller == nil || workspaceID == "" {
		return "", nil
	}
	return s.enroller.Admission(ctx, userID, workspaceID)
}

// EnrolledMachine describes the machine a re-login belongs to.
type EnrolledMachine struct {
	ID, Alias  string
	Workspaces []string
}

type DeviceRequest struct {
	ClientLabel, DeviceType, OS, UserCode, State string
	Scopes                                       []string
	IssuedAt, ExpiresAt                          time.Time
	// Enroll reports whether approving also enrolls the device. RequestedWorkspace is what the
	// device asked for; WorkspaceID is the approved destination ("personal" or a team id).
	Enroll             bool
	RequestedWorkspace string
	WorkspaceID        string
	EnrolledMachineID  string
}

type ClientPrincipal struct {
	SessionID string
	User      User
	Scopes    []string
	// APITokenID is set for a session started from an API token (StartAPITokenSession);
	// APITokenScoped when that token is limited (a scope or permissions); APITokenTeamID is the token's team, "" for the personal workspace.
	APITokenID     string
	APITokenScoped bool
	APITokenTeamID string
	// APITokenPermissions are a limited token's levels by area.
	APITokenPermissions TokenPermissions
	// RecipeID is set for a session started from a recipe (StartRecipeSession); MachineID is
	// the machine the session runs on, which its recipe's reach never limits.
	RecipeID     string
	RecipeTeamID string
	MachineID    string
}

func (p ClientPrincipal) HasScope(scope string) bool { return slices.Contains(p.Scopes, scope) }

type ClientSession struct {
	ID, ClientID, ClientLabel, DeviceType, OS, State string
	Scopes                                           []string
	CreatedAt, ApprovedAt                            time.Time
	LastUsedAt, RevokedAt                            *time.Time
	RevocationReason                                 *string
	Current                                          bool
	// MachineID is the paired machine this session signs in ("" = none); its label is the machine's name.
	MachineID string
}

type ClientSessionPage struct {
	Items                []ClientSession
	Limit, Offset, Total int
	NextOffset           *int
}

type DeviceService struct {
	authorizationEncryptionKey string
	db                         *db.DB
	audit                      *audit.Writer
	cfg                        config.CLIAuth
	keys                       [][]byte
	enroller                   DeviceEnroller
	draining                   <-chan struct{} // closes when the server drains; nil: never
	ownAccounts                bool
	now                        func() time.Time
}

func NewDeviceService(store *db.DB, auditWriter *audit.Writer, cfg config.CLIAuth, hashKeys []string) *DeviceService {
	keys := make([][]byte, 0, len(hashKeys))
	for _, key := range hashKeys {
		if key != "" {
			keys = append(keys, []byte(key))
		}
	}
	return &DeviceService{db: store, audit: auditWriter, cfg: cfg, keys: keys, now: func() time.Time { return time.Now().UTC() }}
}

// checkNetwork refuses a CLI login from a network an operator blocked (the address is the trusted client address).
func (s *DeviceService) checkNetwork(ctx context.Context, network string) error {
	if err := ipblocks.Check(ctx, s.db.Pool(), network); err != nil {
		if errors.Is(err, ipblocks.ErrBlocked) {
			return &DeviceError{Code: "ip_blocked"}
		}
		return err
	}
	return nil
}

// MaxClientLabelLength is the longest name (bytes) a signed-in device may have, at sign-in and when renamed.
func (s *DeviceService) MaxClientLabelLength() int { return s.cfg.MaxClientLabelLength }

// EndHeldPollsOn answers every held and later poll "pending" at once when draining closes, so pb asks the server's
// replacement (machineevents.Hub.DrainSignal, which ends the event waits).
func (s *DeviceService) EndHeldPollsOn(draining <-chan struct{}) { s.draining = draining }

func (s *DeviceService) SetEnroller(enroller DeviceEnroller) { s.enroller = enroller }

func (s *DeviceService) Authorize(ctx context.Context, in DeviceAuthorizationInput) (DeviceAuthorization, error) {
	if in.ClientID != s.cfg.ClientID {
		return DeviceAuthorization{}, &DeviceError{Code: "invalid_client"}
	}
	in.ClientLabel = strings.TrimSpace(in.ClientLabel)
	if in.ClientLabel == "" || len(in.ClientLabel) > s.cfg.MaxClientLabelLength || strings.TrimSpace(in.OS) == "" || !slices.Contains([]string{"desktop", "server", "container", "app"}, in.DeviceType) {
		return DeviceAuthorization{}, &DeviceError{Code: "validation_failed"}
	}
	if !exactScopes(in.Scopes, requestableScopes(in.DeviceType, s.cfg.AllowedScopes)) {
		return DeviceAuthorization{}, &DeviceError{Code: "invalid_scope"}
	}
	in.Workspace, in.EnrolledMachineID = strings.TrimSpace(in.Workspace), strings.TrimSpace(in.EnrolledMachineID)
	if len(in.Workspace) > 64 || len(in.EnrolledMachineID) > 128 || in.Enroll && in.EnrolledMachineID != "" || !in.Enroll && in.Workspace != "" ||
		in.DeviceType == "app" && in.Installation == "" || // its machine id belongs to the installation
		in.DeviceType == "app" && (in.Enroll || in.EnrolledMachineID != "") || // an app hosts nothing, so it never becomes a machine
		in.Installation != "" && !validInstallation(in.Installation) {
		return DeviceAuthorization{}, &DeviceError{Code: "validation_failed"}
	}
	installation := sql.NullString{}
	if in.Installation != "" {
		installation = sql.NullString{String: s.hash("installation:" + in.Installation), Valid: true}
	}
	verification := strings.TrimRight(s.cfg.VerificationURL, "/")
	u, err := url.Parse(verification)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return DeviceAuthorization{}, errors.New("verification URL is invalid")
	}
	if err := s.checkNetwork(ctx, in.Network); err != nil {
		return DeviceAuthorization{}, err
	}
	if err := s.takeRate(ctx, "network:"+s.hash(addrlimit.Key(in.Network)), s.cfg.NetworkRequestsPerMinute); err != nil {
		return DeviceAuthorization{}, err
	}
	deviceCode := randomToken(32)
	userCode := randomUserCode()
	now := s.now()
	expires := now.Add(s.cfg.DeviceGrantLifetime)
	interval := max(1, int(s.cfg.PollInterval/time.Second))
	grantID := newID("grant")
	err = s.inTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := tx.Queries().CreateDeviceGrant(ctx, dbsqlc.CreateDeviceGrantParams{ID: grantID, ClientID: in.ClientID, ClientLabel: in.ClientLabel, DeviceType: in.DeviceType, Os: strings.TrimSpace(in.OS), Scopes: normalizedScopes(in.Scopes), DeviceCodeHash: s.hash(deviceCode), UserCodeHash: s.hashUserCode(userCode), IssuedAt: now, ExpiresAt: expires, PollIntervalSeconds: int32(interval), CreatedNetworkHash: s.hash(in.Network), Enroll: in.Enroll, EnrolledMachineID: nullText(in.EnrolledMachineID), RequestedWorkspace: nullText(in.Workspace), InstallationHash: installation}); err != nil {
			return err
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorType: audit.ActorSystem, EventType: "device_sign_in.requested", ResourceType: "device_grant", ResourceID: grantID, IdempotencyKey: "device_sign_in.requested:" + grantID, Metadata: map[string]any{"client_id": in.ClientID, "device_type": in.DeviceType}})
	})
	if err != nil {
		return DeviceAuthorization{}, fmt.Errorf("create device grant: %w", err)
	}
	serverdiagnostics.DeviceRequested()
	q := u.Query()
	q.Set("code", userCode)
	u.RawQuery = q.Encode()
	return DeviceAuthorization{DeviceCode: deviceCode, UserCode: userCode, VerificationURI: verification, VerificationURIComplete: u.String(), ExpiresIn: int(s.cfg.DeviceGrantLifetime / time.Second), Interval: interval}, nil
}

func (s *DeviceService) Poll(ctx context.Context, in DeviceTokenInput) (TokenSet, error) {
	if in.ClientID != s.cfg.ClientID {
		return TokenSet{}, &DeviceError{Code: "invalid_client"}
	}
	if err := s.checkNetwork(ctx, in.Network); err != nil {
		return TokenSet{}, err
	}
	if strings.TrimSpace(in.DeviceCode) == "" {
		return TokenSet{}, &DeviceError{Code: "invalid_grant"}
	}
	if s.authorizationEncryptionKey == "" {
		return TokenSet{}, errors.New("device authorization recovery is not configured")
	}
	if err := s.takeRate(ctx, "network:"+s.hash(addrlimit.Key(in.Network)), s.cfg.NetworkRequestsPerMinute); err != nil {
		return TokenSet{}, err
	}
	if err := s.takeRate(ctx, "grant:"+s.hash(in.DeviceCode), s.cfg.GrantPollsPerMinute); err != nil {
		return TokenSet{}, err
	}
	if _, err := s.db.SQL().ExecContext(ctx, `DELETE FROM paperboat.device_token_redemptions WHERE grant_id IN (SELECT grant_id FROM paperboat.device_token_redemptions WHERE expires_at <= $1 ORDER BY expires_at LIMIT 100)`, s.now()); err != nil {
		return TokenSet{}, err
	}
	out, err := s.pollGrant(ctx, in, false)
	var pending *DeviceError
	if in.Wait <= 0 || !errors.As(err, &pending) || pending.Code != "authorization_pending" {
		return out, err
	}
	// The browser's approval is answered at once, as Tailscale's control holds a node's login request, instead of at
	// the next poll. The rate limits above count a held poll once; they bound how many one network can hold.
	decided, waitErr := s.waitDeviceDecision(ctx, in.DeviceCode, min(in.Wait, MaxDevicePollWait))
	if waitErr != nil {
		return TokenSet{}, waitErr
	}
	if !decided {
		return out, err
	}
	return s.pollGrant(ctx, in, true)
}

// waitDeviceDecision reports whether the grant left pending within wait. It holds no transaction or lock meanwhile.
func (s *DeviceService) waitDeviceDecision(ctx context.Context, deviceCode string, wait time.Duration) (bool, error) {
	return waitDecision(ctx, s.draining, wait, func(ctx context.Context) (pending bool, err error) {
		err = s.db.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.device_grants WHERE device_code_hash = ANY(string_to_array($1,' ')) AND state='pending')`, s.hashList(deviceCode)).Scan(&pending)
		return pending, err
	})
}

// waitDecision asks isPending until it says no (true). It gives up (false: still pending) after wait, when the server
// drains and when a read fails, since the client asks again; only the request's own end is an error.
func waitDecision(ctx context.Context, draining <-chan struct{}, wait time.Duration, isPending func(context.Context) (bool, error)) (bool, error) {
	held, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	ticker := time.NewTicker(devicePollCheck)
	defer ticker.Stop()
	for {
		select {
		case <-held.Done():
			return false, ctx.Err()
		case <-draining:
			return false, nil
		case <-ticker.C:
		}
		pending, err := isPending(held)
		if err != nil {
			return false, ctx.Err()
		}
		if !pending {
			return true, nil
		}
	}
}

// errAccountRateDue ends the first transaction of pollGrant for a grant that hands out tokens.
var errAccountRateDue = errors.New("the account's rate is not taken yet")

// pollGrant answers one poll of the grant. held is the second look of one held poll: it is not a new poll, so the
// poll interval does not refuse it.
//
// A grant that hands out tokens runs the transaction twice: the first finds it so and ends, then the rate and the
// enrollment are taken on their own connections, and the second checks the grant again and hands out the tokens. Taking them inside
// it held one connection while waiting for another. Both are safe to repeat: the enrollment is one per grant.
func (s *DeviceService) pollGrant(ctx context.Context, in DeviceTokenInput, held bool) (TokenSet, error) {
	var due dbsqlc.GetDeviceGrantForPollRow // the grant the first transaction found
	rateTaken := false
	var enrollment *DeviceEnrollment
	var out TokenSet
	var outcomeErr error
	var completionLatency int64 = -1
	poll := func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		out, outcomeErr, completionLatency = TokenSet{}, nil, -1
		q := tx.Queries()
		grant, err := q.GetDeviceGrantForPoll(ctx, s.hashList(in.DeviceCode))
		if errors.Is(err, sql.ErrNoRows) {
			return &DeviceError{Code: "invalid_grant"}
		}
		if err != nil {
			return err
		}
		if grant.ClientID != in.ClientID {
			return &DeviceError{Code: "invalid_grant"}
		}
		if !s.matchesHash(grant.DeviceCodeHash, in.DeviceCode) {
			return &DeviceError{Code: "invalid_grant"}
		}
		due = grant
		if err := s.checkSignInAddress(ctx, tx); err != nil {
			return err
		}
		now := s.now()
		if !now.Before(grant.ExpiresAt) {
			if err := q.ExpireDeviceGrant(ctx, grant.ID); err != nil {
				return err
			}
			outcomeErr = &DeviceError{Code: "expired_token"}
			return nil
		}
		switch grant.State {
		case "denied":
			outcomeErr = &DeviceError{Code: "access_denied"}
			if grant.UserID != "" {
				status, err := q.GetUserStatus(ctx, grant.UserID)
				if err != nil {
					return err
				}
				if status == StatusWaiting { // RefuseWaiting
					outcomeErr = &DeviceError{Code: "approval_pending"}
				}
			}
			return nil
		case "consumed":
			var err error
			out, err = s.recoverDeviceTokens(ctx, tx, grant.ID, grant.UserID, now, rateTaken)
			return err
		case "expired":
			return &DeviceError{Code: "invalid_grant"}
		}
		if grant.State == "approved" {
			userStatus, err := q.GetUserStatus(ctx, grant.UserID)
			if err != nil {
				return err
			}
			if userStatus != "active" {
				if err := q.DenyApprovedDeviceGrant(ctx, dbsqlc.DenyApprovedDeviceGrantParams{ID: grant.ID, DeniedAt: sql.NullTime{Time: now, Valid: true}}); err != nil {
					return err
				}
				outcomeErr = &DeviceError{Code: "access_denied"}
				return nil
			}
		}
		interval := int(grant.PollIntervalSeconds)
		if !held && now.Before(grant.NextPollAt) {
			interval += 5
			err = q.SlowDeviceGrantPoll(ctx, dbsqlc.SlowDeviceGrantPollParams{ID: grant.ID, PollIntervalSeconds: int32(interval), NextPollAt: now.Add(time.Duration(interval) * time.Second)})
			if err != nil {
				return err
			}
			outcomeErr = &DeviceError{Code: "slow_down", Interval: interval}
			return nil
		}
		err = q.AdvanceDeviceGrantPoll(ctx, dbsqlc.AdvanceDeviceGrantPollParams{ID: grant.ID, NextPollAt: now.Add(time.Duration(interval) * time.Second)})
		if err != nil {
			return err
		}
		switch grant.State {
		case "pending":
			outcomeErr = &DeviceError{Code: "authorization_pending"}
			return nil
		case "approved":
		default:
			return &DeviceError{Code: "invalid_grant"}
		}
		if !rateTaken {
			return errAccountRateDue
		}
		access, refresh := randomToken(32), randomToken(32)
		sessionID := newID("session")
		approvedAt, err := q.GetDeviceGrantApprovedAt(ctx, grant.ID)
		if err != nil {
			return err
		}
		if err = CreateClientSessionTx(ctx, tx, ByPerson(), dbsqlc.CreateClientSessionParams{ID: sessionID, UserID: grant.UserID, ClientID: grant.ClientID, ClientLabel: grant.ClientLabel, DeviceType: grant.DeviceType, Os: grant.Os, Scopes: grant.Scopes, CreatedAt: now, ApprovedAt: approvedAt.Time, InstallationHash: grant.InstallationHash}, access, refresh, s.tokenPolicy()); err != nil {
			return err
		}
		if err := s.replaceInstallationSessionsTx(ctx, tx, grant.UserID, grant.InstallationHash, sessionID); err != nil {
			return err
		}
		phoneID := ""
		if grant.DeviceType == "app" {
			if phoneID, err = signInPhoneTx(ctx, tx, grant.UserID, grant.InstallationHash.String, sessionID, grant.ClientLabel, grant.Os, now); err != nil {
				return err
			}
		}
		// A login on a paired machine is that machine's login: removing or revoking the machine ends it. A stale or
		// foreign machine id leaves it an account login, as on an unpaired computer.
		if grant.EnrolledMachineID.Valid {
			if _, err := q.BindCLIClientSessionToUserMachine(ctx, dbsqlc.BindCLIClientSessionToUserMachineParams{TargetMachineID: grant.EnrolledMachineID, TargetCLISessionID: sessionID, TargetUserID: grant.UserID}); err != nil {
				return err
			}
		}
		rows, err := q.ConsumeDeviceGrant(ctx, dbsqlc.ConsumeDeviceGrantParams{ID: grant.ID, ConsumedAt: sql.NullTime{Time: now, Valid: true}})
		if err != nil {
			return err
		}
		if rows != 1 {
			return &DeviceError{Code: "invalid_grant"}
		}
		if err := s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: grant.UserID, ActorType: audit.ActorUser, EventType: "cli.approved", ResourceType: "client_session", ResourceID: sessionID, IdempotencyKey: "cli.approved:" + sessionID, Metadata: map[string]any{"client_id": grant.ClientID}}); err != nil {
			return err
		}
		completionLatency = now.Sub(grant.IssuedAt).Milliseconds()
		if completionLatency < 0 {
			completionLatency = 0
		}
		if err := s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: grant.UserID, ActorType: audit.ActorUser, EventType: "device_sign_in.completed", ResourceType: "device_grant", ResourceID: grant.ID, IdempotencyKey: "device_sign_in.completed:" + grant.ID, Metadata: map[string]any{"client_id": grant.ClientID, "cli_client_session_id": sessionID, "latency_ms": completionLatency}}); err != nil {
			return err
		}
		out = TokenSet{AccessToken: access, RefreshToken: refresh, TokenType: "Bearer", ExpiresIn: int(s.cfg.AccessTokenLifetime / time.Second), Scope: grant.Scopes, CLIClientSessionID: sessionID, Enrollment: enrollment, MachineID: phoneID}
		encoded, err := json.Marshal(out)
		if err != nil {
			return err
		}
		defer clear(encoded)
		ciphertext, err := secrets.EncryptBytes([]byte(s.authorizationEncryptionKey), encoded)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO device_token_redemptions(grant_id,cli_client_session_id,response_ciphertext,access_expires_at,expires_at) VALUES($1,$2,$3,$4,$5)`, grant.ID, sessionID, ciphertext, now.Add(s.cfg.AccessTokenLifetime), minTime(grant.ExpiresAt, now.Add(s.cfg.AccessTokenLifetime))); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE device_grants SET cli_client_session_id=$2 WHERE id=$1`, grant.ID, sessionID)
		return err
	}
	err := s.inTx(ctx, poll)
	if errors.Is(err, errAccountRateDue) {
		if err := s.takeRate(ctx, "account:"+due.UserID, s.cfg.AccountActionsPerMinute); err != nil {
			return TokenSet{}, err
		}
		rateTaken = true
		if due.State == "approved" && due.Enroll {
			if s.enroller == nil {
				return TokenSet{}, errors.New("device enrollment is not configured")
			}
			issued, err := s.enroller.IssueEnrollment(ctx, due.UserID, due.ID, due.WorkspaceTeamID.String)
			if err != nil {
				return TokenSet{}, fmt.Errorf("issue device enrollment: %w", err)
			}
			enrollment = &issued
		}
		err = s.inTx(ctx, poll)
	}
	if err != nil {
		return TokenSet{}, err
	}
	if completionLatency >= 0 {
		serverdiagnostics.DeviceCompleted(completionLatency)
	}
	return out, outcomeErr
}

func (s *DeviceService) Request(ctx context.Context, userCode string) (DeviceRequest, error) {
	row, err := s.db.Queries().GetDeviceGrantRequest(ctx, s.userCodeHashList(userCode))
	out := DeviceRequest{ClientLabel: row.ClientLabel, DeviceType: row.DeviceType, OS: row.Os, IssuedAt: row.IssuedAt, ExpiresAt: row.ExpiresAt, State: row.State, Enroll: row.Enroll, RequestedWorkspace: row.RequestedWorkspace.String, EnrolledMachineID: row.EnrolledMachineID.String}
	if row.Enroll && (row.State == "approved" || row.State == "consumed") {
		out.WorkspaceID = "personal"
		if row.WorkspaceTeamID.Valid {
			out.WorkspaceID = row.WorkspaceTeamID.String
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return out, &DeviceError{Code: "device_request_not_found"}
	}
	if err != nil {
		return out, err
	}
	if !s.matchesHash(row.UserCodeHash, "user-code:"+normalizeUserCode(userCode)) {
		return out, &DeviceError{Code: "invalid_grant"}
	}
	out.Scopes = strings.Fields(row.Scopes)
	normalized := normalizeUserCode(userCode)
	if len(normalized) == 8 {
		out.UserCode = normalized[:4] + "-" + normalized[4:]
	}
	if !s.now().Before(out.ExpiresAt) && (out.State == "pending" || out.State == "approved") {
		out.State = "expired"
	}
	return out, nil
}

// EnrolledMachine describes the machine a re-login says it already is, when it belongs to the account.
func (s *DeviceService) EnrolledMachine(ctx context.Context, userID, machineID string) (EnrolledMachine, bool, error) {
	if s.enroller == nil || machineID == "" {
		return EnrolledMachine{}, false, nil
	}
	return s.enroller.EnrolledMachine(ctx, userID, machineID)
}

func (s *DeviceService) RateAccount(ctx context.Context, userID string) error {
	return s.takeRate(ctx, "account:"+userID, s.cfg.AccountActionsPerMinute)
}

// Decide records the account owner's answer. For a device that is joining (Enroll) an approval
// must name the destination workspace: "personal" or a team the account may add machines to.
func (s *DeviceService) Decide(ctx context.Context, userCode, userID string, approve bool, workspaceID string) (DeviceRequest, error) {
	if err := s.takeRate(ctx, "account:"+userID, s.cfg.AccountActionsPerMinute); err != nil {
		return DeviceRequest{}, err
	}
	var outcomeErr error
	err := s.inTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		outcomeErr = nil
		q := tx.Queries()
		grant, err := q.GetDeviceGrantForDecision(ctx, s.userCodeHashList(userCode))
		if errors.Is(err, sql.ErrNoRows) {
			return &DeviceError{Code: "device_request_not_found"}
		}
		if err != nil {
			return err
		}
		if !s.matchesHash(grant.UserCodeHash, "user-code:"+normalizeUserCode(userCode)) {
			return &DeviceError{Code: "invalid_grant"}
		}
		if !s.now().Before(grant.ExpiresAt) {
			if err := q.ExpireDeviceGrantWithoutVersion(ctx, grant.ID); err != nil {
				return err
			}
			outcomeErr = &DeviceError{Code: "device_request_expired"}
			return nil
		}
		wanted := "denied"
		if approve {
			wanted = "approved"
		}
		var teamID sql.NullString
		if approve && grant.State == "pending" {
			if err = s.checkSignInAddress(ctx, tx); err != nil {
				return err
			}
			if teamID, err = s.approvedWorkspace(ctx, tx, grant.Enroll, userID, workspaceID); err != nil {
				return err
			}
		}
		if grant.State == wanted && grant.UserID == userID {
			return nil
		}
		if grant.State == "consumed" {
			return &DeviceError{Code: "device_request_consumed"}
		}
		if grant.State != "pending" {
			return &DeviceError{Code: "device_request_not_pending"}
		}
		now := s.now()
		if approve {
			err = q.ApproveDeviceGrant(ctx, dbsqlc.ApproveDeviceGrantParams{ID: grant.ID, UserID: sql.NullString{String: userID, Valid: true}, ApprovedAt: sql.NullTime{Time: now, Valid: true}, WorkspaceTeamID: teamID})
		} else {
			err = q.DenyDeviceGrant(ctx, dbsqlc.DenyDeviceGrantParams{ID: grant.ID, UserID: sql.NullString{String: userID, Valid: true}, DeniedAt: sql.NullTime{Time: now, Valid: true}})
		}
		if err != nil {
			return err
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "device_sign_in." + wanted, ResourceType: "device_grant", ResourceID: grant.ID, IdempotencyKey: "device_sign_in." + wanted + ":" + grant.ID, Metadata: map[string]any{"client_id": grant.ClientID}})
	})
	if err != nil {
		return DeviceRequest{}, err
	}
	if outcomeErr != nil {
		return DeviceRequest{}, outcomeErr
	}
	return s.Request(ctx, userCode)
}

// RefuseWaiting ends the request with this code because the person who just proved who they are, in the browser it opened, waits for
// an admin: pb or the app stops at once and says so (pollGrant). A code that is wrong, over or decided changes nothing.
func (s *DeviceService) RefuseWaiting(ctx context.Context, userCode, userID string) error {
	return s.inTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		grant, err := tx.Queries().GetDeviceGrantForDecision(ctx, s.userCodeHashList(userCode))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		now := s.now()
		if grant.State != "pending" || !now.Before(grant.ExpiresAt) || !s.matchesHash(grant.UserCodeHash, "user-code:"+normalizeUserCode(userCode)) {
			return nil
		}
		tag, err := tx.Exec(ctx, `UPDATE device_grants SET state='denied',user_id=$2,denied_at=$3,version=version+1 WHERE id=$1 AND EXISTS(SELECT 1 FROM users WHERE id=$2 AND status='waiting')`, grant.ID, userID, now)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "device_sign_in.denied", ResourceType: "device_grant", ResourceID: grant.ID, IdempotencyKey: "device_sign_in.denied:" + grant.ID, Metadata: map[string]any{"client_id": grant.ClientID}})
	})
}

// ConfirmFirst reports whether the account must confirm its email before it can add this computer.
func (s *DeviceService) ConfirmFirst(ctx context.Context, userID string) (bool, error) {
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return emailpolicy.ConfirmedTx(ctx, tx, userID) })
	var confirm *emailpolicy.ConfirmFirstError
	if errors.As(err, &confirm) {
		return true, nil
	}
	return false, err
}

// approvedWorkspace resolves the destination of an approval into the team to enroll into
// (invalid for Personal). A device that is not joining takes no destination.
func (s *DeviceService) approvedWorkspace(ctx context.Context, tx *db.Tx, enroll bool, userID, workspaceID string) (sql.NullString, error) {
	workspaceID = strings.TrimSpace(workspaceID)
	if !enroll {
		if workspaceID != "" {
			return sql.NullString{}, &DeviceError{Code: "validation_failed"}
		}
		return sql.NullString{}, nil
	}
	if err := emailpolicy.ConfirmedTx(ctx, tx, userID); err != nil {
		return sql.NullString{}, err
	}
	if workspaceID == "" {
		return sql.NullString{}, &DeviceError{Code: "workspace_required"}
	}
	if s.enroller == nil {
		return sql.NullString{}, errors.New("device enrollment is not configured")
	}
	if err := s.enroller.ValidateWorkspace(ctx, tx, userID, workspaceID); errors.Is(err, ErrWorkspaceForbidden) {
		return sql.NullString{}, &DeviceError{Code: "workspace_forbidden"}
	} else if err != nil {
		return sql.NullString{}, err
	}
	if workspaceID == "personal" {
		return sql.NullString{}, nil
	}
	return sql.NullString{String: workspaceID, Valid: true}, nil
}

func (s *DeviceService) Authenticate(ctx context.Context, token string) (ClientPrincipal, error) {
	row, err := s.db.Queries().AuthenticateClientAccessToken(ctx, dbsqlc.AuthenticateClientAccessTokenParams{TokenHashes: s.hashList(token), Now: s.now()})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ClientPrincipal{}, ErrUnauthenticated
		}
		return ClientPrincipal{}, fmt.Errorf("authenticate client access token: %w", err)
	}
	permissions, err := ParseTokenPermissions(row.ApiTokenPermissions)
	if err != nil {
		return ClientPrincipal{}, fmt.Errorf("stored api token permissions: %w", err)
	}
	p := ClientPrincipal{SessionID: row.ID, APITokenPermissions: permissions, APITokenID: row.ApiTokenID, APITokenScoped: row.ApiTokenScoped, APITokenTeamID: row.ApiTokenTeamID, RecipeID: row.RecipeID, RecipeTeamID: row.RecipeTeamID, MachineID: row.UserMachineID, Scopes: strings.Fields(row.Scopes), User: User{ID: row.UserID, ProviderSubject: row.WorkosSubject, PrimaryEmail: row.PrimaryEmail, DisplayName: row.DisplayName, Status: row.Status, Role: Role(row.Role), CreatedAt: row.CreatedAt}}
	touchInterval := int32(s.cfg.ClientSessionTouchInterval / time.Second)
	if touchInterval < 1 {
		touchInterval = 1
	}
	if err := s.db.Queries().TouchClientSession(ctx, dbsqlc.TouchClientSessionParams{ID: p.SessionID, LastUsedAt: sql.NullTime{Time: s.now(), Valid: true}, TouchIntervalSeconds: touchInterval}); err != nil {
		supportreport.CaptureFromContext(ctx, "paperboat-server", "http_auth", "service_error", "auth_session_touch_failed", err)
	}
	return p, nil
}

func (s *DeviceService) Refresh(ctx context.Context, token, attemptID string) (TokenSet, error) {
	if !validRefreshAttemptID(attemptID) {
		return TokenSet{}, &DeviceError{Code: "validation_failed"}
	}
	if s.authorizationEncryptionKey == "" {
		return TokenSet{}, errors.New("refresh recovery is not configured")
	}
	if err := s.takeRate(ctx, "refresh:"+s.hash(token), s.cfg.GrantPollsPerMinute); err != nil {
		return TokenSet{}, err
	}
	if _, err := s.db.SQL().ExecContext(ctx, `DELETE FROM paperboat.client_refresh_redemptions WHERE token_hash IN (SELECT token_hash FROM paperboat.client_refresh_redemptions WHERE expires_at <= $1 ORDER BY expires_at LIMIT 100)`, s.now()); err != nil {
		return TokenSet{}, err
	}
	var out TokenSet
	var ended bool // the session is over: refused after its end is stored
	err := s.inTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		out, ended = TokenSet{}, false
		q := tx.Queries()
		stored, err := q.GetClientRefreshTokenForUpdate(ctx, s.hashList(token))
		if errors.Is(err, sql.ErrNoRows) {
			// A revoked session is told it is final (invalid_grant, RFC 6749 5.2), so the client signs out at once
			// instead of after its 2-minute confirmation of a bare 401, which a server swap can also answer.
			if ended, endedErr := sessionRevokedTx(ctx, tx, s.hashList(token)); endedErr != nil {
				return endedErr
			} else if ended {
				return &DeviceError{Code: "invalid_grant"}
			}
			return ErrUnauthenticated
		}
		if err != nil {
			return err
		}
		if !s.matchesHash(stored.TokenHash, token) {
			return ErrUnauthenticated
		}
		if !s.now().Before(stored.ExpiresAt) {
			return ErrUnauthenticated
		}
		if stored.State != "active" {
			var matched bool
			if stored.State == "rotated" {
				out, matched, err = s.recoverRefreshTokens(ctx, tx, stored.TokenHash, stored.CLIClientSessionID, attemptID)
			}
			if err != nil || matched {
				return err
			}
			ended = true
			return s.revokeTx(ctx, tx, stored.CLIClientSessionID, "refresh_replay")
		}
		if !s.now().Before(stored.ExpiresAt) {
			return ErrUnauthenticated
		}
		if over, err := s.signInOverTx(ctx, tx, stored.CLIClientSessionID); err != nil || over {
			ended = over
			return err
		}
		now := s.now()
		access, refresh := randomToken(32), randomToken(32)
		if err = q.MarkClientRefreshTokenRotated(ctx, dbsqlc.MarkClientRefreshTokenRotatedParams{TokenHash: stored.TokenHash, RotatedAt: sql.NullTime{Time: now, Valid: true}}); err != nil {
			return err
		}
		if err = IssueClientTokensTx(ctx, tx, stored.CLIClientSessionID, access, refresh, now, s.tokenPolicy()); err != nil {
			return err
		}
		out = TokenSet{AccessToken: access, RefreshToken: refresh, TokenType: "Bearer", ExpiresIn: int(s.cfg.AccessTokenLifetime / time.Second), Scope: stored.Scopes, CLIClientSessionID: stored.CLIClientSessionID}
		return s.storeRefreshTokens(ctx, tx, stored.TokenHash, attemptID, out, now, minTime(stored.ExpiresAt, now.Add(s.cfg.RefreshTokenLifetime)))
	})
	if err != nil {
		return TokenSet{}, err
	}
	if ended {
		return TokenSet{}, ErrUnauthenticated
	}
	return out, nil
}

func (s *DeviceService) RevokeToken(ctx context.Context, token, reason string) error {
	var sid string
	err := s.inTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		sid, err = tx.Queries().FindClientSessionByToken(ctx, s.hashList(token))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnauthenticated
		}
		if err != nil {
			return err
		}
		return s.revokeTx(ctx, tx, sid, reason)
	})
	return err
}

func (s *DeviceService) revokeTx(ctx context.Context, tx *db.Tx, sid, reason string) error {
	now := s.now()
	q := tx.Queries()
	identity, err := q.GetClientSessionIdentity(ctx, sid)
	if err != nil {
		return err
	}
	err = q.RevokeClientSession(ctx, dbsqlc.RevokeClientSessionParams{ID: sid, RevokedAt: sql.NullTime{Time: now, Valid: true}, RevocationReason: sql.NullString{String: reason, Valid: true}})
	if err != nil {
		return err
	}
	err = q.RevokeClientAccessTokens(ctx, dbsqlc.RevokeClientAccessTokensParams{CLIClientSessionID: sid, RevokedAt: sql.NullTime{Time: now, Valid: true}})
	if err != nil {
		return err
	}
	err = q.RevokeClientRefreshTokens(ctx, dbsqlc.RevokeClientRefreshTokensParams{CLIClientSessionID: sid, RevokedAt: sql.NullTime{Time: now, Valid: true}})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM client_refresh_redemptions WHERE cli_client_session_id=$1`, sid); err != nil {
		return err
	}
	if reason == "user_revoked" || reason == "user_revoked_others" {
		// Removed, not signed out: what waits for the phone goes with it.
		if _, err := tx.Exec(ctx, `DELETE FROM phone_deliveries WHERE phone_id IN (SELECT id FROM phones WHERE session_id=$1)`, sid); err != nil {
			return err
		}
	}
	// A signed-out phone leaves the account's machine list.
	if _, err := tx.Exec(ctx, `SELECT paperboat.publish_account_topic(ARRAY[user_id],'inventory') FROM phones WHERE session_id=$1`, sid); err != nil {
		return err
	}
	if _, err = q.ExpireAuthenticatedMachineInstallationPairingsForCLISession(ctx, dbsqlc.ExpireAuthenticatedMachineInstallationPairingsForCLISessionParams{Now: now, CLIClientSessionID: sql.NullString{String: sid, Valid: true}}); err != nil {
		return err
	}
	// One action is one line: signing out everywhere else writes one for all, a new sign-in of an installation has its own.
	if reason == "user_revoked_others" || reason == "replaced" {
		return nil
	}
	return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: identity.UserID, ActorType: audit.ActorUser, EventType: "cli.signed_out", ResourceType: "client_session", ResourceID: sid, IdempotencyKey: "cli.signed_out:" + sid, Metadata: map[string]any{"client_id": identity.ClientID, "reason": reason}})
}

func (s *DeviceService) RevokeClient(ctx context.Context, userID, sid, reason string) error {
	err := s.inTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		owner, err := tx.Queries().GetClientSessionOwnerForUpdate(ctx, sid)
		if err != nil {
			return err
		}
		if owner != userID {
			return sql.ErrNoRows
		}
		return s.revokeTx(ctx, tx, sid, reason)
	})
	return err
}

// RevokeOtherClients signs out every listed session of the account but keep (the caller's own, "" from a browser)
// and paired machines' logins, which end with their machine.
func (s *DeviceService) RevokeOtherClients(ctx context.Context, userID, keep string) (int, error) {
	revoked := 0
	err := s.inTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		revoked = 0
		ids, err := tx.Queries().ListOtherSignedInClientSessions(ctx, dbsqlc.ListOtherSignedInClientSessionsParams{UserID: userID, KeepID: keep})
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := s.revokeTx(ctx, tx, id, "user_revoked_others"); err != nil {
				return err
			}
			revoked++
		}
		if revoked == 0 {
			return nil
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "user.signed_out_elsewhere",
			ResourceType: "user", ResourceID: userID, Metadata: map[string]any{"count": revoked}})
	})
	return revoked, err
}

// replaceInstallationSessionsTx revokes the installation's older sessions once its new one exists.
func (s *DeviceService) replaceInstallationSessionsTx(ctx context.Context, tx *db.Tx, userID string, installation sql.NullString, keep string) error {
	if !installation.Valid {
		return nil
	}
	ids, err := tx.Queries().ListReplacedClientSessions(ctx, dbsqlc.ListReplacedClientSessionsParams{UserID: userID, InstallationHash: installation, KeepID: keep})
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.revokeTx(ctx, tx, id, "replaced"); err != nil {
			return err
		}
	}
	return nil
}

// signInPhoneTx gives the installation's phone its new sign-in and returns the phone's machine id: the one this account
// already has for the installation, else a new one. A name given to it later stays, unless the person typed another one
// at this sign-in than at the last.
func signInPhoneTx(ctx context.Context, tx *db.Tx, userID, installationHash, sessionID, label, os string, now time.Time) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO phones(id,user_id,installation_hash,session_id,name,os,created_at) VALUES($1,$2,$3,$4,$5,$6,$7)
 ON CONFLICT (user_id,installation_hash) DO UPDATE SET session_id=excluded.session_id,os=excluded.os,presence_server=NULL,seen_at=NULL,
  name=CASE WHEN EXISTS(SELECT 1 FROM cli_client_sessions last WHERE last.id=phones.session_id AND last.client_label<>excluded.name) THEN excluded.name ELSE phones.name END
 RETURNING id`, newID("machine"), userID, installationHash, sessionID, label, os, now).Scan(&id)
	if err != nil {
		return "", err
	}
	return id, machineevents.PublishAccount(ctx, tx, userID, machineevents.TopicInventory)
}

// validInstallation: 16 to 64 characters of [A-Za-z0-9_-], as clients mint it (random, base64url).
func validInstallation(id string) bool {
	if len(id) < 16 || len(id) > 64 {
		return false
	}
	return strings.IndexFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	}) < 0
}

func (s *DeviceService) ListClients(ctx context.Context, userID, state, current string, limit, offset int) (ClientSessionPage, error) {
	if limit < 1 || limit > 200 || offset < 0 {
		return ClientSessionPage{}, &DeviceError{Code: "validation_failed"}
	}
	if state != "" && state != "active" && state != "revoked" {
		return ClientSessionPage{}, &DeviceError{Code: "validation_failed"}
	}
	var page ClientSessionPage
	page.Limit = limit
	page.Offset = offset
	q := s.db.Queries()
	total, err := q.CountClientSessions(ctx, dbsqlc.CountClientSessionsParams{UserID: userID, StateFilter: state})
	if err != nil {
		return page, err
	}
	page.Total = int(total)
	rows, err := q.ListClientSessions(ctx, dbsqlc.ListClientSessionsParams{UserID: userID, StateFilter: state, RowLimit: int32(limit), RowOffset: int32(offset)})
	if err != nil {
		return page, err
	}
	for _, row := range rows {
		item := ClientSession{ID: row.ID, ClientID: row.ClientID, ClientLabel: row.ClientLabel, MachineID: row.MachineID, DeviceType: row.DeviceType, OS: row.Os, Scopes: strings.Fields(row.Scopes), State: row.State, CreatedAt: row.CreatedAt, ApprovedAt: row.ApprovedAt, LastUsedAt: nullTimePointer(row.LastUsedAt), RevokedAt: nullTimePointer(row.RevokedAt), RevocationReason: nullStringPointer(row.RevocationReason)}
		item.Current = item.ID == current
		page.Items = append(page.Items, item)
	}
	if offset+len(page.Items) < page.Total {
		next := offset + len(page.Items)
		page.NextOffset = &next
	}
	return page, nil
}

func (s *DeviceService) takeRate(ctx context.Context, key string, limit int) error {
	window := s.now().Truncate(time.Minute)
	count, err := s.db.Queries().TakeAuthRateLimit(ctx, dbsqlc.TakeAuthRateLimitParams{BucketKey: key, RateWindow: window, Cutoff: window.Add(-time.Minute)})
	if err != nil {
		return err
	}
	if int(count) > limit {
		return &DeviceError{Code: "rate_limited", RetryAfter: max(1, int(time.Until(window.Add(time.Minute))/time.Second))}
	}
	return nil
}

func nullTimePointer(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	return &value.Time
}

func nullStringPointer(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	return &value.String
}

func (s *DeviceService) inTx(ctx context.Context, fn func(context.Context, *db.Tx) error) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		lastErr = s.db.InTx(ctx, fn)
		var pgErr *pgconn.PgError
		if !errors.As(lastErr, &pgErr) || pgErr.Code != "40001" {
			return lastErr
		}
	}
	return fmt.Errorf("authorization transaction retry limit exceeded: %w", lastErr)
}
func (s *DeviceService) hash(v string) string {
	if len(s.keys) == 0 {
		panic("device hash keys are not configured")
	}
	return hashWithKey(s.keys[0], v)
}
func hashWithKey(key []byte, v string) string {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write([]byte(v))
	return hex.EncodeToString(m.Sum(nil))
}
func (s *DeviceService) hashList(v string) string {
	hashes := make([]string, 0, len(s.keys))
	for _, key := range s.keys {
		hashes = append(hashes, hashWithKey(key, v))
	}
	return strings.Join(hashes, " ")
}
func (s *DeviceService) matchesHash(stored, v string) bool {
	matched := false
	for _, key := range s.keys {
		if hmac.Equal([]byte(stored), []byte(hashWithKey(key, v))) {
			matched = true
		}
	}
	return matched
}
func (s *DeviceService) hashUserCode(v string) string {
	return s.hash("user-code:" + normalizeUserCode(v))
}
func (s *DeviceService) userCodeHashList(v string) string {
	return s.hashList("user-code:" + normalizeUserCode(v))
}

// appScopes: an app reads the account, its machines and their tunnels (to open them) and connects to
// machines; it never revokes other clients or manages tunnels and operations. It may send its own error
// reports (diagnostics:upload) and share files of a machine's Inbox as a link: inbox:share is accepted on POST /v1/machines/{id}/inbox/share
// only (httpapi router), where it stands for tunnels:write. Keep in step with cli api.AppScopes.
var appScopes = []string{"account:read", "machines:read", "machines:connect", "session:refresh", "tunnels:read", "inbox:share", "diagnostics:upload"}

// requestableScopes is the exact scope set a device type must ask for. inbox:share is a narrowing of tunnels:write,
// so an app may hold it wherever tunnels:write is allowed; it is not in the configured list, which desktop clients
// must request exactly.
func requestableScopes(deviceType string, allowed []string) []string {
	if deviceType != "app" {
		return allowed
	}
	return slices.DeleteFunc(slices.Clone(appScopes), func(v string) bool {
		if v == "inbox:share" {
			v = "tunnels:write"
		}
		return !slices.Contains(allowed, v)
	})
}

func exactScopes(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	seen := map[string]bool{}
	for _, v := range got {
		if seen[v] || !slices.Contains(want, v) {
			return false
		}
		seen[v] = true
	}
	return true
}
func normalizedScopes(scopes []string) string {
	out := append([]string(nil), scopes...)
	slices.Sort(out)
	return strings.Join(out, " ")
}
func normalizeUserCode(v string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(v), "-", ""))
}
func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
func randomUserCode() string {
	const alphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	b := make([]byte, 8)
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = alphabet[int(raw[i])%len(alphabet)]
	}
	return string(b[:4]) + "-" + string(b[4:])
}

func nullText(value string) sql.NullString { return sql.NullString{String: value, Valid: value != ""} }

// sessionRevokedTx reports a refresh token whose session was revoked, or whose recipe was: neither comes back.
func sessionRevokedTx(ctx context.Context, tx *db.Tx, hashes string) (bool, error) {
	var ended bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cli_refresh_tokens rt JOIN cli_client_sessions cs ON cs.id=rt.cli_client_session_id
LEFT JOIN recipes r ON r.id=cs.recipe_id
WHERE rt.token_hash = ANY(string_to_array($1,' ')) AND (cs.state = 'revoked' OR r.revoked_at IS NOT NULL))`, hashes).Scan(&ended)
	return ended, err
}
