package usermachines

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

// Sending files to an app. An app hosts nothing and never listens, so a send to it is held on the sender's own
// machine or, when another of the account's apps sends it, on a machine the account owns (that host's file-transfer
// spool, keyed by a delivery id), and the app collects it from there, dialing the machine like any other client: no
// peer-network scope changes direction. app_deliveries tells the app where to look. Prior art: Taildrop sends only to
// the sender's own user's devices (~/ref/tailscale/feature/taildrop/ext.go:348
// FileTargets) and only while they are online; here the receiver pulls instead of serving.

var (
	ErrAppDeliveryLimit = errors.New("too many sends wait for this app")
	// ErrAppDeliveryTaken: the terminal session already holds files for another app (a browser delivery's id is the session's).
	ErrAppDeliveryTaken = errors.New("this terminal session holds files for another app")
)

const (
	// appOnlineWindow: the open app lists its deliveries every 20 s and the server touches a session's last use at
	// most once a minute (config CLIAuth.ClientSessionTouchInterval), so three minutes of silence means it is closed.
	appOnlineWindow     = 3 * time.Minute
	appDeliveryLifetime = 30 * time.Minute // while it uploads; renewed with every descriptor. Complete, it lasts as long as machines keep transfers.
	maxAppDeliveries    = 50               // waiting for one app
	maxAppBatchIDBytes  = 128
)

// appSessionWhere is an active device-code app session of the user ($1 the session, $2 the user).
const appSessionWhere = `id=$1 AND user_id=$2 AND device_type='app' AND state='active' AND revoked_at IS NULL
 AND user_machine_id IS NULL AND recipe_id IS NULL AND api_token_id IS NULL`

// App is one of the account's signed-in apps, as a device that can receive files. Capabilities names what it
// supports, as a machine's do, so a client shows only the actions the device has.
type App struct {
	ID           string     `json:"id"`
	Label        string     `json:"label"`
	Platform     string     `json:"platform"` // the app's operating system as it signed in ("android"), "" when unknown
	Online       bool       `json:"online"`
	LastSeenAt   *time.Time `json:"last_seen_at"`
	SignedInAt   time.Time  `json:"signed_in_at"`
	Capabilities []string   `json:"capabilities"`
	// Files and bytes held on the account's machines until this app collects them.
	WaitingFiles int      `json:"waiting_files"`
	WaitingBytes int64    `json:"waiting_bytes"`
	WaitingOn    []string `json:"waiting_on"` // those machines' names
	AppDevice
}

// AppDevice is what an app says it runs on. A field the app has not reported is left out.
type AppDevice struct {
	Model      string `json:"model,omitempty"`      // "Google Pixel 6a"
	OSVersion  string `json:"os_version,omitempty"` // "16", of App.Platform
	AppVersion string `json:"app_version,omitempty"`
}

// appColumns is an app as scanApp reads it, from cli_client_sessions s.
const appColumns = `s.id,s.client_label,s.os,s.last_used_at,s.approved_at,coalesce(s.app_model,''),coalesce(s.app_os_version,''),coalesce(s.app_version,''),
 coalesce(w.files,0),coalesce(w.bytes,0),coalesce(w.machines,'')`

// appDeliveryAllowed: the person may still use files on the machine that holds delivery d. Whoever lost that access is
// told neither the machine's name nor that something waits there.
const appDeliveryAllowed = `machine_capability_allowed(d.user_id,d.source_machine_id,'files')`

// appWaiting joins what waits for each app s.
const appWaiting = ` LEFT JOIN LATERAL (SELECT sum(d.file_count)::bigint AS files,sum(d.total_bytes)::bigint AS bytes,
 string_agg(DISTINCT m.alias,',') AS machines FROM app_deliveries d JOIN user_machines m ON m.id=d.source_machine_id
 WHERE d.app_session_id=s.id AND d.expires_at>now() AND ` + appDeliveryAllowed + `) w ON true`

func (s *Service) scanApp(scan func(...any) error, more ...any) (App, error) {
	app := App{Capabilities: []string{appCapabilityFileReceive}, WaitingOn: []string{}}
	var seen sql.NullTime
	var machines string // comma-separated: a machine's name has none
	if err := scan(append([]any{&app.ID, &app.Label, &app.Platform, &seen, &app.SignedInAt, &app.Model, &app.OSVersion, &app.AppVersion, &app.WaitingFiles, &app.WaitingBytes, &machines}, more...)...); err != nil {
		return App{}, err
	}
	if machines != "" {
		app.WaitingOn = strings.Split(machines, ",")
	}
	app.SignedInAt = app.SignedInAt.UTC()
	if seen.Valid {
		at := seen.Time.UTC()
		app.LastSeenAt, app.Online = &at, s.now().Sub(at) < appOnlineWindow
	}
	return app, nil
}

