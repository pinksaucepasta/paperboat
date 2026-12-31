package teaminbox

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	"regexp"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	serverconfig "github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

const (
	// MaximumRequestBytes bounds a create body: a base64 sealed manifest (storedfiles.MaxSealedManifestBytes), its key
	// sealed to two machines (storedfiles.MaxSealedKeyBytes) and the ids.
	MaximumRequestBytes = 40 << 10
	MaximumLifetime     = 24 * time.Hour
)

var safeID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,255}$`)

var (
	ErrInvalid   = errors.New("invalid team inbox request")
	ErrForbidden = errors.New("team inbox request is forbidden")
	ErrNotFound  = errors.New("team inbox request was not found")
	ErrConflict  = errors.New("team inbox request changed")
	// ErrRestart: the server's storage changed during the upload, which starts again at its first part.
	ErrRestart  = errors.New("the file storage changed during the upload")
	ErrPending  = errors.New("team inbox request awaits recipient approval")
	ErrDeclined = errors.New("team inbox request was declined")
	ErrExpired  = errors.New("team inbox request expired")
	ErrRevoked  = errors.New("team inbox authorization was revoked")
	ErrLimit    = errors.New("too many pending team inbox requests")
	ErrOffline  = errors.New("team inbox recipient is offline")
	// ErrNoKey: files cannot wait for the machine yet, it has not registered the key they are sealed for.
	ErrNoKey = errors.New("team inbox recipient's machine has no key")
	// ErrNoStorage is ErrOffline for a teammate's machine whose team has no storage to keep the files in.
	ErrNoStorage = fmt.Errorf("%w and its team has no storage", ErrOffline)
	// ErrHoldRefused is ErrOffline where the team's policy (hold_files) lets no machine keep the files meanwhile.
	ErrHoldRefused = fmt.Errorf("%w and the team's policy does not let this machine hold its files", ErrOffline)
	// ErrHolder: the machine named to keep the files cannot (Holders).
	ErrHolder = errors.New("that machine cannot hold files for the team inbox recipient")
	// ErrSendModeChanged: a send to a teammate came without its sealed list, or one to an own machine with it. The
	// sender asks SendMode again and retries.
	ErrSendModeChanged = errors.New("team inbox send mode changed")
)

func noRows(err error) bool { return errors.Is(err, sql.ErrNoRows) || errors.Is(err, pgx.ErrNoRows) }

type RequestInput struct {
	RequestID            string
	OperationID          string
	SenderAccount        string
	SourceMachineID      string
	DestinationMachineID string
	BatchID              string
	// File names, sizes and hashes stay with the sender and the recipient. The server gets the number of files and their
	// total size, and for a teammate the sealed list, its key sealed to the two machines that may open it (SealedKeys).
	SealedManifest []byte
	SealedKeys     map[string][]byte
	WriterPublic   []byte
	FileCount      int
	TotalBytes     int64
	ExpiresAt      time.Time
	// HolderMachineID is the machine that keeps the files when the destination is offline and no storage does; "" is
	// the sending machine.
	HolderMachineID string
}

type Request struct {
	Stored bool `json:"stored"`
	// HeldMachineID is the machine that keeps a stored send's sealed parts; "" where a bucket does.
	HeldMachineID   string `json:"held_machine_id,omitempty"`
	HeldMachineName string `json:"held_machine_name,omitempty"`
	// Waiting is why a held send has not arrived (heldWaiting); "" when it is over.
	Waiting                string `json:"waiting,omitempty"`
	StoredUploaded         bool   `json:"stored_uploaded"`
	RequestID              string `json:"request_id"`
	TeamID                 string `json:"team_id"`
	SenderAccount          string `json:"sender_account"`
	SenderName             string `json:"sender_name"`
	RecipientAccount       string `json:"recipient_account"`
	SourceMachineID        string `json:"source_machine_id"`
	SourceMachineName      string `json:"source_machine_name"`
	DestinationMachineID   string `json:"destination_machine_id"`
	DestinationMachineName string `json:"destination_machine_name"`
	BatchID                string `json:"batch_id"`
	ManifestDigest         string `json:"manifest_digest"`
	// The sender-sealed file list; absent for an own machine.
	SealedManifest      []byte    `json:"sealed_manifest,omitempty"`
	FileCount           int       `json:"file_count"`
	Status              string    `json:"status"`
	DecisionGeneration  uint64    `json:"decision_generation"`
	ExpiresAt           time.Time `json:"expires_at"`
	ReceiptNotification string    `json:"receipt_notification,omitempty"`
	// Transfer progress the sender reports (progress.go); TotalBytes is the declared total.
	TransferMode   string `json:"transfer_mode,omitempty"`
	TransferState  string `json:"transfer_state,omitempty"`
	PauseReason    string `json:"pause_reason,omitempty"`
	TotalBytes     int64  `json:"total_bytes"`
	CommittedBytes int64  `json:"committed_bytes"`
}

type Page struct {
	Requests []Request `json:"requests"`
}

type Service struct {
	buckets     Buckets
	transfer    serverconfig.FileTransferPolicy
	db          *db.DB
	now         func() time.Time
	vaultIssuer string
	// sharingKeys reads account vault sharing keys; tests replace it instead of building signed vaults.
	sharingKeys func(context.Context, *db.Tx, []string) (map[string][]byte, error)
}

type Policy struct {
	Acceptance   string `json:"acceptance"`
	ReceiptEmail bool   `json:"receipt_email"`
	Generation   uint64 `json:"generation"`
}

func New(store *db.DB, transfer serverconfig.FileTransferPolicy) (*Service, error) {
	if store == nil || transfer.MaxBatchFiles < 1 {
		return nil, ErrInvalid
	}
	s := &Service{db: store, transfer: transfer, now: func() time.Time { return time.Now().UTC() }}
	s.sharingKeys = s.vaultSharingKeys
	return s, nil
}

func (s *Service) SetPolicy(ctx context.Context, account string, policy Policy, expected uint64) (Policy, error) {
	if !safeID.MatchString(account) || policy.Acceptance != "manual" && policy.Acceptance != "automatic" {
		return Policy{}, ErrInvalid
	}
	var out Policy
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		// An account without a stored row is projected as generation 1 by Policy.
		// Accept that generation on first write, and fence every later update.
		if expected == 0 {
			expected = 1
		}
		var before string
		if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT acceptance FROM team_inbox_policies WHERE account_id=$1),'manual')`, account).Scan(&before); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `INSERT INTO team_inbox_policies(account_id,acceptance,receipt_email,generation,updated_at)
			VALUES($1,$2,$3,1,$4)
			ON CONFLICT(account_id) DO UPDATE SET acceptance=EXCLUDED.acceptance,receipt_email=EXCLUDED.receipt_email,generation=team_inbox_policies.generation+1,updated_at=EXCLUDED.updated_at
			WHERE team_inbox_policies.generation=$5
			RETURNING acceptance,receipt_email,generation`, account, policy.Acceptance, policy.ReceiptEmail, s.now().UTC(), expected).Scan(&out.Acceptance, &out.ReceiptEmail, &out.Generation)
		if noRows(err) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE team_inbox_requests SET status='pending',decision_kind='manual',decision_generation=decision_generation+1,decided_at=NULL,updated_at=$2 WHERE recipient_account=$1 AND status='approved' AND decision_kind='automatic'`, account, s.now().UTC()); err != nil {
			return err
		}
		if before != out.Acceptance {
			return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: account, ActorType: audit.ActorUser, EventType: "inbox.acceptance_changed",
				ResourceType: "user", ResourceID: account, Changes: []audit.Change{{Field: "acceptance", Before: before, After: out.Acceptance}}})
		}
		return nil
	})
	return out, err
}

func (s *Service) Policy(ctx context.Context, account string) (Policy, error) {
	if !safeID.MatchString(account) {
		return Policy{}, ErrInvalid
	}
	var out Policy
	err := s.db.SQL().QueryRowContext(ctx, `SELECT acceptance,receipt_email,generation FROM paperboat.team_inbox_policies WHERE account_id=$1`, account).Scan(&out.Acceptance, &out.ReceiptEmail, &out.Generation)
	if noRows(err) {
		return Policy{Acceptance: "manual", Generation: 1}, nil
	}
	return out, err
}

// effectiveStatus reports a pending request past its expiry as expired without writing: reads never mutate. The stored
// status changes when someone decides the request, and retention deletes it long after.
const effectiveStatus = `(CASE WHEN r.status='pending' AND r.expires_at<=now() THEN 'expired' ELSE r.status END)`

// RecipientSSODue is whether account $1 got request r as a member of its team and lacks the team's SSO sign-in. A sender is asked
// when they send; one's own files and a former member's history have no team to ask.
const RecipientSSODue = `(r.recipient_account=$1 AND r.sender_account<>$1 AND NOT paperboat.team_member_sso_ok(r.team_id,$1)
 AND EXISTS(SELECT 1 FROM paperboat.team_members me WHERE me.team_id=r.team_id AND me.account_id=$1 AND me.active))`

// requestTeamTx is whether account is still in request r's team, which is neither suspended nor deleted (live), and
// teams.ErrSSORequired while a member's SSO sign-in for it is due. sso is teams.SSOGuardTx, or ssoCheckTx where nothing
// may be written. Files to one's own personal machine have no team.
func requestTeamTx(ctx context.Context, tx *db.Tx, r Request, account string, sso func(context.Context, *db.Tx, string, string) error) (live bool, err error) {
	if recording.IsPersonalScope(r.TeamID) {
		return true, nil
	}
	err = tx.QueryRow(ctx, `SELECT t.deleted_at IS NULL AND NOT t.suspended FROM team_members m JOIN teams t ON t.team_id=m.team_id WHERE m.team_id=$1 AND m.account_id=$2 AND m.active`, r.TeamID, account).Scan(&live)
	if noRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return live, sso(ctx, tx, r.TeamID, account)
}

func ssoCheckTx(ctx context.Context, tx *db.Tx, team, account string) error {
	_, err := teams.SSOCheckTx(ctx, tx, team, account)
	return err
}

// recipientSSOTx asks the recipient of a teammate's request for the team's SSO sign-in (teams.ErrSSORequired).
func recipientSSOTx(ctx context.Context, tx *db.Tx, r Request, account string) error {
	if r.RecipientAccount != account || r.SenderAccount == account {
		return nil
	}
	_, err := requestTeamTx(ctx, tx, r, account, teams.SSOGuardTx)
	return err
}

// partyTx lets account act on r, or see its other side, only as a member of r's live team with its SSO sign-in. To
// anybody else the request does not exist.
func partyTx(ctx context.Context, tx *db.Tx, r Request, account string, sso func(context.Context, *db.Tx, string, string) error) error {
	live, err := requestTeamTx(ctx, tx, r, account, sso)
	if !live && (err == nil || err == teams.ErrSSORequired) {
		return ErrNotFound
	}
	return err
}

func (s *Service) List(ctx context.Context, account string) (Page, error) {
	out, _, err := s.Inventory(ctx, account, "", "", "", 128, 0)
	return out, err
}

// inTransfer is what the Transfers lists show for account $1: approved files on their way, and files a machine or
// storage keeps until their computer is back (a pending one only for its sender, who can take it back).
const inTransfer = `(r.status='approved' AND (r.transfer_state IN('sending','paused') OR r.transfer_state='failed' AND r.expires_at>now())
 OR r.expires_at>now() AND r.status IN('pending','approved','consumed') AND (r.stored_prefix IS NOT NULL OR r.held_machine_id IS NOT NULL) AND (r.status<>'pending' OR r.sender_account=$1))`

// Inventory leaves out what a team's SSO sign-in is due for (RecipientSSODue), as the list of terminals does.
// state "transfer" is inTransfer.
func (s *Service) Inventory(ctx context.Context, account, q, state, owner string, limit, offset int) (Page, int, error) {
	if !safeID.MatchString(account) || limit < 1 || limit > 200 || offset < 0 {
		return Page{}, 0, ErrInvalid
	}
	predicate := ` FROM paperboat.team_inbox_requests r LEFT JOIN paperboat.team_inbox_receipt_outbox o USING(request_id) WHERE (r.sender_account=$1 OR r.recipient_account=$1)
 AND ($2='' OR position(lower($2) in lower(r.request_id||' '||r.team_id||' '||r.sender_account||' '||r.recipient_account))>0)
 AND ($3='' OR $3='transfer' AND ` + inTransfer + ` OR ` + effectiveStatus + `=$3)
 AND ($4='' OR ($4='mine' AND r.recipient_account=$1) OR ($4='shared' AND r.sender_account=$1) OR r.sender_account=$4 OR r.recipient_account=$4)
 AND (NOT $5::boolean OR r.team_id=$6) AND NOT ` + RecipientSSODue
	scope, filtered := workspace.Pinned(ctx)
	if !filtered {
		scope, filtered = workspace.FromContext(ctx)
	}
	teamFilter := scope.TeamID
	if filtered && teamFilter == "" {
		teamFilter = recording.PersonalScope(account)
	}
	args := []any{account, q, state, owner, filtered, teamFilter}
	// Count and rows must describe one inventory snapshot even while requests
	// are created or decided.
	tx, err := s.db.SQL().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return Page{}, 0, err
	}
	defer tx.Rollback()
	var total int
	if err := tx.QueryRowContext(ctx, "SELECT count(*)"+predicate, args...).Scan(&total); err != nil {
		return Page{}, 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.request_id,r.team_id,r.sender_account,`+senderName+`,r.recipient_account,r.source_machine_id,r.destination_machine_id,r.source_machine_name,r.destination_machine_name,r.batch_id,r.manifest_digest,`+manifestColumns+`,`+effectiveStatus+`,r.decision_generation,r.expires_at,coalesce(o.status,''),coalesce(r.transfer_mode,''),coalesce(r.transfer_state,''),coalesce(r.pause_reason,''),r.committed_bytes,(r.stored_prefix IS NOT NULL),`+heldColumns+`,r.stored_uploaded`+predicate+` ORDER BY r.created_at DESC,r.request_id DESC LIMIT $7 OFFSET $8`, append(args, limit, offset)...)
	if err != nil {
		return Page{}, 0, err
	}
	defer rows.Close()
	out := Page{Requests: []Request{}}
	for rows.Next() {
		var request Request
		if err = rows.Scan(&request.RequestID, &request.TeamID, &request.SenderAccount, &request.SenderName, &request.RecipientAccount, &request.SourceMachineID, &request.DestinationMachineID, &request.SourceMachineName, &request.DestinationMachineName, &request.BatchID, &request.ManifestDigest, &request.SealedManifest, &request.FileCount, &request.TotalBytes, &request.Status, &request.DecisionGeneration, &request.ExpiresAt, &request.ReceiptNotification, &request.TransferMode, &request.TransferState, &request.PauseReason, &request.CommittedBytes, &request.Stored, &request.HeldMachineID, &request.HeldMachineName, &request.Waiting, &request.StoredUploaded); err != nil {
			return Page{}, 0, err
		}
		out.Requests = append(out.Requests, request)
	}
	return out, total, rows.Err()
}

