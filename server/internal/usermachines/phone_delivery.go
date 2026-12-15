package usermachines

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

// Sending files to a phone. A phone hosts nothing and never listens, so a send to it is held on the sender's own
// machine (that host's file-transfer spool, keyed by a delivery id) and the phone collects it from there, dialing the
// machine like any other client: no peer-network scope changes direction. phone_deliveries tells the phone where to
// look. Prior art: Taildrop sends only to the sender's own user's devices (~/ref/tailscale/feature/taildrop/ext.go:348
// FileTargets) and only while they are online; here the receiver pulls instead of serving.

var (
	ErrPhoneOffline       = errors.New("phone is offline")
	ErrPhoneDeliveryLimit = errors.New("too many sends wait for this phone")
)

const (
	// phoneOnlineWindow: the open app lists its deliveries every 20 s and the server touches a session's last use at
	// most once a minute (config CLIAuth.ClientSessionTouchInterval), so three minutes of silence means it is closed.
	phoneOnlineWindow     = 3 * time.Minute
	phoneDeliveryLifetime = 30 * time.Minute // renewed with every descriptor, so a long upload keeps its delivery
	maxPhoneDeliveries    = 50               // waiting for one phone
	maxPhoneBatchIDBytes  = 128
)

// phoneSessionWhere is an active device-code phone session of the user ($1 the session, $2 the user).
const phoneSessionWhere = `id=$1 AND user_id=$2 AND device_type='phone' AND state='active' AND revoked_at IS NULL
 AND user_machine_id IS NULL AND recipe_id IS NULL AND api_token_id IS NULL`

// Phone is one of the account's signed-in phones, as a send destination.
type Phone struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	Online     bool       `json:"online"`
	LastSeenAt *time.Time `json:"last_seen_at"`
}

// PhoneDelivery is a send held on one of the account's machines until this phone collects it.
type PhoneDelivery struct {
	ID          string    `json:"id"`
	MachineID   string    `json:"machine_id"`
	MachineName string    `json:"machine_name"`
	FileCount   int       `json:"file_count"`
	TotalBytes  int64     `json:"total_bytes"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// PhoneDeliveryGrant is the file-transfer descriptor for one delivery: the sender's upload into its machine's spool,
// or the phone's collection from it. The machine identity lets the client open its native lease.
type PhoneDeliveryGrant struct {
	DeliveryID        string                 `json:"delivery_id"`
	EnvironmentID     string                 `json:"environment_id"`
	MachineGeneration int64                  `json:"machine_generation"`
	Descriptor        FileTransferDescriptor `json:"descriptor"`
}

// Phones lists the account's signed-in phones (newest last seen first).
func (s *Service) Phones(ctx context.Context, userID string) ([]Phone, error) {
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT id,client_label,last_used_at FROM cli_client_sessions
 WHERE user_id=$1 AND device_type='phone' AND state='active' AND revoked_at IS NULL AND user_machine_id IS NULL
 AND recipe_id IS NULL AND api_token_id IS NULL ORDER BY last_used_at DESC NULLS LAST,id LIMIT 100`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Phone{}
	for rows.Next() {
		var phone Phone
		var seen sql.NullTime
		if err := rows.Scan(&phone.ID, &phone.Label, &seen); err != nil {
			return nil, err
		}
		if seen.Valid {
			at := seen.Time.UTC()
			phone.LastSeenAt, phone.Online = &at, s.now().Sub(at) < phoneOnlineWindow
		}
		out = append(out, phone)
	}
	return out, rows.Err()
}