// appCapabilityFileReceive is the one capability of an app: it hosts nothing and receives files into its Inbox.
const appCapabilityFileReceive = "file_receive"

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
	EnvironmentID     string                 `json:"environment_id"`
	MachineGeneration int64                  `json:"machine_generation"`
	Descriptor        FileTransferDescriptor `json:"descriptor"`
}

// AppListOptions pages and searches the app list: Limit is 1–200, Q matches the label (case-insensitive), After is
// the previous page's next position.
type AppListOptions struct {
	Limit int
	Q     string
	After *InventoryPosition
}

// appPosition is an app's keyset position in the list order (last seen newest first, never seen last, then id):
// the sort key is the last use as a fixed-width UTC digit string, empty when never used (to_char in Apps).
func appPosition(app App) InventoryPosition {
	if app.LastSeenAt == nil {
		return InventoryPosition{ID: app.ID}
	}
	at := app.LastSeenAt.UTC()
	return InventoryPosition{Key: fmt.Sprintf("%s%06d", at.Format("20060102150405"), at.Nanosecond()/1000), ID: app.ID}
}

// Apps lists one page of the account's signed-in apps (newest last seen first) with the total of the whole
// search, and the position the next page starts after (nil on the last page).
func (s *Service) Apps(ctx context.Context, userID string, opts AppListOptions) (apps []App, total int, next *InventoryPosition, err error) {
	if opts.Limit < 1 || opts.Limit > 200 {
		return nil, 0, nil, ErrInvalidMachineName
	}
	var afterKey, afterID any
	if opts.After != nil {
		afterKey, afterID = opts.After.Key, opts.After.ID
	}
	// The window counts the whole search before the cursor narrows it, so the total is the same on every page.
	const filter = ` FROM cli_client_sessions WHERE user_id=$1 AND device_type='app' AND state='active' AND revoked_at IS NULL
 AND user_machine_id IS NULL AND recipe_id IS NULL AND api_token_id IS NULL AND $3::text IS NULL AND ($2='' OR strpos(lower(client_label),lower($2))>0)`
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT `+appColumns+`,s.total FROM (
 SELECT *,coalesce(to_char(last_used_at AT TIME ZONE 'UTC','YYYYMMDDHH24MISSUS'),'') AS k,count(*) OVER () AS total`+filter+`) s`+appWaiting+`
 WHERE $4::text IS NULL OR s.k COLLATE "C" < $4::text COLLATE "C" OR (s.k=$4::text AND s.id>$5::text)
 ORDER BY s.k COLLATE "C" DESC,s.id LIMIT $6`, userID, opts.Q, auth.ScopedToken(ctx), afterKey, afterID, opts.Limit+1)
	if err != nil {
		return nil, 0, nil, err
	}
	defer rows.Close()
	total = -1
	for rows.Next() {
		app, err := s.scanApp(rows.Scan, &total)
		if err != nil {
			return nil, 0, nil, err
		}
		apps = append(apps, app)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, nil, err
	}
	if total < 0 {
		// A page past the end has no rows to carry the window's count.
		total = 0
		if opts.After != nil {
			err = s.db.SQL().QueryRowContext(ctx, `SELECT count(*)`+filter, userID, opts.Q, auth.ScopedToken(ctx)).Scan(&total)
		}
	}
	if len(apps) > opts.Limit {
		apps = apps[:opts.Limit]
		last := appPosition(apps[opts.Limit-1])
		next = &last
	}
	if apps == nil {
		apps = []App{}
	}
	return apps, total, next, err
}

var ErrInvalidAppLabel = errors.New("invalid app name")

// GetApp is one of the account's signed-in apps, ErrNotFound when appID is not one (or was signed out).
func (s *Service) GetApp(ctx context.Context, userID, appID string) (App, error) {
	app, err := s.scanApp(s.db.SQL().QueryRowContext(ctx, `SELECT `+appColumns+` FROM (SELECT * FROM cli_client_sessions WHERE `+appSessionWhere+`) s`+appWaiting, appID, userID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return App{}, ErrNotFound
	}
	return app, err
}

// maxAppDeviceField bounds one reported field: a phone's model or version is a few words.
const maxAppDeviceField = 120

var ErrInvalidAppDevice = errors.New("invalid app device details")

// SetAppDevice stores what the calling app says it runs on. The console only shows it; nothing is decided by it.
func (s *Service) SetAppDevice(ctx context.Context, userID, appID string, device AppDevice) error {
	for _, field := range []*string{&device.Model, &device.OSVersion, &device.AppVersion} {
		*field = strings.TrimSpace(*field)
		if len(*field) > maxAppDeviceField || !utf8.ValidString(*field) || strings.IndexFunc(*field, unicode.IsControl) >= 0 {
			return ErrInvalidAppDevice
		}
	}
	result, err := s.db.SQL().ExecContext(ctx, `UPDATE cli_client_sessions SET app_model=nullif($3,''),app_os_version=nullif($4,''),app_version=nullif($5,'') WHERE `+appSessionWhere,
		appID, userID, device.Model, device.OSVersion, device.AppVersion)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// RenameApp names one of the account's apps. The name is shown, not addressed (a phone has no hostname), so it keeps
// its spaces and capitals; it is trimmed, not blank, free of control characters and at most maxBytes long, as the
// label an app sends when it signs in (auth.DeviceService.Authorize).
func (s *Service) RenameApp(ctx context.Context, userID, appID, label string, maxBytes int) (App, error) {
	label = strings.TrimSpace(label)
	if label == "" || len(label) > maxBytes || !utf8.ValidString(label) || strings.IndexFunc(label, unicode.IsControl) >= 0 {
		return App{}, ErrInvalidAppLabel
	}
	result, err := s.db.SQL().ExecContext(ctx, `UPDATE cli_client_sessions SET client_label=$3 WHERE `+appSessionWhere, appID, userID, label)
	if err != nil {
		return App{}, err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return App{}, ErrNotFound
	}
	return s.GetApp(ctx, userID, appID)
}

// SendToApp mints the sender's upload of one batch into a machine's spool, held for the app, which must be the same
// account's. The sender runs on machineID, or is itself one of the account's apps: an app hosts nothing, so it uploads
// to a machine the account owns, as its own endpoint. Everything is checked again on every renewal. The machine must
// receive files.
func (s *Service) SendToApp(ctx context.Context, userID, machineID, appID, cliClientSessionID, batchID string, fileCount int, intent TransferIntent) (AppDeliveryGrant, error) {
	if s.controlSigner == nil || machineID == "" || appID == "" || cliClientSessionID == "" || appID == cliClientSessionID || batchID == "" || len(batchID) > maxAppBatchIDBytes || fileCount < 1 ||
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
		if err := s.requireApp(ctx, userID, cliClientSessionID); err != nil {
			return AppDeliveryGrant{}, err
		}
		if err := s.requireOwnMachine(ctx, userID, machineID); err != nil {
			return AppDeliveryGrant{}, err
		}
		source = cliClientSessionID
	}
	// The descriptor routes' own source gate: a token or recipe session sends only from the machine it is bound to.
	if err := s.descriptorSourceAllowed(ctx, userID, source, cliClientSessionID, appID, "files"); err != nil {
		return AppDeliveryGrant{}, err
	}
	if err := s.requireApp(ctx, userID, appID); err != nil {
		return AppDeliveryGrant{}, err
	}
	machine, err := s.appDeliveryMachine(ctx, userID, machineID)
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
	if app, err := s.appSession(ctx, userID, appID); err != nil {
		return err
	} else if !app {
		return ErrNotFound
	}
	return nil
}

// BrowserAppDelivery is where the console uploads what an app will collect: the delivery, which is the terminal
// session whose encrypted connection carries the upload, and the machine holding it.
type BrowserAppDelivery struct {
	DeliveryID string `json:"delivery_id"`
	MachineID  string `json:"machine_id"`
}

// maxBrowserDeliveryFiles is app_deliveries.file_count's bound (migration 573).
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
	if _, err := s.appDeliveryMachine(ctx, userID, machineID); err != nil {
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
// Only the machine knows the file's size, so it enforces maxBytes, the policy's Automatic bound.
func (s *Service) PrepareInboxAppDelivery(ctx context.Context, userID, appID, machineID string) (deliveryID string, maxBytes int64, err error) {
	if err := s.requireApp(ctx, userID, appID); err != nil {
		return "", 0, err
	}
	if _, err := s.appDeliveryMachine(ctx, userID, machineID); err != nil {
		return "", 0, err
	}
	id := newID("delivery")
	id, err = s.holdAppDeliveryAs(ctx, id, userID, appID, machineID, id, 1, 0, s.now().UTC())
	return id, s.fileTransferPolicy.AutomaticMaxBatchBytes, err
}

// RecordInboxAppDelivery says the machine holds the one file, of size bytes, of the delivery PrepareInboxAppDelivery named.
func (s *Service) RecordInboxAppDelivery(ctx context.Context, userID, appID, deliveryID string, size int64) error {
	if _, err := s.db.SQL().ExecContext(ctx, `UPDATE app_deliveries SET total_bytes=$4 WHERE id=$1 AND user_id=$2 AND app_session_id=$3`, deliveryID, userID, appID, size); err != nil {
		return err
	}
	return s.KeepAppDelivery(ctx, userID, appID, deliveryID)
}

// KeepAppDelivery makes a delivery last as long as its machine keeps the files, called once the machine has them all: an
// upload that never finishes is forgotten soon instead. An app that already collected it leaves nothing to keep.
func (s *Service) KeepAppDelivery(ctx context.Context, userID, appID, deliveryID string) error {
	_, err := s.db.SQL().ExecContext(ctx, `UPDATE app_deliveries SET expires_at=greatest(expires_at,created_at+$4*interval '1 second') WHERE id=$1 AND user_id=$2 AND app_session_id=$3`,
		deliveryID, userID, appID, s.fileTransferPolicy.RetentionSeconds)
	return err
}

// AppDeliveries lists what waits for this app, after dropping its expired deliveries and those on a machine the person
// may no longer use files on. Those on an online machine come
// first: the app collects two at a time, and one it cannot reach must not hold up the rest.
func (s *Service) AppDeliveries(ctx context.Context, userID, appID string) ([]AppDelivery, error) {
	if app, err := s.appSession(ctx, userID, appID); err != nil {
		return nil, err
	} else if !app {
		return nil, ErrNotFound
	}
	now := s.now().UTC()
	if _, err := s.db.SQL().ExecContext(ctx, `DELETE FROM app_deliveries d WHERE d.app_session_id=$1 AND (d.expires_at<=$2 OR NOT `+appDeliveryAllowed+`)`, appID, now); err != nil {
		return nil, err
	}
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT d.id,d.source_machine_id,m.alias,d.file_count,d.total_bytes,d.expires_at
 FROM app_deliveries d JOIN user_machines m ON m.id=d.source_machine_id
 WHERE d.app_session_id=$1 AND d.user_id=$2 AND d.expires_at>$3 AND `+appDeliveryAllowed+` ORDER BY m.online DESC,d.created_at,d.id LIMIT $4`, appID, userID, now, maxAppDeliveries)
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
	return out, rows.Err()
}

