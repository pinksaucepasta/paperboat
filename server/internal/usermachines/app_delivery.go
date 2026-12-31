package usermachines

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/policy"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

// Sending files to an app. An app hosts nothing and never listens, so a send to it is held on the sender's own
// machine or, when another of the account's apps sends it, on a machine the account owns (that host's file-transfer
// spool, keyed by a delivery id), and the app collects it from there, dialing the machine like any other client: no
// peer-network scope changes direction. phone_deliveries tells the app where to look. Prior art: Taildrop sends only to
// the sender's own user's devices (~/ref/tailscale/feature/taildrop/ext.go:348
// FileTargets) and only while they are online; here the receiver pulls instead of serving.

var (
	ErrAppDeliveryLimit = errors.New("too many sends wait for this app")
	// ErrAppDeliveryTaken: the terminal session already holds files for another app (a browser delivery's id is the session's).
	ErrAppDeliveryTaken = errors.New("this terminal session holds files for another app")
)

const (
	appDeliveryLifetime = 30 * time.Minute // while it uploads; renewed with every descriptor. Complete, it lasts as long as machines keep transfers.
	maxAppDeliveries    = 50               // waiting for one app
	maxAppBatchIDBytes  = 128
)

// appDeliveryAllowed: the person may still use files on the machine that holds delivery d. Whoever lost that access is
// told neither the machine's name nor that something waits there.
const appDeliveryAllowed = `machine_capability_allowed(d.user_id,d.source_machine_id,'files')`

// AppDelivery is a send held on one of the account's machines until this app collects it.
type AppDelivery struct {
	ID          string    `json:"id"`
	MachineID   string    `json:"machine_id"`
	MachineName string    `json:"machine_name"`
	FileCount   int       `json:"file_count"`
	TotalBytes  int64     `json:"total_bytes"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// AppDeliveryGrant is the file-transfer descriptor for one delivery: the sender's upload into its machine's spool,
// or the app's collection from it. The machine identity lets the client open its native lease.
type AppDeliveryGrant struct {
	DeliveryID        string                 `json:"delivery_id"`
	MachineID         string                 `json:"machine_id,omitempty"` // of a held send, whose machine the server knows
	EnvironmentID     string                 `json:"environment_id"`
	MachineGeneration int64                  `json:"machine_generation"`
	Descriptor        FileTransferDescriptor `json:"descriptor"`
}

// SendToApp mints the sender's upload of one batch into a machine's spool, held for the app, which must be the same
// account's. The sender runs on machineID, or is itself one of the account's apps: an app hosts nothing, so it uploads
// to a machine the account owns, as its own endpoint. Everything is checked again on every renewal. The machine must
// receive files.
func (s *Service) SendToApp(ctx context.Context, userID, machineID, appID, cliClientSessionID, batchID string, fileCount int, intent TransferIntent) (AppDeliveryGrant, error) {
	if s.controlSigner == nil || machineID == "" || appID == "" || cliClientSessionID == "" || batchID == "" || len(batchID) > maxAppBatchIDBytes || fileCount < 1 ||
		s.fileTransferPolicy.MaxBatchFiles > 0 && fileCount > s.fileTransferPolicy.MaxBatchFiles || intent.Direction != "" {
		return AppDeliveryGrant{}, ErrInvalidTransferIntent
	}
	if err := s.checkTransferIntent(intent); err != nil {
		return AppDeliveryGrant{}, err
	}
	source := machineID
	// By type alone, so a signed-out app is refused as one instead of passing as a computer.
	var fromApp bool
	if err := s.db.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cli_client_sessions WHERE id=$1 AND device_type='app')`, cliClientSessionID).Scan(&fromApp); err != nil {
		return AppDeliveryGrant{}, err
	}
	if fromApp {
		phone, err := s.PhoneOf(ctx, userID, cliClientSessionID)
		if err != nil {
			return AppDeliveryGrant{}, err
		}
		if phone == appID {
			return AppDeliveryGrant{}, ErrInvalidTransferIntent
		}
		if err := s.requireOwnMachine(ctx, userID, machineID); err != nil {
			return AppDeliveryGrant{}, err
		}
		source = phone
	}
	// The descriptor routes' own source gate: a token or recipe session sends only from the machine it is bound to.
	if err := s.descriptorSourceAllowed(ctx, userID, source, cliClientSessionID, appID, "files"); err != nil {
		return AppDeliveryGrant{}, err
	}
	if err := s.requireApp(ctx, userID, appID); err != nil {
		return AppDeliveryGrant{}, err
	}
	machine, err := s.appHoldMachine(ctx, userID, machineID)
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	now := s.now().UTC()
	deliveryID, err := s.holdAppDelivery(ctx, userID, appID, machineID, batchID, fileCount, intent.DeclaredBytes, now)
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	input := mint.CredentialInput{SourceMachineID: source, CLIClientSessionID: cliClientSessionID, DeliveryClientID: appID, TransferMode: intent.Mode, MaxBytes: signedMaxBytes(intent)}
	grant, err := s.appDeliveryGrant(ctx, userID, machine, deliveryID, appID, input)
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	grant.Descriptor.SourceMachineID = source // what the credential names, and so what the machine accepts
	return grant, nil
}