// senderName is who sends: their name, with the email address beside it when another member of the team has the same name,
// and the address alone without a name. It is empty unless sender and recipient are one person or both in the team now.
const senderName = `coalesce((SELECT CASE WHEN r.sender_account<>r.recipient_account AND (SELECT count(*) FROM paperboat.team_members tm
  WHERE tm.team_id=r.team_id AND tm.active AND tm.account_id IN (r.sender_account,r.recipient_account))<2 THEN ''
 WHEN u.display_name='' THEN u.primary_email
 WHEN EXISTS(SELECT 1 FROM paperboat.team_members tm JOIN paperboat.users other ON other.id=tm.account_id
  WHERE tm.team_id=r.team_id AND tm.active AND other.id<>u.id AND lower(other.display_name)=lower(u.display_name))
 THEN u.display_name||' ('||u.primary_email||')' ELSE u.display_name END FROM paperboat.users u WHERE u.id=r.sender_account),'')`

// manifestColumns is what the server knows of a request's files.
const manifestColumns = `r.sealed_manifest,coalesce(r.file_count,0),coalesce(r.total_bytes,0)`

func (s *Service) Get(ctx context.Context, account, requestID string) (Request, error) {
	if !safeID.MatchString(account) || !safeID.MatchString(requestID) {
		return Request{}, ErrInvalid
	}
	var out Request
	err := s.db.SQL().QueryRowContext(ctx, `SELECT r.request_id,r.team_id,r.sender_account,`+senderName+`,r.recipient_account,r.source_machine_id,r.destination_machine_id,r.source_machine_name,r.destination_machine_name,r.batch_id,r.manifest_digest,`+manifestColumns+`,`+effectiveStatus+`,r.decision_generation,r.expires_at,coalesce(o.status,''),coalesce(r.transfer_mode,''),coalesce(r.transfer_state,''),coalesce(r.pause_reason,''),r.committed_bytes,(r.stored_prefix IS NOT NULL),`+heldColumns+`,r.stored_uploaded FROM paperboat.team_inbox_requests r LEFT JOIN paperboat.team_inbox_receipt_outbox o USING(request_id) WHERE r.request_id=$1 AND (r.sender_account=$2 OR r.recipient_account=$2)`, requestID, account).Scan(&out.RequestID, &out.TeamID, &out.SenderAccount, &out.SenderName, &out.RecipientAccount, &out.SourceMachineID, &out.DestinationMachineID, &out.SourceMachineName, &out.DestinationMachineName, &out.BatchID, &out.ManifestDigest, &out.SealedManifest, &out.FileCount, &out.TotalBytes, &out.Status, &out.DecisionGeneration, &out.ExpiresAt, &out.ReceiptNotification, &out.TransferMode, &out.TransferState, &out.PauseReason, &out.CommittedBytes, &out.Stored, &out.HeldMachineID, &out.HeldMachineName, &out.Waiting, &out.StoredUploaded)
	if noRows(err) {
		return Request{}, ErrNotFound
	}
	if err == nil {
		err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return recipientSSOTx(ctx, tx, out, account) })
	}
	if err != nil {
		return Request{}, err
	}
	return out, nil
}