// CollectAppDelivery mints this app's collection of one delivery from the machine that holds it. The credential
// names the app (its session) as client and source and the delivery as session, so the host shows it only the
// files held for it.
func (s *Service) CollectAppDelivery(ctx context.Context, userID, appID, deliveryID string) (AppDeliveryGrant, error) {
	if s.controlSigner == nil || deliveryID == "" {
		return AppDeliveryGrant{}, ErrNotFound
	}
	if app, err := s.appSession(ctx, userID, appID); err != nil {
		return AppDeliveryGrant{}, err
	} else if !app {
		return AppDeliveryGrant{}, ErrNotFound
	}
	var machineID string
	err := s.db.SQL().QueryRowContext(ctx, `SELECT source_machine_id FROM app_deliveries WHERE id=$1 AND user_id=$2 AND app_session_id=$3 AND expires_at>$4`, deliveryID, userID, appID, s.now().UTC()).Scan(&machineID)
	if errors.Is(err, sql.ErrNoRows) {
		return AppDeliveryGrant{}, ErrNotFound
	}
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	machine, err := s.appDeliveryMachine(ctx, userID, machineID)
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	return s.appDeliveryGrant(ctx, userID, machine, deliveryID, appID, mint.CredentialInput{SourceMachineID: appID, CLIClientSessionID: appID, TransferDirection: "receive"})
}