// requireOwnMachine is ErrNotFound unless the account itself owns the machine. What one app sends another never waits on
// a team's machine or on one shared by somebody else.
func (s *Service) requireOwnMachine(ctx context.Context, userID, machineID string) error {
	var own bool
	if err := s.db.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM user_machines WHERE id=$1 AND user_id=$2 AND owner_team_id IS NULL AND deleted_at IS NULL AND revoked_at IS NULL)`, machineID, userID).Scan(&own); err != nil {
		return err
	}
	if !own {
		return ErrNotFound
	}
	return nil
}

// requireApp is ErrNotFound unless appID is one of the user's active apps. It may be closed: what is sent waits on the
// machine until Paperboat is opened.
func (s *Service) requireApp(ctx context.Context, userID, appID string) error {
	_, err := s.PhoneName(ctx, userID, appID)
	return err
}

// BrowserAppDelivery is where the console uploads what an app will collect: the delivery, which is the terminal
// session whose encrypted connection carries the upload, and the machine holding it.
type BrowserAppDelivery struct {
	DeliveryID string `json:"delivery_id"`
	MachineID  string `json:"machine_id"`
	// Copying: the machine still copies the Inbox file; the browser asks again with the delivery's id.
	Copying bool `json:"copying,omitempty"`
}

// maxBrowserDeliveryFiles is phone_deliveries.file_count's bound (migration 573).
const maxBrowserDeliveryFiles = 10000

// HoldBrowserAppDelivery records that the user's own terminal session (the console's upload connection, owner
// role) will fill the spool of its machine for an app of the same account. The delivery takes the terminal
// session's id: the host files the browser's upload under its session, and the app collects with the delivery id
// as its session, so it is shown exactly these files. The machine must receive files and
// be online; another account's app or terminal session is ErrNotFound.
func (s *Service) HoldBrowserAppDelivery(ctx context.Context, userID, appID, terminalSessionID string, fileCount int, intent TransferIntent) (BrowserAppDelivery, error) {
	if appID == "" || terminalSessionID == "" || len(terminalSessionID) > maxAppBatchIDBytes || fileCount < 1 || fileCount > maxBrowserDeliveryFiles || intent.Direction != "" {
		return BrowserAppDelivery{}, ErrInvalidTransferIntent
	}
	if err := s.checkTransferIntent(intent); err != nil {
		return BrowserAppDelivery{}, err
	}
	if err := s.requireApp(ctx, userID, appID); err != nil {
		return BrowserAppDelivery{}, err
	}
	var machineID string
	err := s.db.SQL().QueryRowContext(ctx, `SELECT user_machine_id FROM user_machine_terminal_sessions WHERE id=$1 AND owner_account=$2 AND desired_state='open' AND runtime_state NOT IN ('closed','exited','deleted') AND deleted_at IS NULL`, terminalSessionID, userID).Scan(&machineID)
	if errors.Is(err, sql.ErrNoRows) {
		return BrowserAppDelivery{}, ErrNotFound
	}
	if err != nil {
		return BrowserAppDelivery{}, err
	}
	if _, err := s.appHoldMachine(ctx, userID, machineID); err != nil {
		return BrowserAppDelivery{}, err
	}
	id, err := s.holdAppDeliveryAs(ctx, terminalSessionID, userID, appID, machineID, terminalSessionID, fileCount, intent.DeclaredBytes, s.now().UTC())
	if err != nil {
		return BrowserAppDelivery{}, err
	}
	return BrowserAppDelivery{DeliveryID: id, MachineID: machineID}, nil
}

// PrepareInboxAppDelivery starts a send of a file already in a machine's Inbox: that machine holds its own copy, so no
// bytes pass through the browser or the server. It checks the app (this account's) and the
// machine (receiving files, online), and takes the app's delivery slot before the machine copies anything; once the
// machine holds the file under that id, RecordInboxAppDelivery keeps the slot. FinishAppDelivery gives an unused one back.
// Only the machine knows the file's size, so it enforces maxBytes, the policy's Automatic bound. again names the send that is
// asked about once more while the machine copies.
func (s *Service) PrepareInboxAppDelivery(ctx context.Context, userID, appID, machineID, again string) (deliveryID string, maxBytes int64, err error) {
	if err := s.requireApp(ctx, userID, appID); err != nil {
		return "", 0, err
	}
	if _, err := s.appHoldMachine(ctx, userID, machineID); err != nil {
		return "", 0, err
	}
	id := cmp.Or(again, newID("delivery"))
	if again != "" {
		var there bool
		if err := s.db.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM phone_deliveries WHERE id=$1 AND batch_id=$1 AND user_id=$2 AND phone_id=$3 AND source_machine_id=$4)`, again, userID, appID, machineID).Scan(&there); err != nil {
			return "", 0, err
		}
		if !there {
			return "", 0, ErrNotFound
		}
	}
	id, err = s.holdAppDeliveryAs(ctx, id, userID, appID, machineID, id, 1, 0, s.now().UTC())
	return id, s.fileTransferPolicy.AutomaticMaxBatchBytes, err
}