func (s *Service) SetSenderPolicy(ctx context.Context, recipient, sender, acceptance string) error {
	if !safeID.MatchString(recipient) || !safeID.MatchString(sender) || recipient == sender || acceptance != "manual" && acceptance != "automatic" {
		return ErrInvalid
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO team_inbox_sender_policies(recipient_account,sender_account,acceptance) VALUES($1,$2,$3) ON CONFLICT(recipient_account,sender_account) DO UPDATE SET acceptance=EXCLUDED.acceptance,generation=team_inbox_sender_policies.generation+1,updated_at=now()`, recipient, sender, acceptance); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE team_inbox_requests SET status='pending',decision_kind='manual',decision_generation=decision_generation+1,decided_at=NULL,updated_at=$3 WHERE recipient_account=$1 AND sender_account=$2 AND status='approved' AND decision_kind='automatic'`, recipient, sender, s.now().UTC())
		return err
	})
}

// listDigest checks what a send says about its files and returns the digest of the sealed list, which the sealed keys,
// the approval and the transfer credential bind; "" for an own machine, which has no list.
func listDigest(in RequestInput, transfer serverconfig.FileTransferPolicy) (string, error) {
	limit := transfer.MaxBatchFiles
	if in.SealedManifest != nil {
		limit = min(limit, storedfiles.MaxFiles)
	}
	// Sizes are bounded at the descriptor by transfer mode (Automatic), not per request.
	if in.FileCount < 1 || in.TotalBytes < 0 || in.TotalBytes > MaximumTotalBytes {
		return "", ErrInvalid
	}
	if in.FileCount > limit {
		return "", &ManifestLimitError{MaxBatchFiles: limit}
	}
	if in.SealedManifest == nil {
		if len(in.SealedKeys) > 0 || len(in.WriterPublic) > 0 {
			return "", ErrInvalid
		}
		return "", nil
	}
	if len(in.SealedManifest) <= storedfiles.SealedManifestOverhead || len(in.SealedManifest) > storedfiles.MaxSealedManifestBytes ||
		(len(in.SealedKeys) > 0) != (len(in.WriterPublic) > 0) || len(in.WriterPublic) > 0 && len(in.WriterPublic) != ed25519.PublicKeySize {
		return "", ErrInvalid
	}
	for machine, key := range in.SealedKeys {
		if machine != in.SourceMachineID && machine != in.DestinationMachineID || len(key) == 0 || len(key) > storedfiles.MaxSealedKeyBytes {
			return "", ErrInvalid
		}
	}
	digest := sha256.Sum256(in.SealedManifest)
	return hex.EncodeToString(digest[:]), nil
}

