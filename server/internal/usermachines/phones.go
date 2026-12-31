package usermachines

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/phonewake"
	"github.com/pinksaucepasta/paperboat/shared/devicetype"
)

// A phone is a machine of the account: it is in the machine list, has a machine id and is addressed by it. It hosts
// nothing, so it has no user_machines row; what it can do is in its capabilities (it receives files).
// A scoped API token never sees one, whatever machines its scope covers: every read and change here asks for none.

// Phone is what only a phone has: what it says it runs on, and what waits for it on the account's machines.
type Phone struct {
	PhoneDevice
	SignedInAt   time.Time `json:"signed_in_at"`
	WaitingFiles int       `json:"waiting_files"`
	WaitingBytes int64     `json:"waiting_bytes"`
	WaitingOn    []string  `json:"waiting_on"` // those machines' names
	// Waiting is each send that waits, oldest first.
	Waiting []WaitingDelivery `json:"waiting"`
}

// WaitingDelivery is a send as its sender sees it wait.
type WaitingDelivery struct {
	AppDelivery
	// MachineOnline: the machine that keeps the files is on.
	MachineOnline bool `json:"machine_online"`
	// Overdue: the phone was woken more than collectWithin ago and is not taking the files.
	Overdue bool `json:"overdue"`
}

// collectWithin is how long a woken phone has to start collecting before its sender reads that it is waited for.
const collectWithin = time.Minute

// PhoneDevice is what a phone says it runs on. A field it has not reported is left out.
type PhoneDevice struct {
	Model      string `json:"model,omitempty"`      // "Google Pixel 6a"
	OSVersion  string `json:"os_version,omitempty"` // "16", of the machine's platform
	AppVersion string `json:"app_version,omitempty"`
	// PushAddress is where the server wakes the closed app (phonewake); only reported, never shown.
	PushAddress string `json:"push_address,omitempty"`
	// TerminalNotices is whether its person wants to be told when a terminal needs them; left out, it stays.
	TerminalNotices *bool `json:"terminal_notices,omitempty"`
	// Offline is the app's goodbye (PhoneGoodbye): it carries nothing else.
	Offline bool `json:"offline,omitempty"`
}

// signedInPhone joins a phone p to its current sign-in s. The phone's machine id names it; only s gives it access.
const signedInPhone = ` phones p JOIN cli_client_sessions s ON s.id=p.session_id AND s.user_id=p.user_id AND s.device_type='app'
 AND s.state='active' AND s.revoked_at IS NULL AND s.user_machine_id IS NULL AND s.recipe_id IS NULL AND s.api_token_id IS NULL `

// PhoneOf is the machine id of the phone that session is the user's active sign-in on, ErrNotFound when it is none.
func (s *Service) PhoneOf(ctx context.Context, userID, session string) (string, error) {
	return s.phoneField(ctx, `SELECT p.id FROM`+signedInPhone+`WHERE s.id=$1 AND s.user_id=$2`, session, userID)
}

// PhoneName is the name of one of the user's signed-in phones, ErrNotFound when machineID is none of them.
func (s *Service) PhoneName(ctx context.Context, userID, machineID string) (string, error) {
	return s.phoneField(ctx, `SELECT p.name FROM`+signedInPhone+`WHERE p.id=$1 AND p.user_id=$2`, machineID, userID)
}

// PhoneSession is the active sign-in on one of the user's phones: revoking it removes the phone.
func (s *Service) PhoneSession(ctx context.Context, userID, machineID string) (string, error) {
	return s.phoneField(ctx, `SELECT s.id FROM`+signedInPhone+`WHERE p.id=$1 AND p.user_id=$2`, machineID, userID)
}

func (s *Service) phoneField(ctx context.Context, query string, args ...any) (string, error) {
	if auth.ScopedToken(ctx).Valid {
		return "", ErrNotFound
	}
	var value string
	err := s.db.SQL().QueryRowContext(ctx, query, args...).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return value, err
}

// phoneOnline: a phone is online as a computer is (migration 796): a server process holds its account wait, or did a
// moment ago, until the offline sweep. The open app holds that wait, and so does the app off screen while its VPN is on.
const phoneOnline = `(p.presence_server IS NOT NULL OR p.seen_at IS NOT NULL)`

// phoneGoodbyeGrace is how long a phone that said goodbye still reads as online: a short switch to another app comes
// back within it and changes nothing.
const phoneGoodbyeGrace = 5 * time.Second