// RecordInboxAppDelivery says the machine holds the one file, of size bytes, of the delivery PrepareInboxAppDelivery named.
func (s *Service) RecordInboxAppDelivery(ctx context.Context, userID, appID, deliveryID string, size int64) error {
	if _, err := s.db.SQL().ExecContext(ctx, `UPDATE phone_deliveries SET total_bytes=$4 WHERE id=$1 AND user_id=$2 AND phone_id=$3`, deliveryID, userID, appID, size); err != nil {
		return err
	}
	return s.KeepAppDelivery(ctx, userID, appID, deliveryID)
}

// KeepAppDelivery makes a delivery last as long as its machine keeps the files, called once the machine has them all: an
// upload that never finishes is forgotten soon instead. An app that already collected it leaves nothing to keep. The phone
// is woken, once for a delivery, so it collects the files also while its app is closed.
func (s *Service) KeepAppDelivery(ctx context.Context, userID, appID, deliveryID string) error {
	var address string
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var source string
		var files int
		err := tx.QueryRow(ctx, `UPDATE phone_deliveries SET expires_at=created_at+$4*interval '1 second',kept_at=$5 WHERE id=$1 AND user_id=$2 AND phone_id=$3 AND expires_at<created_at+$4*interval '1 second'
 RETURNING coalesce((SELECT p.push_address FROM`+signedInPhone+`WHERE p.id=phone_id),''),source_machine_id,file_count`,
			deliveryID, userID, appID, s.fileTransferPolicy.RetentionSeconds, s.now().UTC()).Scan(&address, &source, &files)
		if err != nil {
			return err
		}
		return s.recordAppFile(ctx, tx, "file.requested", userID, appID, source, deliveryID, files)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if address != "" && s.wakePhone != nil {
		go s.wake(context.WithoutCancel(ctx), appID, address)
	}
	// An app holding its account wait hears of the file there and collects it at once.
	_, err = s.db.SQL().ExecContext(ctx, `SELECT paperboat.publish_account_topic(ARRAY[$1::text],'inventory')`, userID)
	return err
}