func validInput(in RequestInput, now time.Time) bool {
	for _, value := range []string{in.RequestID, in.OperationID, in.SenderAccount, in.SourceMachineID, in.DestinationMachineID, in.BatchID} {
		if !safeID.MatchString(value) {
			return false
		}
	}
	return in.ExpiresAt.After(now) && in.ExpiresAt.Sub(now) <= MaximumLifetime
}

func auditLifecycleTx(ctx context.Context, tx *db.Tx, actor string, request Request, action, operation, status string) error {
	target := request.RecipientAccount
	if actor == request.RecipientAccount {
		target = request.SenderAccount
	}
	// The generic writer normally projects the HTTP correlation ID into
	// metadata.request_id. Inbox activity owns that field for its resource ID.
	ctx = serverdiagnostics.WithRequestID(ctx, "")
	if recording.IsPersonalScope(request.TeamID) {
		metadata := map[string]any{"request_id": request.RequestID, "status": status}
		if request.SourceMachineID != "" {
			metadata["source_machine_id"] = request.SourceMachineID
		}
		if request.DestinationMachineID != "" {
			metadata["destination_machine_id"] = request.DestinationMachineID
		}
		return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: "file." + action,
			ResourceType: "personal_inbox", ResourceID: actor, IdempotencyKey: actor + ":" + operation,
			Metadata: metadata})
	}
	metadata := map[string]any{
		"request_id":     request.RequestID,
		"target_account": target,
		"status":         status,
	}
	// The team's log names only the team's machines: a member's own computer is nobody else's business.
	var source, destination bool
	if err := tx.QueryRow(ctx, `SELECT coalesce(bool_or(m.id=$2),false),coalesce(bool_or(m.id=$3),false) FROM paperboat.user_machines m
 WHERE m.id IN ($2,$3) AND (m.owner_team_id=$1 OR EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b
  WHERE b.team_id=$1 AND b.resource_kind='machine' AND b.resource_id=m.id AND b.active))`,
		request.TeamID, request.SourceMachineID, request.DestinationMachineID).Scan(&source, &destination); err != nil {
		return err
	}
	if source {
		metadata["source_machine_id"] = request.SourceMachineID
	}
	if destination {
		metadata["destination_machine_id"] = request.DestinationMachineID
	}
	return teams.AuditTx(ctx, tx, actor, request.TeamID, "file."+action, operation, metadata)
}

// inboxSourceAllowed is where a sender may send from ($1 the source endpoint, $3 the sender): their own personal
// machine, a machine of a team they are an active member of (the same rule as every descriptor's source check), or
// their own signed-in phone.
const inboxSourceAllowed = `(EXISTS(SELECT 1 FROM user_machines source WHERE source.id=$1
 AND source.revoked_at IS NULL AND source.deleted_at IS NULL AND (source.owner_team_id IS NULL AND source.user_id=$3
 OR EXISTS(SELECT 1 FROM team_members tm JOIN teams t ON t.team_id=tm.team_id
  WHERE tm.team_id=source.owner_team_id AND tm.account_id=$3 AND tm.active AND t.deleted_at IS NULL AND NOT t.suspended)))
 OR ` + appSource + `)`

// appSource is the sender's own signed-in phone as the source ($1 the source, $3 the sender).
const appSource = `EXISTS(SELECT 1 FROM phones p JOIN cli_client_sessions app ON app.id=p.session_id AND app.user_id=p.user_id WHERE p.id=$1 AND p.user_id=$3
 AND app.device_type='app' AND app.state='active' AND app.revoked_at IS NULL AND app.user_machine_id IS NULL)`

// route is where a send goes: one of the sender's own machines or a team's machine they have files on (live, no
// request), or a teammate's personal machine, where the files wait in the team's storage (storedPrefix set) unless the send can go directly now.
type route struct {
	own                          bool
	recipient, team              string
	storedPrefix                 *string
	holder                       string // the machine that keeps the files of a stored send without storage
	state                        string
	online, configured, observed bool
	noStorage                    bool // the recipient's team could connect storage and has none
	holdRefused                  bool // a machine could keep the files, but the policy does not let it
}

// receiving is whether the machine takes files right now.
func (r route) receiving() bool { return r.state == "online" && r.online && r.configured && r.observed }

// acceptanceTx is how recipient answers sender's files, and the generation of that setting.
func acceptanceTx(ctx context.Context, tx *db.Tx, recipient, sender string) (mode string, generation uint64, err error) {
	err = tx.QueryRow(ctx, `SELECT acceptance,generation FROM team_inbox_sender_policies WHERE recipient_account=$1 AND sender_account=$2`, recipient, sender).Scan(&mode, &generation)
	if noRows(err) {
		err = tx.QueryRow(ctx, `SELECT acceptance,generation FROM team_inbox_policies WHERE account_id=$1`, recipient).Scan(&mode, &generation)
	}
	if noRows(err) {
		return "manual", 1, nil
	}
	return mode, generation, err
}

// directTx is whether a send to a teammate goes to their machine without waiting in storage: the machine takes files now
// and nobody has to approve them first, or a phone sends.
func (r route) directTx(ctx context.Context, tx *db.Tx, sender, source string) (bool, error) {
	if phone, err := fromPhoneTx(ctx, tx, source); err != nil || phone {
		return phone, err
	}
	if !r.receiving() {
		return false, nil
	}
	mode, _, err := acceptanceTx(ctx, tx, r.recipient, sender)
	return mode == "automatic", err
}