// SendToPhone mints the sender's upload of one batch into its own machine's spool, held for the phone. The sender
// runs on sourceMachineID; the phone must be the same account's and open (online); the machine must receive files.
func (s *Service) SendToPhone(ctx context.Context, userID, sourceMachineID, phoneID, cliClientSessionID, batchID string, fileCount int, intent TransferIntent) (PhoneDeliveryGrant, error) {
	if s.controlSigner == nil || sourceMachineID == "" || phoneID == "" || cliClientSessionID == "" || phoneID == cliClientSessionID || batchID == "" || len(batchID) > maxPhoneBatchIDBytes || fileCount < 1 ||
		s.fileTransferPolicy.MaxBatchFiles > 0 && fileCount > s.fileTransferPolicy.MaxBatchFiles || intent.Direction != "" {
		return PhoneDeliveryGrant{}, ErrInvalidTransferIntent
	}
	if err := s.checkTransferIntent(intent); err != nil {
		return PhoneDeliveryGrant{}, err
	}
	// A phone holds nothing, so it never sends to another phone; every other caller passes the descriptor routes' own
	// source gate (a token or recipe session only from the machine it is bound to).
	if phone, err := s.phoneSession(ctx, userID, cliClientSessionID); err != nil {
		return PhoneDeliveryGrant{}, err
	} else if phone {
		return PhoneDeliveryGrant{}, ErrNotFound
	}
	if err := s.descriptorSourceAllowed(ctx, userID, sourceMachineID, cliClientSessionID, phoneID, "files"); err != nil {
		return PhoneDeliveryGrant{}, err
	}
	var lastSeen sql.NullTime
	err := s.db.SQL().QueryRowContext(ctx, `SELECT last_used_at FROM cli_client_sessions WHERE `+phoneSessionWhere, phoneID, userID).Scan(&lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return PhoneDeliveryGrant{}, ErrNotFound
	}
	if err != nil {
		return PhoneDeliveryGrant{}, err
	}
	if !lastSeen.Valid || s.now().Sub(lastSeen.Time) >= phoneOnlineWindow {
		return PhoneDeliveryGrant{}, ErrPhoneOffline
	}
	machine, err := s.phoneDeliveryMachine(ctx, userID, sourceMachineID)
	if err != nil {
		return PhoneDeliveryGrant{}, err
	}
	now := s.now().UTC()
	deliveryID, err := s.holdPhoneDelivery(ctx, userID, phoneID, sourceMachineID, batchID, fileCount, intent.DeclaredBytes, now)
	if err != nil {
		return PhoneDeliveryGrant{}, err
	}
	input := mint.CredentialInput{SourceMachineID: sourceMachineID, CLIClientSessionID: cliClientSessionID, DeliveryClientID: phoneID, TransferMode: intent.Mode, MaxBytes: signedMaxBytes(intent)}
	return s.phoneDeliveryGrant(ctx, userID, machine, deliveryID, phoneID, input)
}