// phones reads the user's signed-in phones among ids as machines; late is collectWithin ago.
func phones(ctx context.Context, tx *db.Tx, userID string, ids []string, late time.Time) ([]UserMachine, error) {
	if auth.ScopedToken(ctx).Valid {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT p.id,p.name,p.os,`+phoneOnline+`,s.last_used_at,s.approved_at,
 coalesce(p.model,''),coalesce(p.os_version,''),coalesce(p.app_version,''),coalesce(w.files,0),coalesce(w.bytes,0),coalesce(w.machines,''),coalesce(w.waiting,'[]'),
 coalesce((SELECT json_agg(t.tag ORDER BY t.tag) FROM workspace_policy_tags t JOIN workspace_policies o ON o.id=t.policy_id WHERE o.owner_account=p.user_id AND t.machine_id=p.id),'[]'),p.device_type_override FROM`+signedInPhone+`
 LEFT JOIN LATERAL (SELECT sum(d.file_count)::bigint AS files,sum(d.total_bytes)::bigint AS bytes,string_agg(DISTINCT m.alias,',') AS machines,
   json_agg(json_build_object('id',d.id,'machine_id',m.id,'machine_name',m.alias,'file_count',d.file_count,'total_bytes',d.total_bytes,'expires_at',d.expires_at,'machine_online',m.online,
    'overdue',coalesce(d.kept_at<$3 AND (d.collected_at IS NULL OR NOT `+phoneOnline+`),false)) ORDER BY d.created_at,d.id) AS waiting
  FROM phone_deliveries d JOIN user_machines m ON m.id=d.source_machine_id WHERE d.phone_id=p.id AND d.expires_at>now() AND `+appDeliveryAllowed+`) w ON true
 WHERE p.user_id=$1 AND p.id=ANY($2::text[])`, userID, ids, late)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UserMachine{}
	for rows.Next() {
		// The schema's fixed values of what a phone does not have: a host service, a worker, a seat.
		m := UserMachine{Ownership: "personal", OwnerAccount: userID, CanManage: true, Permissions: []string{"files"}, DeviceType: devicetype.Phone, DeviceTypeDetected: devicetype.Phone,
			State: "offline", SeatState: "none", RuntimeVersions: json.RawMessage(`{}`), Capabilities: mapCapabilities([]string{"file_receive"}, []string{"file_receive"}),
			Availability:       AvailabilityPolicy{Schema: AvailabilityPolicySchemaV1, DesiredMode: "allow_sleep", Status: "unsupported", UpdateHealth: "unknown"},
			RuntimeDiagnostics: RuntimeDiagnostics{WorkerGeneration: 1, WorkerServiceScope: "unknown", ConnectorState: "unavailable"},
			Phone:              &Phone{WaitingOn: []string{}}}
		var waiting, tags []byte
		var lastUsed sql.NullTime
		var machines string // comma-separated: a machine's name has none
		if err := rows.Scan(&m.ID, &m.Alias, &m.Platform, &m.Online, &lastUsed, &m.Phone.SignedInAt, &m.Phone.Model, &m.Phone.OSVersion, &m.Phone.AppVersion,
			&m.Phone.WaitingFiles, &m.Phone.WaitingBytes, &machines, &waiting, &tags, &m.DeviceTypeOverride); err != nil {
			return nil, err
		}
		if m.DeviceTypeOverride != nil {
			m.DeviceType = *m.DeviceTypeOverride
		}
		if err := json.Unmarshal(waiting, &m.Phone.Waiting); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(tags, &m.Tags); err != nil {
			return nil, err
		}
		m.Phone.SignedInAt = m.Phone.SignedInAt.UTC()
		if machines != "" {
			m.Phone.WaitingOn = strings.Split(machines, ",")
		}
		if lastUsed.Valid {
			at := lastUsed.Time.UTC()
			m.LastSeenAt = &at
		}
		if m.Online {
			m.State = "online"
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Phone is one of the user's signed-in phones, ErrNotFound when machineID is none of them.
func (s *Service) Phone(ctx context.Context, userID, machineID string) (UserMachine, error) {
	var found []UserMachine
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		found, err = phones(ctx, tx, userID, []string{machineID}, s.now().UTC().Add(-collectWithin))
		return err
	})
	if err != nil {
		return UserMachine{}, err
	}
	if len(found) == 0 {
		return UserMachine{}, ErrNotFound
	}
	return found[0], nil
}

// maxPhoneDeviceField bounds one reported field: a phone's model or version is a few words.
const maxPhoneDeviceField = 120

var (
	ErrInvalidPhoneDevice = errors.New("invalid phone details")
	ErrInvalidPhoneName   = errors.New("invalid phone name")
)

// SetPhoneDevice stores what a phone says it runs on; session must be the phone's own sign-in. The console only shows
// it; nothing is decided by it. A report without a push address keeps the one before: the app reports as it starts, and
// learns its address later.
func (s *Service) SetPhoneDevice(ctx context.Context, userID, session, machineID string, device PhoneDevice) error {
	if device.Offline {
		if device != (PhoneDevice{Offline: true}) {
			return ErrInvalidPhoneDevice
		}
		return s.phoneGoodbye(ctx, userID, session, machineID)
	}
	for _, field := range []*string{&device.Model, &device.OSVersion, &device.AppVersion} {
		*field = strings.TrimSpace(*field)
		if len(*field) > maxPhoneDeviceField || !utf8.ValidString(*field) || strings.IndexFunc(*field, unicode.IsControl) >= 0 {
			return ErrInvalidPhoneDevice
		}
	}
	if address := device.PushAddress; address != "" && !phonewake.ValidAddress(address) {
		return ErrInvalidPhoneDevice
	}
	if auth.ScopedToken(ctx).Valid {
		return ErrNotFound
	}
	var wake bool // a new address while files wait for it
	err := s.db.SQL().QueryRowContext(ctx, `WITH was AS (SELECT id,push_address FROM phones WHERE id IN (SELECT p.id FROM`+signedInPhone+`WHERE p.id=$1 AND p.user_id=$2 AND s.id=$6) FOR UPDATE)
 UPDATE phones SET model=nullif($3,''),os_version=nullif($4,''),app_version=nullif($5,''),push_address=coalesce(nullif($7,''),phones.push_address),terminal_notices=coalesce($8,phones.terminal_notices) FROM was WHERE phones.id=was.id
 RETURNING $7<>'' AND was.push_address IS DISTINCT FROM $7 AND EXISTS(SELECT 1 FROM phone_deliveries d WHERE d.phone_id=was.id AND d.kept_at IS NOT NULL AND d.expires_at>now())`,
		machineID, userID, device.Model, device.OSVersion, device.AppVersion, session, device.PushAddress, device.TerminalNotices).Scan(&wake)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err == nil && wake && s.wakePhone != nil {
		go s.wake(context.WithoutCancel(ctx), machineID, device.PushAddress)
	}
	return err
}

// phoneGoodbye: the app left the screen with its VPN off. The offline sweep takes the phone phoneGoodbyeGrace from now,
// unless its wait comes back first.
func (s *Service) phoneGoodbye(ctx context.Context, userID, session, machineID string) error {
	return s.updatePhone(ctx, `UPDATE phones SET presence_server=NULL,seen_at=CASE WHEN presence_server IS NULL AND seen_at IS NULL THEN NULL ELSE $4::timestamptz END
 WHERE id IN (SELECT p.id FROM`+signedInPhone+`WHERE p.id=$1 AND p.user_id=$2 AND s.id=$3)`, machineID, userID, session, s.now().UTC().Add(phoneGoodbyeGrace-s.policy.OfflineAfter))
}

// UpdatePhone names one of the account's phones and/or sets the icon chosen for it (devicetype.Valid; "" = Automatic),
// all of it or none. The name is shown, not addressed (a phone has no hostname), so it keeps its spaces and capitals; it
// is trimmed, not blank, free of control characters and at most maxBytes long, as the label a phone sends when it signs
// in (auth.DeviceService.Authorize).
func (s *Service) UpdatePhone(ctx context.Context, userID, machineID string, name, deviceType *string, maxBytes int) (UserMachine, error) {
	if name != nil {
		clean := strings.TrimSpace(*name)
		if clean == "" || len(clean) > maxBytes || !utf8.ValidString(clean) || strings.IndexFunc(clean, unicode.IsControl) >= 0 {
			return UserMachine{}, ErrInvalidPhoneName
		}
		name = &clean
	}
	if deviceType != nil && *deviceType != "" && !devicetype.Valid(*deviceType) {
		return UserMachine{}, ErrInvalidDeviceType
	}
	if err := s.updatePhone(ctx, `WITH changed AS (UPDATE phones SET name=coalesce($3,name),
 device_type_override=CASE WHEN $4::text IS NULL THEN device_type_override ELSE nullif($4,'') END
 WHERE id IN (SELECT p.id FROM`+signedInPhone+`WHERE p.id=$1 AND p.user_id=$2) RETURNING user_id)
 SELECT paperboat.publish_account_topic(ARRAY[user_id],'inventory') FROM changed`, machineID, userID, name, deviceType); err != nil {
		return UserMachine{}, err
	}
	return s.Phone(ctx, userID, machineID)
}

func (s *Service) updatePhone(ctx context.Context, query string, args ...any) error {
	if auth.ScopedToken(ctx).Valid {
		return ErrNotFound
	}
	result, err := s.db.SQL().ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