// fromPhoneTx is whether source is a phone. A phone cannot send into storage.
func fromPhoneTx(ctx context.Context, tx *db.Tx, source string) (phone bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM phones WHERE id=$1)`, source).Scan(&phone)
	return phone, err
}

// routeTx is the one authorization and send-mode decision Create and SendMode share.
// Exact machine capability is checked under the same team lock used by Task 39.
func (s *Service) routeTx(ctx context.Context, tx *db.Tx, sender, source, destination, holder string) (route, error) {
	var out route
	// A scoped API token sends from the machine its session signed in on, to its creator's own machines its scope gives
	// files on. Not to a teammate: that waits in their Team Inbox, which no scope covers.
	token := auth.ScopedToken(ctx)
	if token.Valid {
		var allowed bool
		// The workspace rule of GetUserMachineForCapabilityInWorkspace, which the send itself is held to.
		if err := tx.QueryRow(ctx, `SELECT api_token_scope_allows($1,$2,'files',NULL)
 AND EXISTS(SELECT 1 FROM cli_client_sessions WHERE api_token_id=$1 AND user_machine_id=$3 AND state='active' AND revoked_at IS NULL)
 AND EXISTS(SELECT 1 FROM api_tokens t JOIN user_machines m ON m.id=$2 WHERE t.id=$1 AND CASE WHEN t.team_id IS NULL
  THEN m.owner_team_id IS NULL AND machine_capability_allowed(t.account_id,m.id,'files')
  ELSE team_machine_capability_allowed(t.account_id,t.team_id,m.id,'files') END)`, token, destination, source).Scan(&allowed); err != nil {
			return route{}, err
		}
		if !allowed {
			return route{}, auth.ErrOutsideTokenScope
		}
	}
	// An API token or recipe sends only to machines of its own workspace.
	pin, pinned := workspace.Pinned(ctx)
	if pinned {
		var here bool
		if err := tx.QueryRow(ctx, `SELECT workspace_sees_item($1,nullif($2,''),'machine',$3)`, sender, pin.TeamID, destination).Scan(&here); err != nil {
			return route{}, err
		}
		if !here {
			return route{}, ErrForbidden
		}
	}
	err := tx.QueryRow(ctx, `SELECT coalesce(destination.owner_team_id,''),destination.state,destination.online,
 destination.configured_capabilities @> ARRAY['file_receive'],destination.observed_capabilities @> ARRAY['file_receive']
 FROM user_machines destination
 WHERE destination.id=$2 AND `+inboxSourceAllowed+`
 AND (destination.owner_team_id IS NULL AND destination.user_id=$3
  OR team_machine_capability_allowed($3,destination.owner_team_id,destination.id,'files'))
 AND destination.revoked_at IS NULL AND destination.deleted_at IS NULL`, source, destination, sender).Scan(&out.team, &out.state, &out.online, &out.configured, &out.observed)
	if err == nil {
		out.own = true
		if err := s.keepOwnTx(ctx, tx, sender, source, destination, &out); err != nil {
			return route{}, err
		}
		return out, holdTx(ctx, tx, sender, source, destination, holder, &out)
	}
	if !noRows(err) {
		return route{}, err
	}
	if token.Valid {
		return route{}, auth.ErrOutsideTokenScope
	}
	err = tx.QueryRow(ctx, `SELECT destination.user_id,b.team_id,destination.state,destination.online,destination.configured_capabilities @> ARRAY['file_receive'],destination.observed_capabilities @> ARRAY['file_receive'] FROM user_machines destination JOIN team_resource_bindings b ON b.resource_kind='machine' AND b.resource_id=destination.id AND b.active JOIN team_members recipient_member ON recipient_member.team_id=b.team_id AND recipient_member.account_id=destination.user_id AND recipient_member.active WHERE destination.id=$2 AND `+inboxSourceAllowed+` AND destination.user_id<>$3 AND destination.owner_team_id IS NULL AND destination.revoked_at IS NULL AND destination.deleted_at IS NULL AND team_machine_capability_allowed($3,b.team_id,destination.id,'files') AND ($4='' OR b.team_id=$4) ORDER BY b.team_id LIMIT 1`, source, destination, sender, pin.TeamID).Scan(&out.recipient, &out.team, &out.state, &out.online, &out.configured, &out.observed)
	if noRows(err) {
		return route{}, ErrForbidden
	}
	if err != nil {
		return route{}, err
	}
	if s.buckets == nil {
		return out, holdTx(ctx, tx, sender, source, destination, holder, &out)
	}
	store, err := s.buckets.StoreFor(ctx, tx, out.team)
	if errors.Is(err, teambucket.ErrNotFound) {
		out.noStorage = true
		return out, holdTx(ctx, tx, sender, source, destination, holder, &out)
	}
	if err != nil {
		return route{}, err
	}
	direct, err := out.directTx(ctx, tx, sender, source)
	if err != nil {
		return route{}, err
	}
	if !direct {
		prefix := store.Config().Prefix
		out.storedPrefix = &prefix
	}
	return out, nil
}

// keepOwnTx turns a send to the sender's own offline computer, or to a team's, into one that waits in the storage of the
// workspace the computer belongs to (a personal workspace has storage only on a server without plans). Otherwise the
// send stays live.
func (s *Service) keepOwnTx(ctx context.Context, tx *db.Tx, sender, source, destination string, out *route) error {
	if s.buckets == nil || auth.ScopedToken(ctx).Valid || source == destination || !out.configured || out.receiving() {
		return nil
	}
	if pin, pinned := workspace.Pinned(ctx); pinned && pin.TeamID != out.team {
		return nil
	}
	if phone, err := fromPhoneTx(ctx, tx, source); err != nil || phone {
		return err
	}
	scope := cmp.Or(out.team, recording.PersonalScope(sender))
	store, err := s.buckets.StoreFor(ctx, tx, scope)
	if errors.Is(err, teambucket.ErrNotFound) || errors.Is(err, teambucket.ErrPersonal) {
		out.noStorage = out.team != ""
		return nil
	}
	if err != nil {
		return err
	}
	prefix := store.Config().Prefix
	out.own, out.recipient, out.team, out.storedPrefix = false, sender, scope, &prefix
	return nil
}

// SendMode is what a sender needs before it prepares a send: whether the machine is its own, which needs no list, else
// the keys that seal the list for the machines that may open it, by machine. One without a registered key is left out.
type SendMode struct {
	Own bool `json:"own"`
	// Stored: the files wait in storage, in the recipient's team until they are accepted, or for one's own offline machine.
	Stored   bool              `json:"stored"`
	HostKeys map[string][]byte `json:"host_keys"`
}

// SendMode authorizes exactly like Create.
func (s *Service) SendMode(ctx context.Context, sender, source, destination, holder string) (SendMode, error) {
	for _, value := range []string{sender, source, destination} {
		if !safeID.MatchString(value) {
			return SendMode{}, ErrInvalid
		}
	}
	var out SendMode
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = SendMode{HostKeys: map[string][]byte{}} // a replay starts over (InReadOnlySnapshot)
		r, err := s.routeTx(ctx, tx, sender, source, destination, holder)
		if err != nil || r.own {
			out.Own = r.own
			return err
		}
		out.Stored = r.storedPrefix != nil
		rows, err := tx.Query(ctx, `SELECT h.machine_id,h.host_public FROM environment_vault_hosts h JOIN user_machines m ON m.id=h.machine_id AND m.user_id=h.account_id
 WHERE m.id=ANY($1) AND m.installation_generation=h.installation_generation`, []string{source, destination})
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var machine string
			var public []byte
			if err := rows.Scan(&machine, &public); err != nil {
				return err
			}
			out.HostKeys[machine] = public
		}
		return rows.Err()
	})
	return out, err
}

// Create records the recipient decision before any payload stream can be opened. The server never holds a file's name,
// size or hash.
func (s *Service) Create(ctx context.Context, in RequestInput) (Request, error) {
	now := s.now().UTC()
	digest, err := listDigest(in, s.transfer)
	if err != nil {
		return Request{}, err
	}
	if !validInput(in, now) {
		return Request{}, ErrInvalid
	}
	var result Request
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		r, err := s.routeTx(ctx, tx, in.SenderAccount, in.SourceMachineID, in.DestinationMachineID, in.HolderMachineID)
		if err != nil {
			return err
		}
		if r.own != (in.SealedManifest == nil) {
			return ErrSendModeChanged
		}
		if r.own {
			if !r.receiving() {
				if r.holdRefused {
					return ErrHoldRefused
				}
				if r.configured && r.noStorage {
					return ErrNoStorage
				}
				return ErrOffline
			}
			result = Request{RequestID: in.RequestID, SenderAccount: in.SenderAccount, RecipientAccount: in.SenderAccount, SourceMachineID: in.SourceMachineID, DestinationMachineID: in.DestinationMachineID, BatchID: in.BatchID, FileCount: in.FileCount, TotalBytes: in.TotalBytes, Status: "not_required", ExpiresAt: in.ExpiresAt.UTC()}
			return nil
		}
		recipient, team, storedPrefix := r.recipient, r.team, r.storedPrefix
		if !r.configured || storedPrefix == nil && !r.receiving() {
			if r.configured && r.holdRefused {
				return ErrHoldRefused
			}
			if r.configured && r.noStorage {
				return ErrNoStorage
			}
			return ErrOffline
		}
		var sealedKeys, writer []byte
		if len(in.SealedKeys) > 0 {
			writer = in.WriterPublic
			if err := sourceWriterTx(ctx, tx, in.SourceMachineID, in.SenderAccount, in.WriterPublic); err != nil {
				return err
			}
			if sealedKeys, err = json.Marshal(in.SealedKeys); err != nil {
				return err
			}
		}
		if storedPrefix != nil {
			if recipient == in.SenderAccount || r.holder != "" {
				err = hasKeyTx(ctx, tx, recipient, in.DestinationMachineID) // no other machine can get them
			} else {
				_, err = storedRecipientsTx(ctx, tx, recipient, in.DestinationMachineID)
			}
			if err != nil {
				return err
			}
			in.ExpiresAt = now.Add(storedfiles.Lifetime)
			if r.holder != "" {
				if limit := s.transfer.AutomaticMaxBatchBytes; sealedBytes(in.FileCount, in.TotalBytes) > limit {
					return &HeldTooLargeError{TotalBytes: in.TotalBytes, MaxBytes: limit}
				}
				in.ExpiresAt = now.Add(s.transfer.Retention) // as long as a machine keeps files
			} else if _, err := storedfiles.PartKey(*storedPrefix, in.RequestID, 0); err != nil {
				return ErrInvalid
			}
		}
		// Files waiting for one's own machine need no approval: they are approved for that machine from the start, and
		// bounded like a teammate's pending ones.
		toSelf := recipient == in.SenderAccount
		var pending int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM team_inbox_requests WHERE recipient_account=$1 AND expires_at>$2
 AND CASE WHEN $3 THEN sender_account=$1 AND status='approved' ELSE status='pending' END`, recipient, now, toSelf).Scan(&pending); err != nil {
			return err
		}
		if pending >= MaximumPending() {
			return ErrLimit
		}
		mode, generation, err := acceptanceTx(ctx, tx, recipient, in.SenderAccount)
		if err != nil {
			return err
		}
		status := "pending"
		held := r.holder != "" && mode == "automatic"
		if toSelf || held || mode == "automatic" && storedPrefix == nil {
			status = "approved"
		}
		_, err = tx.Exec(ctx, `INSERT INTO team_inbox_requests(request_id,operation_id,team_id,sender_account,recipient_account,source_machine_id,destination_machine_id,batch_id,manifest_digest,sealed_keys,status,decision_kind,policy_generation,expires_at,stored_prefix,decided_at,sealed_manifest,file_count,total_bytes,writer_public,held_machine_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$16,CASE WHEN $11::text='approved' THEN $15::timestamptz ELSE NULL END,$17,$18,$19,$20,nullif($21,'')) ON CONFLICT(sender_account,operation_id) DO NOTHING`, in.RequestID, in.OperationID, team, in.SenderAccount, recipient, in.SourceMachineID, in.DestinationMachineID, in.BatchID, digest, sealedKeys, status, mode, generation, in.ExpiresAt.UTC(), now, storedPrefix, in.SealedManifest, in.FileCount, in.TotalBytes, writer, r.holder)
		if err != nil {
			return err
		}
		if toSelf || held {
			if _, err := tx.Exec(ctx, `UPDATE team_inbox_requests SET stored_machine_id=destination_machine_id WHERE sender_account=$1 AND operation_id=$2 AND stored_machine_id IS NULL`, in.SenderAccount, in.OperationID); err != nil {
				return err
			}
		}
		result, err = readOperationTx(ctx, tx, in.SenderAccount, in.OperationID)
		if err != nil {
			return err
		}
		if result.ManifestDigest != digest || result.BatchID != in.BatchID || result.SourceMachineID != in.SourceMachineID || result.DestinationMachineID != in.DestinationMachineID ||
			result.FileCount != in.FileCount || result.TotalBytes != in.TotalBytes {
			return ErrConflict
		}
		return auditLifecycleTx(ctx, tx, in.SenderAccount, result, "requested", in.OperationID, result.Status)
	})
	return result, err
}