// FinishAppDelivery forgets a delivery the app has collected.
func (s *Service) FinishAppDelivery(ctx context.Context, userID, appID, deliveryID string) error {
	result, err := s.db.SQL().ExecContext(ctx, `DELETE FROM app_deliveries WHERE id=$1 AND user_id=$2 AND app_session_id=$3`, deliveryID, userID, appID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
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
		err := tx.QueryRow(ctx, `UPDATE app_deliveries SET expires_at=greatest(expires_at,$5),file_count=$6,total_bytes=$7
 WHERE app_session_id=$1 AND user_id=$2 AND source_machine_id=$3 AND batch_id=$4 RETURNING id`, appID, userID, machineID, batchID, expires, fileCount, totalBytes).Scan(&id)
		if err == nil || !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var waiting int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM app_deliveries WHERE app_session_id=$1 AND expires_at>$2`, appID, now).Scan(&waiting); err != nil {
			return err
		}
		if waiting >= maxAppDeliveries {
			return ErrAppDeliveryLimit
		}
		if id = wantID; id == "" {
			id = newID("delivery")
		} else {
			// A browser delivery's id is its terminal session's: one app per session. An expired row of another app frees it.
			if _, err := tx.Exec(ctx, `DELETE FROM app_deliveries WHERE id=$1 AND expires_at<=$2`, id, now); err != nil {
				return err
			}
			var taken bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_deliveries WHERE id=$1)`, id).Scan(&taken); err != nil {
				return err
			}
			if taken {
				return ErrAppDeliveryTaken
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO app_deliveries(id,user_id,app_session_id,source_machine_id,batch_id,file_count,total_bytes,created_at,expires_at)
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