// PhoneTerminal is a terminal of the phone's person that needs them or finished long work. What its program says stays
// on its machine, which the phone asks (TerminalDetailGrants).
type PhoneTerminal struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	MachineID   string    `json:"machine_id"`
	MachineName string    `json:"machine_name"`
	State       string    `json:"state"` // needs_you or done
	Since       time.Time `json:"since"`
	Workspace   string    `json:"workspace"` // the terminal's: personal or a team
}

// maxPhoneTerminals bounds one answer; the newest are told.
const maxPhoneTerminals = 20

// PhoneTerminals lists the terminals the phone session is signed in on is to tell its person about: their own, and none
// when they turned that off. Seen anywhere, a terminal leaves the list.
func (s *Service) PhoneTerminals(ctx context.Context, userID, session string) ([]PhoneTerminal, error) {
	if auth.ScopedToken(ctx).Valid {
		return nil, ErrNotFound
	}
	rows, err := s.db.Pool().Query(ctx, `SELECT t.id,t.name,m.id,m.alias,t.attention,t.attention_at,coalesce(t.owner_team_id,'personal') FROM`+signedInPhone+`
 JOIN user_machine_terminal_sessions t ON t.owner_account=p.user_id JOIN user_machines m ON m.id=t.user_machine_id
 WHERE s.id=$1 AND p.user_id=$2 AND p.terminal_notices AND t.attention<>'' AND t.attention_at IS NOT NULL AND t.deleted_at IS NULL AND t.desired_state='open' AND t.runtime_state='running'
 AND m.deleted_at IS NULL AND m.online AND machine_capability_allowed(p.user_id,m.id,'terminal') ORDER BY t.attention_at DESC,t.id LIMIT $3`, session, userID, maxPhoneTerminals)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[PhoneTerminal])
}

type phoneToWake struct{ ID, Address string }

// phonesToWake ends the statement that stores what machine $2 reported: the phones of the owners it has news for,
// unless the phone's person wants no such notices. One statement, so news is never stored without its wake.
const phonesToWake = ` SELECT p.id,p.push_address FROM` + signedInPhone + `
 WHERE p.user_id IN (SELECT owner_account FROM reported WHERE news) AND p.terminal_notices AND p.push_address IS NOT NULL AND machine_capability_allowed(p.user_id,$2,'terminal')`

// wakeBudget is the most time one wake-up takes, retries included.
const wakeBudget = time.Minute

// wake starts the app on a phone. One that cannot be woken collects its files when the app is opened. An address the
// push service no longer knows is forgotten, and the app that is open hears it has none (PushAddressMissing). Nothing
// logged names the address, the files or a name.
func (s *Service) wake(ctx context.Context, phoneID, address string) {
	ctx, cancel := context.WithTimeout(ctx, wakeBudget)
	defer cancel()
	gone, err := s.wakePhone(ctx, phoneID, address)
	if gone {
		slog.InfoContext(ctx, "the push service no longer knows the app's address", "phone_id", phoneID)
		_, err = s.db.SQL().ExecContext(ctx, `WITH forgot AS (UPDATE phones SET push_address=NULL WHERE id=$1 AND push_address=$2 RETURNING user_id)
 SELECT paperboat.publish_account_topic(ARRAY[user_id],'inventory') FROM forgot`, phoneID, address)
	}
	if err != nil {
		slog.WarnContext(ctx, "wake the app", "phone_id", phoneID, "error", err)
	}
}

// PushAddressMissing is whether the server could wake the phone session is signed in on but has no address for it:
// the app then registers with the push service again.
func (s *Service) PushAddressMissing(ctx context.Context, userID, session string) (bool, error) {
	if s.wakePhone == nil {
		return false, nil
	}
	var missing bool
	err := s.db.SQL().QueryRowContext(ctx, `SELECT p.push_address IS NULL FROM`+signedInPhone+`WHERE s.id=$1 AND s.user_id=$2`, session, userID).Scan(&missing)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	return missing, err
}

// ConfigurePhoneWaker sets what wakes a phone whose app is closed (phonewake.Waker.Wake).
func (s *Service) ConfigurePhoneWaker(wake func(ctx context.Context, phoneID, address string) (gone bool, err error)) {
	s.wakePhone = wake
}