// sourceWriterTx checks that a machine's sender signed its sealed keys with that machine's identity. An app has no
// machine identity: it signs with a key it made for the send, and its signed-in session vouches for it. A machine
// removed since the send began vouches for no key.
func sourceWriterTx(ctx context.Context, tx *db.Tx, source, sender string, writer []byte) error {
	var vouched bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM user_machines WHERE id=$1 AND public_identity_key=$2 AND revoked_at IS NULL AND deleted_at IS NULL) OR `+appSource,
		source, base64.RawURLEncoding.EncodeToString(writer), sender).Scan(&vouched)
	if err == nil && !vouched {
		err = ErrForbidden
	}
	return err
}

func readTx(ctx context.Context, tx *db.Tx, requestID, account string) (Request, error) {
	var out Request
	err := tx.QueryRow(ctx, `SELECT r.request_id,r.team_id,r.sender_account,`+senderName+`,r.recipient_account,r.source_machine_id,r.destination_machine_id,r.source_machine_name,r.destination_machine_name,r.batch_id,r.manifest_digest,`+manifestColumns+`,r.status,r.decision_generation,r.expires_at,coalesce(r.transfer_mode,''),coalesce(r.transfer_state,''),coalesce(r.pause_reason,''),r.committed_bytes,(r.stored_prefix IS NOT NULL),`+heldColumns+`,r.stored_uploaded FROM team_inbox_requests r WHERE r.request_id=$1 AND ($2='' OR r.sender_account=$2 OR r.recipient_account=$2)`, requestID, account).Scan(&out.RequestID, &out.TeamID, &out.SenderAccount, &out.SenderName, &out.RecipientAccount, &out.SourceMachineID, &out.DestinationMachineID, &out.SourceMachineName, &out.DestinationMachineName, &out.BatchID, &out.ManifestDigest, &out.SealedManifest, &out.FileCount, &out.TotalBytes, &out.Status, &out.DecisionGeneration, &out.ExpiresAt, &out.TransferMode, &out.TransferState, &out.PauseReason, &out.CommittedBytes, &out.Stored, &out.HeldMachineID, &out.HeldMachineName, &out.Waiting, &out.StoredUploaded)
	if noRows(err) {
		return Request{}, ErrNotFound
	}
	return out, err
}

func readOperationTx(ctx context.Context, tx *db.Tx, sender, operation string) (Request, error) {
	var requestID string
	if err := tx.QueryRow(ctx, `SELECT request_id FROM team_inbox_requests WHERE sender_account=$1 AND operation_id=$2`, sender, operation).Scan(&requestID); err != nil {
		if noRows(err) {
			return Request{}, ErrNotFound
		}
		return Request{}, err
	}
	return readTx(ctx, tx, requestID, sender)
}

func (s *Service) Decide(ctx context.Context, recipient, requestID, decision string, expected uint64, machines ...string) (Request, error) {
	if !safeID.MatchString(recipient) || !safeID.MatchString(requestID) || expected == 0 || decision != "approved" && decision != "declined" {
		return Request{}, ErrInvalid
	}
	var out Request
	var outcomeErr error
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		now := s.now().UTC()
		current, readErr := readTx(ctx, tx, requestID, recipient)
		if readErr != nil {
			return readErr
		}
		if current.RecipientAccount != recipient {
			return ErrNotFound
		}
		if err := recipientSSOTx(ctx, tx, current, recipient); err != nil {
			return err
		}
		if current.Stored && decision == "approved" {
			if len(machines) != 1 || machines[0] != "" && !safeID.MatchString(machines[0]) {
				return ErrInvalid
			}
			// Not chosen, or kept by a machine, which can hand them to that one only: the machine the files were sent to.
			if machines[0] == "" || current.HeldMachineID != "" {
				machines = []string{current.DestinationMachineID}
			}
			var eligible bool
			if err := tx.QueryRow(ctx, `SELECT `+storedMachineAllowed+` FROM team_inbox_requests r WHERE r.request_id=$2`, machines[0], requestID).Scan(&eligible); err != nil {
				return err
			}
			if !eligible {
				return ErrForbidden
			}
		}
		var authorized bool
		if readErr = tx.QueryRow(ctx, `SELECT EXISTS(
			SELECT 1 FROM team_inbox_requests r
			JOIN teams t ON t.team_id=r.team_id AND t.deleted_at IS NULL AND NOT t.suspended AND team_paid_entitled(t.team_id)
			JOIN team_members sender ON sender.team_id=r.team_id AND sender.account_id=r.sender_account AND sender.active
			JOIN team_members recipient_member ON recipient_member.team_id=r.team_id AND recipient_member.account_id=r.recipient_account AND recipient_member.active
			JOIN user_machines d ON d.id=r.destination_machine_id AND `+recipientsMachine+` AND d.revoked_at IS NULL AND d.deleted_at IS NULL
			WHERE r.request_id=$1 AND r.recipient_account=$2
			AND `+requestSourceAllowed+`
			AND d.configured_capabilities @> ARRAY['file_receive'] AND (r.stored_prefix IS NOT NULL OR d.observed_capabilities @> ARRAY['file_receive'])
			AND (`+senderGranted+` OR `+senderSSODue+`))`, requestID, recipient).Scan(&authorized); readErr != nil {
			return readErr
		}
		if !authorized {
			if _, readErr = tx.Exec(ctx, `UPDATE team_inbox_requests SET status='revoked',decision_generation=decision_generation+1,updated_at=$2 WHERE request_id=$1 AND status IN ('pending','approved')`, requestID, now); readErr != nil {
				return readErr
			}
			outcomeErr = ErrRevoked
			return nil
		}
		if !current.ExpiresAt.After(now) && current.Status == "pending" {
			if _, readErr = tx.Exec(ctx, `UPDATE team_inbox_requests SET status='expired',decision_generation=decision_generation+1,updated_at=$2 WHERE request_id=$1 AND status='pending'`, requestID, now); readErr != nil {
				return readErr
			}
			outcomeErr = ErrExpired
			return nil
		}
		result, err := tx.Exec(ctx, `UPDATE team_inbox_requests SET status=$1,decision_kind='manual',decision_generation=decision_generation+1,decided_at=$2,updated_at=$2 WHERE request_id=$3 AND recipient_account=$4 AND status='pending' AND decision_generation=$5`, decision, now, requestID, recipient, expected)
		if err != nil {
			return err
		}
		if result.RowsAffected() != 1 {
			return ErrConflict
		}
		if current.Stored && decision == "approved" {
			if _, err := tx.Exec(ctx, `UPDATE team_inbox_requests SET stored_machine_id=$2 WHERE request_id=$1`, requestID, machines[0]); err != nil {
				return err
			}
		}
		out, err = readTx(ctx, tx, requestID, recipient)
		if err != nil {
			return err
		}
		return auditLifecycleTx(ctx, tx, recipient, out, "answered", requestID+":"+decision, decision)
	})
	if err == nil && (decision == "declined" || outcomeErr != nil) {
		// The decision is committed; a failed object delete must not replace it. PruneStored
		// retries the delete and reports its failure.
		_ = s.DeleteStored(ctx, requestID)
	}
	if err == nil && outcomeErr != nil {
		return out, outcomeErr
	}
	return out, err
}

// Consume is called immediately before minting the file-transfer credential.
// It rechecks current team authority and makes an approval single-use.
func (s *Service) Consume(ctx context.Context, sender, requestID, digest string) (Request, error) {
	var out Request
	var outcomeErr error
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		var allowed bool
		err := tx.QueryRow(ctx, `SELECT team_machine_capability_allowed(r.sender_account,r.team_id,r.destination_machine_id,'files') AND EXISTS(SELECT 1 FROM team_members recipient_member JOIN user_machines destination ON destination.id=r.destination_machine_id AND destination.user_id=r.recipient_account AND destination.revoked_at IS NULL AND destination.deleted_at IS NULL WHERE recipient_member.team_id=r.team_id AND recipient_member.account_id=r.recipient_account AND recipient_member.active) FROM team_inbox_requests r WHERE r.request_id=$1 AND r.sender_account=$2 FOR UPDATE`, requestID, sender).Scan(&allowed)
		if noRows(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out, err = readTx(ctx, tx, requestID, sender)
		if err != nil {
			return err
		}
		// A due SSO sign-in ends nothing: the send goes on after it.
		if live, err := requestTeamTx(ctx, tx, out, sender, teams.SSOGuardTx); err != nil && (live || err != teams.ErrSSORequired) {
			return err
		}
		if !allowed {
			if _, err = tx.Exec(ctx, `UPDATE team_inbox_requests SET status='revoked',decision_generation=decision_generation+1,updated_at=$2 WHERE request_id=$1 AND status IN ('pending','approved','consumed')`, requestID, s.now().UTC()); err != nil {
				return err
			}
			outcomeErr = ErrRevoked
			return nil
		}
		if out.Stored {
			return ErrConflict
		}
		if out.ManifestDigest != digest {
			return ErrConflict
		}
		if out.Status != "consumed" && !out.ExpiresAt.After(s.now().UTC()) {
			if _, err = tx.Exec(ctx, `UPDATE team_inbox_requests SET status='expired',decision_generation=decision_generation+1,updated_at=$2 WHERE request_id=$1 AND status IN ('pending','approved')`, requestID, s.now().UTC()); err != nil {
				return err
			}
			outcomeErr = ErrExpired
			return nil
		}
		switch out.Status {
		case "pending":
			return ErrPending
		case "declined":
			return ErrDeclined
		case "approved":
		case "consumed":
			// An exact retry may remint a short-lived credential for resumability.
			return auditLifecycleTx(ctx, tx, sender, out, "received", requestID, "consumed")
		default:
			return ErrConflict
		}
		_, err = tx.Exec(ctx, `UPDATE team_inbox_requests SET status='consumed',decision_generation=decision_generation+1,consumed_at=$2,updated_at=$2 WHERE request_id=$1`, requestID, s.now().UTC())
		if err != nil {
			return err
		}
		out, err = readTx(ctx, tx, requestID, sender)
		if err != nil {
			return err
		}
		return auditLifecycleTx(ctx, tx, sender, out, "received", requestID, "consumed")
	})
	if err == nil && outcomeErr != nil {
		return out, outcomeErr
	}
	return out, err
}

// Complete projects a successful atomic publication. Notification enqueueing is
// recipient-controlled and cannot change the already successful transfer result.
func (s *Service) Complete(ctx context.Context, recipient, requestID, digest string) (Request, error) {
	var out Request
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		var err error
		out, err = readTx(ctx, tx, requestID, recipient)
		if err != nil {
			return err
		}
		if out.RecipientAccount != recipient {
			return ErrNotFound
		}
		if out.Stored {
			return ErrConflict
		}
		if out.ManifestDigest != digest || out.Status != "consumed" && out.Status != "completed" {
			return ErrConflict
		}
		if out.Status == "consumed" {
			if _, err = tx.Exec(ctx, `UPDATE team_inbox_requests SET status='completed',decision_generation=decision_generation+1,completed_at=$2,updated_at=$2,transfer_state='done',pause_reason=NULL,committed_bytes=coalesce(total_bytes,0),progress_at=$2 WHERE request_id=$1 AND status='consumed'`, requestID, s.now().UTC()); err != nil {
				return err
			}
			out, err = readTx(ctx, tx, requestID, recipient)
			if err != nil {
				return err
			}
		}
		if err := s.queueReceiptTx(ctx, tx, recipient, requestID); err != nil {
			return err
		}
		return auditLifecycleTx(ctx, tx, recipient, out, "completed", requestID, "completed")
	})
	return out, err
}

func (r Request) String() string { return fmt.Sprintf("%s:%s", r.RequestID, r.Status) }

func (s *Service) queueReceiptTx(ctx context.Context, tx *db.Tx, recipient, requestID string) error {
	var optedIn bool
	// No receipt for files one sent to oneself.
	if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT receipt_email FROM team_inbox_policies WHERE account_id=$1),false)
 AND NOT EXISTS(SELECT 1 FROM team_inbox_requests WHERE request_id=$2 AND sender_account=recipient_account)`, recipient, requestID).Scan(&optedIn); err != nil {
		return err
	}
	if !optedIn {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO team_inbox_receipt_outbox(request_id,recipient_account) VALUES($1,$2) ON CONFLICT(request_id) DO NOTHING`, requestID, recipient)
	return err
}

// MaximumPending bounds the deliveries waiting for one recipient (limits.Limits.PendingInvites).
func MaximumPending() int { return limits.Teams().PendingInvites }