// PhoneDeliveries lists what waits for this phone, after dropping its expired deliveries.
func (s *Service) PhoneDeliveries(ctx context.Context, userID, phoneID string) ([]PhoneDelivery, error) {
	if phone, err := s.phoneSession(ctx, userID, phoneID); err != nil {
		return nil, err
	} else if !phone {
		return nil, ErrNotFound
	}
	now := s.now().UTC()
	if _, err := s.db.SQL().ExecContext(ctx, `DELETE FROM phone_deliveries WHERE phone_session_id=$1 AND expires_at<=$2`, phoneID, now); err != nil {
		return nil, err
	}
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT d.id,d.source_machine_id,m.alias,d.file_count,d.total_bytes,d.expires_at
 FROM phone_deliveries d JOIN user_machines m ON m.id=d.source_machine_id
 WHERE d.phone_session_id=$1 AND d.user_id=$2 AND d.expires_at>$3 ORDER BY d.created_at,d.id LIMIT $4`, phoneID, userID, now, maxPhoneDeliveries)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PhoneDelivery{}
	for rows.Next() {
		var d PhoneDelivery
		if err := rows.Scan(&d.ID, &d.MachineID, &d.MachineName, &d.FileCount, &d.TotalBytes, &d.ExpiresAt); err != nil {
			return nil, err
		}
		d.ExpiresAt = d.ExpiresAt.UTC()
		out = append(out, d)
	}
	return out, rows.Err()
}

// CollectPhoneDelivery mints this phone's collection of one delivery from the machine that holds it. The credential
// names the phone (its session) as client and source and the delivery as session, so the host shows it only the
// files held for it.
func (s *Service) CollectPhoneDelivery(ctx context.Context, userID, phoneID, deliveryID string) (PhoneDeliveryGrant, error) {
	if s.controlSigner == nil || deliveryID == "" {
		return PhoneDeliveryGrant{}, ErrNotFound
	}
	if phone, err := s.phoneSession(ctx, userID, phoneID); err != nil {
		return PhoneDeliveryGrant{}, err
	} else if !phone {
		return PhoneDeliveryGrant{}, ErrNotFound
	}
	var machineID string
	err := s.db.SQL().QueryRowContext(ctx, `SELECT source_machine_id FROM phone_deliveries WHERE id=$1 AND user_id=$2 AND phone_session_id=$3 AND expires_at>$4`, deliveryID, userID, phoneID, s.now().UTC()).Scan(&machineID)
	if errors.Is(err, sql.ErrNoRows) {
		return PhoneDeliveryGrant{}, ErrNotFound
	}
	if err != nil {
		return PhoneDeliveryGrant{}, err
	}
	machine, err := s.phoneDeliveryMachine(ctx, userID, machineID)
	if err != nil {
		return PhoneDeliveryGrant{}, err
	}
	return s.phoneDeliveryGrant(ctx, userID, machine, deliveryID, phoneID, mint.CredentialInput{SourceMachineID: phoneID, CLIClientSessionID: phoneID, TransferDirection: "receive"})
}

// FinishPhoneDelivery forgets a delivery the phone has collected.
func (s *Service) FinishPhoneDelivery(ctx context.Context, userID, phoneID, deliveryID string) error {
	result, err := s.db.SQL().ExecContext(ctx, `DELETE FROM phone_deliveries WHERE id=$1 AND user_id=$2 AND phone_session_id=$3`, deliveryID, userID, phoneID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// phoneDeliveryMachine is the machine that holds a phone's files: one the user may transfer files to, online and
// receiving files (its spool is the receiving side of file transfer).
func (s *Service) phoneDeliveryMachine(ctx context.Context, userID, machineID string) (dbsqlc.UserMachine, error) {
	machine, err := s.machineForCapability(ctx, s.db.Queries(), dbsqlc.GetUserMachineForCapabilityParams{ID: machineID, UserID: userID, Capability: "files"})
	if errors.Is(err, sql.ErrNoRows) || err == nil && (machine.State == "revoked" || machine.State == "disconnected" || machine.State == "deleted") {
		return dbsqlc.UserMachine{}, ErrNotFound
	}
	if err != nil {
		return dbsqlc.UserMachine{}, err
	}
	if !slices.Contains(machine.ConfiguredCapabilities, "file_receive") {
		return dbsqlc.UserMachine{}, ErrMachineCapabilityUnavailable
	}
	if !machine.Online || machine.State != "online" || !slices.Contains(machine.ObservedCapabilities, "file_receive") {
		return dbsqlc.UserMachine{}, ErrMachineOffline
	}
	return machine, nil
}

// holdPhoneDelivery records (or, for a renewal of the same batch, extends) where the phone collects the batch. A
// per-phone advisory lock makes the count-then-insert limit exact under concurrent sends.
func (s *Service) holdPhoneDelivery(ctx context.Context, userID, phoneID, machineID, batchID string, fileCount int, totalBytes int64, now time.Time) (string, error) {
	expires := now.Add(phoneDeliveryLifetime)
	var id string
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		id = ""
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('phone_delivery:'||$1))`, phoneID); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `UPDATE phone_deliveries SET expires_at=$5,file_count=$6,total_bytes=$7
 WHERE phone_session_id=$1 AND user_id=$2 AND source_machine_id=$3 AND batch_id=$4 RETURNING id`, phoneID, userID, machineID, batchID, expires, fileCount, totalBytes).Scan(&id)
		if err == nil || !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var waiting int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM phone_deliveries WHERE phone_session_id=$1 AND expires_at>$2`, phoneID, now).Scan(&waiting); err != nil {
			return err
		}
		if waiting >= maxPhoneDeliveries {
			return ErrPhoneDeliveryLimit
		}
		id = newID("delivery")
		_, err = tx.Exec(ctx, `INSERT INTO phone_deliveries(id,user_id,phone_session_id,source_machine_id,batch_id,file_count,total_bytes,created_at,expires_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, id, userID, phoneID, machineID, batchID, fileCount, totalBytes, now, expires)
		return err
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// phoneDeliveryGrant signs one file-transfer credential on the holding machine for the delivery's session and opens
// the access session the peer network admits it by. input carries the side-specific bindings.
func (s *Service) phoneDeliveryGrant(ctx context.Context, userID string, machine dbsqlc.UserMachine, deliveryID, phoneID string, input mint.CredentialInput) (PhoneDeliveryGrant, error) {
	expiresAt := admission.Expiry(s.controlSigner, s.now())
	jti, accessSessionID, operationID := newID("token"), newID("session"), newID("operation")
	input.Issuer, input.Audience, input.Subject, input.JTI = s.issuer, "paperboat-machine", userID, jti
	input.IssuedAt, input.ExpiresAt, input.CredentialClass, input.Scopes = s.now().UTC(), expiresAt, "file_transfer", []string{"file:transfer"}
	input.EnvironmentID, input.MachineID, input.UserID, input.SessionID = machine.EnvironmentID, machine.ID, userID, deliveryID
	input.OperationID, input.AssignmentID = operationID, accessSessionID
	token, err := s.signProcessCredential(ctx, input)
	if err != nil {
		return PhoneDeliveryGrant{}, err
	}
	if err := s.createAccessSession(ctx, dbsqlc.CreateUserMachineAccessSessionParams{
		Capabilities: []string{"files"}, OperationID: operationID, ID: accessSessionID, UserMachineID: machine.ID, UserID: userID, EnvironmentID: machine.EnvironmentID,
		CLIClientSessionID: input.CLIClientSessionID, HelperFileSessionID: jti, ExpiresAt: expiresAt,
	}); err != nil {
		return PhoneDeliveryGrant{}, err
	}
	return PhoneDeliveryGrant{
		DeliveryID: deliveryID, EnvironmentID: machine.EnvironmentID, MachineGeneration: machine.InstallationGeneration,
		Descriptor: FileTransferDescriptor{
			Endpoint: nativeFileTransferEndpoint("https://" + machine.ID), SourceMachineID: machine.ID, DestinationMachineID: phoneID, InitiatingUserID: userID, Policy: s.fileTransferPolicy,
			Auth: terminalprotocol.Auth{Method: "bearer", Token: token, ExpiresAt: expiresAt, Scopes: []string{"file:transfer"}, AccessSessionID: accessSessionID},
		},
	}, nil
}