// appDeliveryReady is a delivery d the phone may collect. An Inbox send has no size until its machine copied the file: collected
// before, the phone would hold the file to a size of 0 and refuse it, and a copy that then fails would count as received.
const appDeliveryReady = `(d.kept_at IS NOT NULL OR d.total_bytes>0)`

// AppDeliveries lists what waits for the phone session is signed in on, after dropping its expired deliveries and those
// on a machine the person may no longer use files on. Those on an online machine come first: the app collects two at a time, and one it cannot reach must not hold up the rest.
func (s *Service) AppDeliveries(ctx context.Context, userID, session string) ([]AppDelivery, error) {
	appID, err := s.PhoneOf(ctx, userID, session)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	if _, err := s.db.SQL().ExecContext(ctx, `DELETE FROM phone_deliveries d WHERE d.phone_id=$1 AND (d.expires_at<=$2 OR NOT `+appDeliveryAllowed+`)`, appID, now); err != nil {
		return nil, err
	}
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT d.id,d.source_machine_id,m.alias,d.file_count,d.total_bytes,d.expires_at
 FROM phone_deliveries d JOIN user_machines m ON m.id=d.source_machine_id
 WHERE d.phone_id=$1 AND d.user_id=$2 AND d.expires_at>$3 AND `+appDeliveryReady+` AND `+appDeliveryAllowed+` ORDER BY m.online DESC,d.created_at,d.id LIMIT $4`, appID, userID, now, maxAppDeliveries)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AppDelivery{}
	for rows.Next() {
		var d AppDelivery
		if err := rows.Scan(&d.ID, &d.MachineID, &d.MachineName, &d.FileCount, &d.TotalBytes, &d.ExpiresAt); err != nil {
			return nil, err
		}
		d.ExpiresAt = d.ExpiresAt.UTC()
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return s.allowedDeliveries(ctx, userID, appID, out)
}

// allowedDeliveries drops, for good, the deliveries on machines the policy no longer lets keep files.
func (s *Service) allowedDeliveries(ctx context.Context, userID, appID string, waiting []AppDelivery) ([]AppDelivery, error) {
	may := map[string]bool{}
	out := []AppDelivery{}
	for _, d := range waiting {
		allowed, asked := may[d.MachineID]
		if !asked {
			var err error
			if allowed, err = s.mayHoldForApp(ctx, userID, d.MachineID); err != nil {
				return nil, err
			}
			may[d.MachineID] = allowed
		}
		if allowed {
			out = append(out, d)
		} else if err := s.endAppDelivery(ctx, userID, appID, d.ID, true); err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}
	return out, nil
}

// CollectAppDelivery mints the collection of one delivery, by the phone session is signed in on, from the machine that
// holds it. The credential names the sign-in as client, the phone as source and collector, and the delivery as session,
// so the host shows it only the files held for it.
func (s *Service) CollectAppDelivery(ctx context.Context, userID, session, deliveryID string) (AppDeliveryGrant, error) {
	if s.controlSigner == nil || deliveryID == "" {
		return AppDeliveryGrant{}, ErrNotFound
	}
	appID, err := s.PhoneOf(ctx, userID, session)
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	var machineID string
	err = s.db.SQL().QueryRowContext(ctx, `UPDATE phone_deliveries d SET collected_at=$4 WHERE d.id=$1 AND d.user_id=$2 AND d.phone_id=$3 AND d.expires_at>$4 AND `+appDeliveryReady+` RETURNING d.source_machine_id`, deliveryID, userID, appID, s.now().UTC()).Scan(&machineID)
	if errors.Is(err, sql.ErrNoRows) {
		return AppDeliveryGrant{}, ErrNotFound
	}
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	machine, err := s.appHoldMachine(ctx, userID, machineID)
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	return s.appDeliveryGrant(ctx, userID, machine, deliveryID, appID, mint.CredentialInput{SourceMachineID: appID, CLIClientSessionID: session, DeliveryClientID: appID, TransferDirection: "receive"})
}

// recordAppFile writes what happened to files on their way to a phone, with the events a send between machines has.
func (s *Service) recordAppFile(ctx context.Context, tx *db.Tx, event, userID, appID, source, deliveryID string, files int) error {
	return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: event, ResourceType: "personal_inbox", ResourceID: userID,
		IdempotencyKey: event + ":" + deliveryID, Metadata: map[string]any{"machine_id": source, "count": files}, Targets: []audit.Target{{Type: "machine", ID: appID}}})
}

// FinishAppDelivery forgets a delivery of one of the user's phones: collected, or its send came to nothing.
func (s *Service) FinishAppDelivery(ctx context.Context, userID, appID, deliveryID string) error {
	return s.endAppDelivery(ctx, userID, appID, deliveryID, false)
}

func (s *Service) endAppDelivery(ctx context.Context, userID, appID, deliveryID string, canceled bool) error {
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var source string
		var files int
		var kept, collected bool
		if err := tx.QueryRow(ctx, `DELETE FROM phone_deliveries WHERE id=$1 AND user_id=$2 AND phone_id=$3 RETURNING source_machine_id,file_count,kept_at IS NOT NULL,collected_at IS NOT NULL`,
			deliveryID, userID, appID).Scan(&source, &files, &kept, &collected); err != nil {
			return err
		}
		switch {
		case collected && !canceled:
			return s.recordAppFile(ctx, tx, "file.received", userID, appID, source, deliveryID, files)
		case kept || collected:
			return s.recordAppFile(ctx, tx, "file.canceled", userID, appID, source, deliveryID, files)
		}
		return nil // an upload that never finished was no send yet
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// CancelAppDelivery forgets one send that waits for one of the user's phones; the machine that keeps it deletes it when it
// asks next which of its deliveries ended.
func (s *Service) CancelAppDelivery(ctx context.Context, userID, appID, deliveryID string) error {
	if err := s.requireApp(ctx, userID, appID); err != nil {
		return err
	}
	return s.endAppDelivery(ctx, userID, appID, deliveryID, true)
}

// appHoldMachine is appDeliveryMachine for a machine the policy lets keep files for the user's phones.
func (s *Service) appHoldMachine(ctx context.Context, userID, machineID string) (dbsqlc.UserMachine, error) {
	machine, err := s.appDeliveryMachine(ctx, userID, machineID)
	if err != nil {
		return machine, err
	}
	may, err := s.mayHoldForApp(ctx, userID, machineID)
	if err == nil && !may {
		err = teaminbox.ErrHoldRefused
	}
	return machine, err
}

// mayHoldForApp asks the policy (hold_files) of the teams through which the user reaches a machine that is not their own.
// Any machine of the team, a member's too, counts as "team" here: by default phones may use every machine they can reach.
func (s *Service) mayHoldForApp(ctx context.Context, userID, machineID string) (may bool, err error) {
	err = s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM user_machines WHERE id=$1 AND user_id=$2 AND owner_team_id IS NULL)`, machineID, userID).Scan(&may); err != nil || may {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT DISTINCT b.team_id FROM team_resource_bindings b JOIN team_members tm ON tm.team_id=b.team_id AND tm.account_id=$2 AND tm.active
 WHERE b.resource_kind='machine' AND b.resource_id=$1 AND b.active`, machineID, userID)
		if err != nil {
			return err
		}
		reached, err := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, team := range reached {
			rule, err := teams.HoldFilesTx(ctx, tx, team)
			if err != nil {
				return err
			}
			may = may || rule(policy.HoldFilesTeam)
		}
		return err
	})
	return may, err
}

// appDeliveryMachine is the machine that holds an app's files: one the user may transfer files to, online and
// receiving files (its spool is the receiving side of file transfer).
func (s *Service) appDeliveryMachine(ctx context.Context, userID, machineID string) (dbsqlc.UserMachine, error) {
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

// holdAppDelivery records (or, for a renewal of the same batch, extends) where the app collects the batch. A
// per-app advisory lock makes the count-then-insert limit exact under concurrent sends.
func (s *Service) holdAppDelivery(ctx context.Context, userID, appID, machineID, batchID string, fileCount int, totalBytes int64, now time.Time) (string, error) {
	return s.holdAppDeliveryAs(ctx, "", userID, appID, machineID, batchID, fileCount, totalBytes, now)
}

// holdAppDeliveryAs is holdAppDelivery with the delivery's id chosen by the caller (empty: a new one).
func (s *Service) holdAppDeliveryAs(ctx context.Context, wantID, userID, appID, machineID, batchID string, fileCount int, totalBytes int64, now time.Time) (string, error) {
	expires := now.Add(appDeliveryLifetime)
	var id string
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		id = ""
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('app_delivery:'||$1))`, appID); err != nil {
			return err
		}
		if wantID != "" {
			// Two apps racing for one terminal session's id: the second waits, then sees it taken (409, not a key violation).
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('app_delivery_id:'||$1))`, wantID); err != nil {
				return err
			}
		}
		err := tx.QueryRow(ctx, `UPDATE phone_deliveries SET expires_at=greatest(expires_at,$5),file_count=$6,total_bytes=$7
 WHERE phone_id=$1 AND user_id=$2 AND source_machine_id=$3 AND batch_id=$4 RETURNING id`, appID, userID, machineID, batchID, expires, fileCount, totalBytes).Scan(&id)
		if err == nil || !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var waiting int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM phone_deliveries WHERE phone_id=$1 AND expires_at>$2`, appID, now).Scan(&waiting); err != nil {
			return err
		}
		if waiting >= maxAppDeliveries {
			return ErrAppDeliveryLimit
		}
		if id = wantID; id == "" {
			id = newID("delivery")
		} else {
			// A browser delivery's id is its terminal session's: one app per session. An expired row of another app frees it.
			if _, err := tx.Exec(ctx, `DELETE FROM phone_deliveries WHERE id=$1 AND expires_at<=$2`, id, now); err != nil {
				return err
			}
			var taken bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM phone_deliveries WHERE id=$1)`, id).Scan(&taken); err != nil {
				return err
			}
			if taken {
				return ErrAppDeliveryTaken
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO phone_deliveries(id,user_id,phone_id,source_machine_id,batch_id,file_count,total_bytes,created_at,expires_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, id, userID, appID, machineID, batchID, fileCount, totalBytes, now, expires)
		return err
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// appDeliveryGrant signs one file-transfer credential on the holding machine for the delivery's session and opens
// the access session the peer network admits it by. input carries the side-specific bindings.
func (s *Service) appDeliveryGrant(ctx context.Context, userID string, machine dbsqlc.UserMachine, deliveryID, appID string, input mint.CredentialInput) (AppDeliveryGrant, error) {
	expiresAt := admission.Expiry(s.controlSigner, s.now())
	jti, accessSessionID, operationID := newID("token"), newID("session"), newID("operation")
	input.Issuer, input.Audience, input.Subject, input.JTI = s.issuer, "paperboat-machine", userID, jti
	input.IssuedAt, input.ExpiresAt, input.CredentialClass, input.Scopes = s.now().UTC(), expiresAt, "file_transfer", []string{"file:transfer"}
	input.EnvironmentID, input.MachineID, input.UserID, input.SessionID = machine.EnvironmentID, machine.ID, userID, deliveryID
	input.OperationID, input.AssignmentID = operationID, accessSessionID
	token, err := s.signProcessCredential(ctx, input)
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	if err := s.createAccessSession(ctx, dbsqlc.CreateUserMachineAccessSessionParams{
		Capabilities: []string{"files"}, OperationID: operationID, ID: accessSessionID, UserMachineID: machine.ID, UserID: userID, EnvironmentID: machine.EnvironmentID,
		CLIClientSessionID: input.CLIClientSessionID, HelperFileSessionID: jti, ExpiresAt: expiresAt,
	}); err != nil {
		return AppDeliveryGrant{}, err
	}
	return AppDeliveryGrant{
		DeliveryID: deliveryID, EnvironmentID: machine.EnvironmentID, MachineGeneration: machine.InstallationGeneration,
		Descriptor: FileTransferDescriptor{
			Endpoint: nativeFileTransferEndpoint("https://" + machine.ID), SourceMachineID: machine.ID, DestinationMachineID: appID, InitiatingUserID: userID, Policy: s.fileTransferPolicy,
			Auth: terminalprotocol.Auth{Method: "bearer", Token: token, ExpiresAt: expiresAt, Scopes: []string{"file:transfer"}, AccessSessionID: accessSessionID},
		},
	}, nil
}
