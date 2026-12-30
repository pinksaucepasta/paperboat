package usermachines

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/helperruntime"
	"github.com/pinksaucepasta/paperboat/server/internal/machineaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/machinealias"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/naming"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/devicetype"
	"github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/sessionname"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

func oneShotToken(size int) string {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// ReserveBandwidth atomically grants capacity from the machine's included
// period allowance and then the owner's paid top-ups. It intentionally grants
// a partial amount when the requested window crosses exhaustion; the caller
// must stop forwarding once that grant is consumed.
func (s *Service) ReserveBandwidth(ctx context.Context, userMachineID string, requestedBytes int64) (BandwidthReservation, error) {
	if strings.TrimSpace(userMachineID) == "" {
		return BandwidthReservation{}, ErrNotFound
	}
	if requestedBytes <= 0 {
		return BandwidthReservation{}, ErrInvalidBandwidth
	}
	var reservation BandwidthReservation
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		machine, err := tx.Queries().GetUserMachineForBandwidthUpdate(ctx, strings.TrimSpace(userMachineID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		reservation, err = s.reserveBandwidthForMachineTx(ctx, tx, machine, requestedBytes, s.now().UTC(), true)
		return err
	})
	return reservation, err
}

// DebitEnvironmentBandwidthTx reconciles trusted edge usage against a Machine
// environment inside the caller's transaction. Trusted reports are charged at
// the time their interval ended and remain chargeable after a machine disconnects
// or releases its seat.
func (s *Service) DebitEnvironmentBandwidthTx(ctx context.Context, tx *db.Tx, environmentID string, bytes int64, now time.Time) (int64, bool, error) {
	if tx == nil || strings.TrimSpace(environmentID) == "" || bytes <= 0 {
		return 0, false, ErrInvalidBandwidth
	}
	machine, err := tx.Queries().GetUserMachineForEnvironmentBandwidthUpdate(ctx, strings.TrimSpace(environmentID))
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	reservation, err := s.reserveBandwidthForMachineTx(ctx, tx, machine, bytes, now.UTC(), false)
	return reservation.GrantedBytes, reservation.Exhausted, err
}

func (s *Service) reserveBandwidthForMachineTx(ctx context.Context, tx *db.Tx, machine dbsqlc.UserMachine, requestedBytes int64, now time.Time, requireActiveMachine bool) (BandwidthReservation, error) {
	if requireActiveMachine && (machine.State != "online" || !slices.Contains(machine.ObservedCapabilities, "file_receive")) {
		return BandwidthReservation{}, ErrBandwidthDenied
	}
	period, err := s.ensureCurrentBandwidthPeriodAt(ctx, tx, machine, now)
	if err != nil {
		return BandwidthReservation{}, err
	}
	reservation := BandwidthReservation{}
	remaining := requestedBytes
	includedAvailable := period.IncludedBytes - period.ConsumedIncludedBytes
	if includedAvailable > 0 {
		consume := minInt64(remaining, includedAvailable)
		rows, err := tx.Queries().ConsumeUserMachineIncludedBandwidth(ctx, dbsqlc.ConsumeUserMachineIncludedBandwidthParams{UserMachineID: period.UserMachineID, PeriodStart: period.PeriodStart, Bytes: consume})
		if err != nil || rows != 1 {
			if err != nil {
				return BandwidthReservation{}, err
			}
			return BandwidthReservation{}, ErrBandwidthDenied
		}
		remaining -= consume
		reservation.GrantedBytes += consume
	}
	if remaining > 0 {
		topups, err := tx.Queries().ListActiveUserMachineTopupsForUpdate(ctx, machine.UserID)
		if err != nil {
			return BandwidthReservation{}, err
		}
		for _, topup := range topups {
			if remaining == 0 {
				break
			}
			consume := minInt64(remaining, topup.RemainingBytes)
			rows, err := tx.Queries().ConsumeUserMachineTopup(ctx, dbsqlc.ConsumeUserMachineTopupParams{ID: topup.ID, Bytes: consume})
			if err != nil || rows != 1 {
				if err != nil {
					return BandwidthReservation{}, err
				}
				return BandwidthReservation{}, ErrBandwidthDenied
			}
			remaining -= consume
			reservation.GrantedBytes += consume
		}
	}
	if reservation.GrantedBytes > 0 {
		topupBytes := reservation.GrantedBytes - minInt64(reservation.GrantedBytes, includedAvailable)
		rows, err := tx.Queries().RecordUserMachineTopupConsumption(ctx, dbsqlc.RecordUserMachineTopupConsumptionParams{UserMachineID: period.UserMachineID, PeriodStart: period.PeriodStart, Bytes: topupBytes})
		if err != nil || rows != 1 {
			if err != nil {
				return BandwidthReservation{}, err
			}
			return BandwidthReservation{}, ErrBandwidthDenied
		}
	}
	reservation.Exhausted = remaining > 0
	return reservation, nil
}

func (s *Service) ensureCurrentBandwidthPeriodAt(ctx context.Context, tx *db.Tx, machine dbsqlc.UserMachine, now time.Time) (dbsqlc.UserMachineBandwidthPeriod, error) {
	entitlement, err := tx.Queries().GetUserMachineEntitlementForUpdate(ctx, machine.UserID)
	if errors.Is(err, sql.ErrNoRows) {
		return dbsqlc.UserMachineBandwidthPeriod{}, ErrBandwidthDenied
	}
	if err != nil {
		return dbsqlc.UserMachineBandwidthPeriod{}, err
	}
	if entitlement.State != "active" || !now.Before(entitlement.CurrentPeriodEnd) || now.Before(entitlement.CurrentPeriodStart) {
		return dbsqlc.UserMachineBandwidthPeriod{}, ErrBandwidthDenied
	}
	return tx.Queries().UpsertUserMachineBandwidthPeriod(ctx, dbsqlc.UpsertUserMachineBandwidthPeriodParams{UserMachineID: machine.ID, PeriodStart: entitlement.CurrentPeriodStart, PeriodEnd: entitlement.CurrentPeriodEnd, IncludedBytes: entitlement.AllowanceBytes})
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func (s *Service) List(ctx context.Context, userID string, limit, offset int) ([]UserMachine, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	workspaceSet, workspaceTeamID := machineaccess.WorkspaceTeam(ctx)
	var rows []dbsqlc.UserMachine
	var err error
	if workspaceSet {
		rows, err = s.db.Queries().ListUserMachinesInWorkspaceForUser(ctx, dbsqlc.ListUserMachinesInWorkspaceForUserParams{UserID: userID, WorkspaceSet: true, WorkspaceTeamID: workspaceTeamID, PageLimit: int32(limit), PageOffset: int32(offset)})
	} else {
		rows, err = s.db.Queries().ListUserMachinesForUser(ctx, dbsqlc.ListUserMachinesForUserParams{UserID: userID, PageLimit: int32(limit), PageOffset: int32(offset)})
	}
	if err != nil {
		return nil, 0, err
	}
	var total int32
	if workspaceSet {
		total, err = s.db.Queries().CountUserMachinesInWorkspaceForUser(ctx, dbsqlc.CountUserMachinesInWorkspaceForUserParams{UserID: userID, WorkspaceSet: true, WorkspaceTeamID: workspaceTeamID})
	} else {
		total, err = s.db.Queries().CountUserMachinesForUser(ctx, userID)
	}
	if err != nil {
		return nil, 0, err
	}
	out := make([]UserMachine, 0, len(rows))
	for _, row := range rows {
		out = append(out, mapMachine(row))
	}
	items := make([]*UserMachine, len(out))
	for i := range out {
		items[i] = &out[i]
	}
	if err := s.describeMachineAccess(ctx, userID, items...); err != nil {
		return nil, 0, err
	}
	return out, int(total), nil
}

func (s *Service) Get(ctx context.Context, userID, userMachineID string) (UserMachine, error) {
	workspaceSet, workspaceTeamID := machineaccess.WorkspaceTeam(ctx)
	var row dbsqlc.UserMachine
	var err error
	if workspaceSet {
		row, err = s.db.Queries().GetVisibleUserMachineInWorkspace(ctx, dbsqlc.GetVisibleUserMachineInWorkspaceParams{ID: userMachineID, UserID: userID, WorkspaceSet: true, WorkspaceTeamID: workspaceTeamID})
	} else {
		row, err = s.db.Queries().GetVisibleUserMachine(ctx, dbsqlc.GetVisibleUserMachineParams{ID: userMachineID, UserID: userID})
	}
	if errors.Is(err, sql.ErrNoRows) {
		return UserMachine{}, ErrNotFound
	}
	if err != nil {
		return UserMachine{}, err
	}
	item := mapMachine(row)
	if err := s.describeMachineAccess(ctx, userID, &item); err != nil {
		return UserMachine{}, err
	}
	return item, nil
}

// PairingOwner returns the account a pending pairing token enrols its machine into, and that account's email. The
// elevated installer asks before it hands the token on, so only a pending, unexpired token answers: a claimed or old
// (possibly leaked) install command reveals nothing.
func (s *Service) PairingOwner(ctx context.Context, token string) (string, string, error) {
	hash := enrollmentTokenHash(token)
	var accountID, email, state string
	var expires time.Time
	err := s.db.SQL().QueryRowContext(ctx, `SELECT p.bootstrap_owner_account, u.primary_email, p.installation_state, p.expires_at
	 FROM paperboat.user_machine_pairings p JOIN paperboat.users u ON u.id = p.bootstrap_owner_account
	 WHERE p.bootstrap_token_hash = $1 AND u.status = 'active'`, hash[:]).Scan(&accountID, &email, &state, &expires)
	switch {
	case errors.Is(err, sql.ErrNoRows), err == nil && (state == "cancelled" || state == "revoked" || state == "deleted"):
		return "", "", ErrEnrollmentTokenInvalid
	case err != nil:
		return "", "", err
	case state == "expired" || !s.now().UTC().Before(expires):
		return "", "", ErrEnrollmentTokenExpired
	case state != "awaiting_bootstrap":
		return "", "", ErrEnrollmentTokenUsed
	}
	return accountID, email, nil
}

// PairedMachine is a pairing whose token was used: who made the install command, the machine it enrolled and the account
// that machine is kept under. An admin who sets up a team's machine again is not that account.
type PairedMachine struct{ AccountID, Email, MachineID, MachineAccountID string }

// PairedMachine answers for a token until it expires, as long as its machine stays: an old command reveals nothing.
func (s *Service) PairedMachine(ctx context.Context, token string) (out PairedMachine, err error) {
	hash := enrollmentTokenHash(token)
	err = s.db.SQL().QueryRowContext(ctx, `SELECT u.id,u.primary_email,m.id,m.user_id
	 FROM paperboat.user_machine_pairings p JOIN paperboat.users u ON u.id=p.bootstrap_owner_account AND u.status='active'
	 JOIN paperboat.user_machines m ON m.id=p.user_machine_id AND m.deleted_at IS NULL AND m.revoked_at IS NULL
	 WHERE p.bootstrap_token_hash=$1 AND p.state='consumed' AND p.expires_at>$2`, hash[:], s.now().UTC()).Scan(&out.AccountID, &out.Email, &out.MachineID, &out.MachineAccountID)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrEnrollmentTokenInvalid
	}
	return out, err
}

// RemovedBy reports whether the machine record was removed or revoked and userID is the account that enrolled it:
// a soft-removed row, or the final-delete audit event written for the account that owned the row. A live machine
// the caller can merely not see (left the team, binding revoked, no grant), another account's machine and an
// unknown id are all false, so the answer never leaks existence and never calls a live machine removed.
func (s *Service) RemovedBy(ctx context.Context, userID, userMachineID string) (bool, error) {
	var removed bool
	err := s.db.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.user_machines WHERE id=$1 AND user_id=$2 AND (deleted_at IS NOT NULL OR revoked_at IS NOT NULL))
 OR EXISTS(SELECT 1 FROM paperboat.audit_events WHERE event_type='machine.deleted' AND resource_type='user_machine' AND resource_id=$1 AND actor_user_id=$2)`, userMachineID, userID).Scan(&removed)
	return removed, err
}

// auditRename records a name change made by pb setup or a re-pair with the console rename's event.
func (s *Service) auditRename(ctx context.Context, tx *db.Tx, userID, previous string, row dbsqlc.UserMachine) error {
	if row.Alias == previous {
		return nil
	}
	return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "machine.renamed", ResourceType: "user_machine", ResourceID: row.ID, IdempotencyKey: "machine.renamed:" + row.ID + ":" + strconv.FormatInt(row.Version, 10), Metadata: map[string]any{"alias": row.Alias, "version": row.Version},
		Changes: []audit.Change{{Field: "name", Before: previous, After: row.Alias}}})
}

func (s *Service) Rename(ctx context.Context, userID, userMachineID, alias string) (UserMachine, error) {
	return s.Update(ctx, userID, userMachineID, &alias, nil)
}

// SetDeviceType sets the device type override, or returns it to Automatic when deviceType is "".
func (s *Service) SetDeviceType(ctx context.Context, userID, userMachineID, deviceType string) (UserMachine, error) {
	return s.Update(ctx, userID, userMachineID, nil, &deviceType)
}

// Update applies the alias and/or the device type override (devicetype.Valid; "" = Automatic) in one transaction:
// all of it or none. The permission is the SQL's machine_management_allowed in both statements, so a machine the
// caller may not manage is ErrNotFound.
func (s *Service) Update(ctx context.Context, userID, userMachineID string, alias, deviceType *string) (UserMachine, error) {
	userID, userMachineID = strings.TrimSpace(userID), strings.TrimSpace(userMachineID)
	if alias != nil {
		blank := strings.TrimSpace(*alias) == "" // a cleared name is refused, never replaced by a fallback
		clean := sanitizeMachineAlias(*alias)
		if blank || userID == "" || userMachineID == "" || invalidMachineAlias(clean) {
			return UserMachine{}, ErrInvalidMachineName
		}
		alias = &clean
	}
	if deviceType != nil && *deviceType != "" && !devicetype.Valid(*deviceType) {
		return UserMachine{}, ErrInvalidDeviceType
	}
	if userID == "" || userMachineID == "" {
		return UserMachine{}, ErrNotFound
	}
	var result UserMachine
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		// What it was, for the line's before and after; who may change it is the updates' own rule.
		var oldAlias, oldType string
		if err := tx.QueryRow(ctx, `SELECT alias,coalesce(device_type_override,'') FROM user_machines WHERE id=$1 FOR UPDATE`, userMachineID).Scan(&oldAlias, &oldType); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if alias != nil {
			row, err := tx.Queries().RenameUserMachine(ctx, dbsqlc.RenameUserMachineParams{Alias: *alias, ID: userMachineID, UserID: userID})
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			if taken := machinealias.Taken(err, ErrMachineNameConflict, *alias); taken != nil {
				return taken
			}
			if err != nil {
				return err
			}
			result = mapMachine(row)
			if err := s.auditRename(ctx, tx, userID, oldAlias, row); err != nil {
				return err
			}
		}
		if deviceType != nil {
			row, err := tx.Queries().SetUserMachineDeviceTypeOverride(ctx, dbsqlc.SetUserMachineDeviceTypeOverrideParams{DeviceTypeOverride: sql.NullString{String: *deviceType, Valid: *deviceType != ""}, ID: userMachineID, UserID: userID})
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			result = mapMachine(row)
			if *deviceType == oldType {
				return nil
			}
			return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "machine.type_changed", ResourceType: "user_machine", ResourceID: userMachineID, IdempotencyKey: "machine.type_changed:" + userMachineID + ":" + strconv.FormatInt(row.Version, 10), Metadata: map[string]any{"device_type": *deviceType, "version": row.Version},
				Changes: []audit.Change{{Field: "type", Before: cmp.Or(oldType, "automatic"), After: cmp.Or(*deviceType, "automatic")}}})
		}
		return nil
	})
	err = machinealias.Describe(ctx, s.db.SQL(), userID, userMachineID, auth.ScopedToken(ctx), err)
	if err == nil {
		err = s.describeMachineAccess(ctx, userID, &result)
	}
	return result, err
}

func (s *Service) ListTerminalSessions(ctx context.Context, userID, userMachineID string) ([]TerminalSession, error) {
	machine, err := s.Get(ctx, userID, userMachineID)
	if err != nil {
		return nil, err
	}
	workspaceSet, workspaceTeamID := machineaccess.WorkspaceTeam(ctx)
	var rows []dbsqlc.UserMachineTerminalSession
	if workspaceSet {
		rows, err = s.db.Queries().ListUserMachineTerminalSessionsInWorkspace(ctx, dbsqlc.ListUserMachineTerminalSessionsInWorkspaceParams{UserMachineID: userMachineID, UserID: userID, WorkspaceTeamID: workspaceTeamID})
	} else {
		rows, err = s.db.Queries().ListUserMachineTerminalSessions(ctx, dbsqlc.ListUserMachineTerminalSessionsParams{UserMachineID: userMachineID, UserID: userID})
	}
	if err != nil {
		return nil, err
	}
	out := make([]TerminalSession, 0, len(rows))
	for _, row := range rows {
		out = append(out, s.listedTerminalSession(row, machine))
	}
	return out, nil
}

func (s *Service) CreateTerminalSession(ctx context.Context, userID, userMachineID, name, idempotencyKey string) (TerminalSession, error) {
	return s.createTerminalSession(ctx, userID, "", userMachineID, name, idempotencyKey, false)
}

func (s *Service) createTerminalSession(ctx context.Context, userID, sourceMachineID, userMachineID, name, idempotencyKey string, clientStarts bool) (TerminalSession, error) {
	if sourceMachineID != "" {
		if allowed, err := s.sourceMachineAllowed(ctx, userID, sourceMachineID); err != nil {
			return TerminalSession{}, err
		} else if !allowed {
			return TerminalSession{}, ErrNotFound
		}
	}

	requestedName := strings.TrimSpace(name)
	if requestedName != "" && !validUserMachineTerminalSessionName(requestedName) {
		return TerminalSession{}, ErrTerminalSessionInvalidName
	}
	if strings.TrimSpace(idempotencyKey) == "" {
		return TerminalSession{}, ErrTerminalSessionIdempotency
	}
	if existing, err := getTerminalSessionByIdempotencyKey(ctx, s.db.Queries(), dbsqlc.GetUserMachineTerminalSessionByIdempotencyKeyParams{UserMachineID: userMachineID, UserID: userID, IdempotencyKey: sql.NullString{String: idempotencyKey, Valid: true}}); err == nil {
		return s.launched(ctx, userID, existing)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return TerminalSession{}, err
	}
	id := newID("terminal")
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockReads(ctx, tx); err != nil {
			return err
		}
		scope, scoped := workspace.FromContext(ctx)
		if scoped {
			if err := workspace.ValidateTx(ctx, tx, userID, scope); err != nil {
				return err
			}
		}
		_, err := lockTerminalSessions(ctx, tx.Queries(), dbsqlc.LockUserMachineTerminalSessionsParams{UserMachineID: userMachineID, UserID: userID})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) || errors.Is(err, teams.ErrSSORequired) {
				s.recordAccessDenied(ctx, tx.Queries(), dbsqlc.GetUserMachineForCapabilityParams{ID: userMachineID, UserID: userID, Capability: "terminal"}, "")
			}
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		lockedMachine, err := s.machineForCapability(ctx, tx.Queries(), dbsqlc.GetUserMachineForCapabilityParams{ID: userMachineID, UserID: userID, Capability: "terminal"})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if err := terminalHostAvailability(lockedMachine); err != nil {
			return err
		}
		if existing, err := getTerminalSessionByIdempotencyKey(ctx, tx.Queries(), dbsqlc.GetUserMachineTerminalSessionByIdempotencyKeyParams{UserMachineID: userMachineID, UserID: userID, IdempotencyKey: sql.NullString{String: idempotencyKey, Valid: true}}); err == nil {
			id = existing.ID
			if scoped {
				return nil
			}
			return launchTeamTx(ctx, tx, userID, existing.OwnerTeamID)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		ownerTeamID := sql.NullString{}
		if scoped && scope.TeamID != "" {
			ownerTeamID = sql.NullString{String: scope.TeamID, Valid: true}
		} else if !scoped {
			ownerTeamID = lockedMachine.OwnerTeamID
			if err := launchTeamTx(ctx, tx, userID, ownerTeamID); err != nil {
				return err
			}
		}
		sessionName := requestedName
		for attempts := 0; attempts < 32; attempts++ {
			if requestedName == "" {
				sessionName, err = naming.Session(s.nameRandom)
				if err != nil {
					return err
				}
				// Skip every retained handle for this owner in this workspace, including closed sessions. Two terminals
				// opened at once on two machines cannot take the same one: the transaction is serializable.
				var used bool
				if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM user_machine_terminal_sessions WHERE owner_account=$1 AND owner_team_id IS NOT DISTINCT FROM $2::text AND lower(name)=lower($3))`, userID, ownerTeamID, sessionName).Scan(&used); err != nil {
					return err
				}
				if used {
					continue
				}
			}
			created, createErr := tx.Queries().CreateUserMachineTerminalSession(ctx, dbsqlc.CreateUserMachineTerminalSessionParams{OwnerAccount: userID, OwnerTeamID: ownerTeamID, ID: id, UserMachineID: userMachineID, Name: sessionName, IdempotencyKey: sql.NullString{String: idempotencyKey, Valid: true}})
			if createErr != nil {
				return createErr
			}
			if created > 0 {
				if err := s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "terminal.started", ResourceType: "terminal_session", ResourceID: id}); err != nil {
					return err
				}
				if err := tx.Queries().QueueUserMachineTerminalSessionOperation(ctx, dbsqlc.QueueUserMachineTerminalSessionOperationParams{ID: newID("operation"), UserMachineID: userMachineID, TerminalSessionID: id, Operation: "create"}); err != nil || !clientStarts {
					return err
				}
				return tx.Queries().DelayUserMachineTerminalSessionCreate(ctx, id)
			}
			if requestedName != "" {
				return ErrTerminalSessionConflict
			}
		}
		return ErrTerminalSessionConflict
	})
	if err != nil {
		if userMachineTerminalSessionUniqueViolation(err) {
			existing, lookupErr := getTerminalSessionByIdempotencyKey(ctx, s.db.Queries(), dbsqlc.GetUserMachineTerminalSessionByIdempotencyKeyParams{UserMachineID: userMachineID, UserID: userID, IdempotencyKey: sql.NullString{String: idempotencyKey, Valid: true}})
			if lookupErr == nil {
				return mapTerminalSession(existing), nil
			}
			if !errors.Is(lookupErr, sql.ErrNoRows) {
				return TerminalSession{}, lookupErr
			}
			return TerminalSession{}, ErrTerminalSessionConflict
		}
		return TerminalSession{}, err
	}
	row, err := getTerminalSession(ctx, s.db.Queries(), dbsqlc.GetUserMachineTerminalSessionParams{ID: id, UserMachineID: userMachineID, UserID: userID})
	if err != nil {
		return TerminalSession{}, err
	}
	created := mapTerminalSession(row)
	return created, nil
}

func terminalHostAvailability(machine dbsqlc.UserMachine) error {
	if !slices.Contains(machine.ConfiguredCapabilities, "terminal_host") {
		return ErrMachineCapabilityUnavailable
	}
	if !machine.Online || !slices.Contains(machine.ObservedCapabilities, "terminal_host") {
		return ErrMachineOffline
	}
	return nil
}

func userMachineTerminalSessionUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// terminalStartTimeout bounds the start CreateConfiguredTerminalSession leaves running behind its answer.
const terminalStartTimeout = 30 * time.Second

// CreateConfiguredTerminalSession is the console's create: it starts the shell on the host now through the edge, so a
// browser attach never waits behind the worker's queue (an 80-create burst held one 110 s). The answer does not wait
// for the host: the browser connects meanwhile, and its admission waits for the start (TerminalGenerationForBrowser).
// A host that does not answer leaves the operation pending for the worker, or for a native client's attach
// (ConnectTerminalSession).
func (s *Service) CreateConfiguredTerminalSession(ctx context.Context, userID, userMachineID, name, idempotencyKey string) (TerminalSession, error) {
	created, err := s.CreateTerminalSession(ctx, userID, userMachineID, name, idempotencyKey)
	if err != nil {
		return created, err
	}
	// The start is this call's until its timeout: the worker, or a repeated request, takes it over only after that.
	claimed, claimErr := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.user_machine_terminal_session_operations SET next_attempt_at=now()+make_interval(secs=>$2),updated_at=now() WHERE terminal_session_id=$1 AND operation='create' AND state='pending' AND next_attempt_at<=now()`, created.ID, terminalStartTimeout.Seconds())
	if claimErr != nil {
		return created, nil // stored: the worker starts it
	}
	if rows, _ := claimed.RowsAffected(); rows > 0 {
		go func() {
			defer safego.Report()
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), terminalStartTimeout)
			defer cancel()
			_ = s.applyTerminalSessionOperationsForSession(ctx, userMachineID, created.ID)
		}()
	}
	return created, nil
}

// CreateConnectedTerminalSession creates the session pb or the app attaches to next. clientStarts: the client starts its
// shell itself, in a folder the server is not told. A signed-in app names no source machine.
func (s *Service) CreateConnectedTerminalSession(ctx context.Context, userID, sourceMachineID, cliClientSessionID, userMachineID, name, idempotencyKey string, clientStarts bool) (TerminalSession, error) {
	if sourceMachineID == "" {
		if _, err := s.PhoneOf(ctx, userID, cliClientSessionID); err != nil {
			return TerminalSession{}, err
		}
	}
	return s.createTerminalSession(ctx, userID, sourceMachineID, userMachineID, name, idempotencyKey, clientStarts)
}

func validUserMachineTerminalSessionName(name string) bool {
	return sessionname.Validate(name) == nil
}

func (s *Service) RenameTerminalSession(ctx context.Context, userID, userMachineID, id, name string) (TerminalSession, error) {
	name = strings.TrimSpace(name)
	if !validUserMachineTerminalSessionName(name) {
		return TerminalSession{}, ErrTerminalSessionInvalidName
	}
	var result TerminalSession
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockReads(ctx, tx); err != nil {
			return err
		}
		workspaceSet, workspaceTeamID := machineaccess.WorkspaceTeam(ctx)
		if workspaceSet {
			scope, _ := workspace.FromContext(ctx)
			if err := workspace.ValidateTx(ctx, tx, userID, scope); err != nil {
				return err
			}
		}
		var n int64
		var before string
		err := tx.QueryRow(ctx, `SELECT coalesce((SELECT name FROM user_machine_terminal_sessions WHERE id=$1),'')`, id).Scan(&before)
		if err != nil {
			return err
		}
		if workspaceSet {
			n, err = tx.Queries().RenameUserMachineTerminalSessionInWorkspace(ctx, dbsqlc.RenameUserMachineTerminalSessionInWorkspaceParams{ID: id, UserMachineID: userMachineID, OwnerAccount: userID, Name: name, WorkspaceTeamID: workspaceTeamID})
		} else {
			n, err = tx.Queries().RenameUserMachineTerminalSession(ctx, dbsqlc.RenameUserMachineTerminalSessionParams{ID: id, UserMachineID: userMachineID, OwnerAccount: userID, Name: name})
		}
		if userMachineTerminalSessionUniqueViolation(err) {
			return ErrTerminalSessionConflict
		}
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrTerminalSessionNotFound
		}
		row, err := getTerminalSession(ctx, tx.Queries(), dbsqlc.GetUserMachineTerminalSessionParams{ID: id, UserMachineID: userMachineID, UserID: userID})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTerminalSessionNotFound
		}
		if err != nil {
			return err
		}
		if !workspaceSet {
			if err := launchTeamTx(ctx, tx, userID, row.OwnerTeamID); err != nil {
				return err
			}
		}
		result = mapTerminalSession(row)
		if before == name {
			return nil
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "terminal.renamed",
			ResourceType: "terminal_session", ResourceID: id, Changes: []audit.Change{{Field: "name", Before: before, After: name}}})
	})
	return result, err
}

// CloseTerminalSession queues a signed Helper control operation. It returns
// false when the operation is durable but the connector is offline, allowing
// the HTTP handler to report an accepted/pending result instead of discarding
// the user's request.
func (s *Service) CloseTerminalSession(ctx context.Context, userID, userMachineID, id string) (bool, error) {
	return s.transitionTerminalSession(ctx, userID, userMachineID, id, false)
}
func (s *Service) DeleteTerminalSession(ctx context.Context, userID, userMachineID, id string) (bool, error) {
	return s.transitionTerminalSession(ctx, userID, userMachineID, id, true)
}
func (s *Service) transitionTerminalSession(ctx context.Context, userID, machine, id string, remove bool) (bool, error) {
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockReads(ctx, tx); err != nil {
			return err
		}
		scope, scoped := workspace.FromContext(ctx)
		workspaceSet, workspaceTeamID := machineaccess.WorkspaceTeam(ctx)
		if scoped {
			if err := workspace.ValidateTx(ctx, tx, userID, scope); err != nil {
				return err
			}
		}
		row, err := getTerminalSession(ctx, tx.Queries(), dbsqlc.GetUserMachineTerminalSessionParams{ID: id, UserMachineID: machine, UserID: userID})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTerminalSessionNotFound
		}
		if err != nil {
			return err
		}
		if !scoped {
			if err := launchTeamTx(ctx, tx, userID, row.OwnerTeamID); err != nil {
				return err
			}
		}
		operation := "close"
		var n int64
		if remove {
			if row.IsDefault {
				return ErrTerminalSessionReserved
			}
			if !terminalSessionRuntimeClosed(row.RuntimeState) {
				return ErrTerminalSessionNotClosed
			}
			operation = "delete_history"
			if workspaceSet {
				n, err = tx.Queries().DeleteUserMachineTerminalSessionInWorkspace(ctx, dbsqlc.DeleteUserMachineTerminalSessionInWorkspaceParams{UserMachineID: machine, ID: id, WorkspaceTeamID: workspaceTeamID})
			} else {
				n, err = tx.Queries().DeleteUserMachineTerminalSession(ctx, dbsqlc.DeleteUserMachineTerminalSessionParams{UserMachineID: machine, ID: id})
			}
		} else {
			if workspaceSet {
				n, err = tx.Queries().CloseUserMachineTerminalSessionInWorkspace(ctx, dbsqlc.CloseUserMachineTerminalSessionInWorkspaceParams{UserMachineID: machine, ID: id, WorkspaceTeamID: workspaceTeamID})
			} else {
				n, err = tx.Queries().CloseUserMachineTerminalSession(ctx, dbsqlc.CloseUserMachineTerminalSessionParams{UserMachineID: machine, ID: id})
			}
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		// Closing one that had ended already says nothing new.
		if remove || !row.ClosedAt.Valid {
			event := "terminal.ended"
			if remove {
				event = "terminal.deleted"
			}
			if err := s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: event, ResourceType: "terminal_session", ResourceID: id}); err != nil {
				return err
			}
		}
		if err := tx.Queries().QueueUserMachineTerminalSessionOperation(ctx, dbsqlc.QueueUserMachineTerminalSessionOperationParams{ID: newID("operation"), UserMachineID: machine, TerminalSessionID: id, Operation: operation}); err != nil {
			return err
		}
		// The host reports at once on this topic, and the answer tells it to close or delete (RecordTerminalStates).
		return machineevents.Publish(ctx, tx, []string{machine}, machineevents.TopicConfig)
	})
	if err != nil {
		return false, err
	}
	if err = s.applyTerminalSessionOperationsForSession(ctx, machine, id); err != nil {
		return false, nil
	}
	return true, nil
}

// applyTerminalSessionOperationsForSession applies terminalSessionID's pending operations among the machine's oldest
// 32 once, now; the worker applies the rest when they are due.
func (s *Service) applyTerminalSessionOperationsForSession(ctx context.Context, userMachineID, terminalSessionID string) error {
	items, err := s.db.Queries().ListPendingUserMachineTerminalSessionOperations(ctx, dbsqlc.ListPendingUserMachineTerminalSessionOperationsParams{UserMachineID: userMachineID, TerminalSessionID: terminalSessionID})
	if err != nil {
		return err
	}
	for _, item := range items {
		if err := s.applyTerminalSessionOperation(ctx, item.ID, item.UserMachineID, item.TerminalSessionID, item.Operation, item.Attempts, item.UserID, item.EnvironmentID, item.ProviderRouteHttpBaseUrl); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) processDueTerminalSessionOperations(ctx context.Context) error {
	// A revoked or removed machine never answers again: its pending operations end as failed instead
	// of being retried forever (prod held 133 such operations, some at 2,600 attempts).
	if _, err := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.user_machine_terminal_session_operations o
 SET state='failed',completed_at=now(),updated_at=now(),last_error='machine_removed'
 FROM paperboat.user_machines m
 WHERE m.id=o.user_machine_id AND o.state='pending' AND (m.revoked_at IS NOT NULL OR m.deleted_at IS NOT NULL)`); err != nil {
		return err
	}
	// A close or delete_history on a machine that stayed unreachable past the age bound ends too: no operation stays
	// pending forever. (A creation is bounded by its attempts.) The host's orphan reconcile handles the session if
	// the machine returns.
	if age := s.policy.TerminalOperationMaxAge; age > 0 {
		if _, err := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.user_machine_terminal_session_operations
 SET state='failed',completed_at=now(),updated_at=now(),last_error='machine_unreachable'
 WHERE state='pending' AND operation IN ('close','delete_history') AND created_at < now()-make_interval(secs=>$1)`, age.Seconds()); err != nil {
			return err
		}
	}
	// A create waiting for an edge (awaitTerminalRoute) ends with its session: nothing starts a closed session.
	if _, err := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.user_machine_terminal_session_operations o
 SET state='failed',completed_at=now(),updated_at=now(),last_error='session_closed'
 FROM paperboat.user_machine_terminal_sessions s
 WHERE s.id=o.terminal_session_id AND o.state='pending' AND o.operation='create'
 AND (s.deleted_at IS NOT NULL OR s.desired_state<>'open' OR s.runtime_state IN ('closed','exited','deleted'))`); err != nil {
		return err
	}
	// A create still waiting for an edge after terminalCreateEdgeWait ends, and its session shows failed: a native
	// client's create-or-get would have been reported within seconds, and only an edge starts it otherwise.
	if _, err := s.db.SQL().ExecContext(ctx, `WITH ended AS (UPDATE paperboat.user_machine_terminal_session_operations
 SET state='failed',completed_at=now(),updated_at=now(),last_error='no_edge_route_timeout'
 WHERE state='pending' AND operation='create' AND last_error='no_edge_route' AND created_at < now()-make_interval(secs=>$1)
 RETURNING terminal_session_id)
 UPDATE paperboat.user_machine_terminal_sessions s SET runtime_state='failed',updated_at=now(),version=version+1
 FROM ended WHERE s.id=ended.terminal_session_id AND s.deleted_at IS NULL AND s.runtime_state NOT IN ('closed','exited','deleted')`, terminalCreateEdgeWait.Seconds()); err != nil {
		return err
	}
	items, err := s.db.Queries().ListDueUserMachineTerminalSessionOperations(ctx, 32)
	if err != nil {
		return err
	}
	var errs []error
	for _, item := range items {
		err := s.applyTerminalSessionOperation(ctx, item.ID, item.UserMachineID, item.TerminalSessionID, item.Operation, item.Attempts, item.UserID, item.EnvironmentID, item.ProviderRouteHttpBaseUrl)
		// A host that cannot be reached yet is not a worker failure: the operation is rescheduled with its cause in
		// last_error. Only a failure to record the outcome is.
		var rescheduled terminalOperationRescheduled
		var ended terminalOperationEnded
		if err != nil && !errors.As(err, &rescheduled) && !errors.As(err, &ended) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) expireClosedTerminalSessions(ctx context.Context) error {
	if _, err := s.db.Queries().DeleteFinishedUserMachineTerminalSessionOperations(ctx, dbsqlc.DeleteFinishedUserMachineTerminalSessionOperationsParams{
		CompletedBefore: sql.NullTime{Time: s.now().UTC().Add(-terminalOperationRetention), Valid: true}, BatchSize: 500,
	}); err != nil {
		return err
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		expired, err := tx.Queries().ExpireClosedUserMachineTerminalSessions(ctx, dbsqlc.ExpireClosedUserMachineTerminalSessionsParams{
			ExpiredBefore: sql.NullTime{Time: s.now().UTC().Add(-terminalSessionClosedRecordRetention), Valid: true},
			BatchSize:     32,
		})
		if err != nil {
			return err
		}
		for _, item := range expired {
			if err := tx.Queries().QueueUserMachineTerminalSessionOperation(ctx, dbsqlc.QueueUserMachineTerminalSessionOperationParams{
				ID: newID("operation"), UserMachineID: item.UserMachineID, TerminalSessionID: item.ID, Operation: "delete_history",
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) applyTerminalSessionOperation(ctx context.Context, operationID, userMachineID, terminalSessionID, operation string, attempts int32, userID, environmentID, route string) error {
	if strings.TrimSpace(route) == "" && s.controlSigner != nil && s.controlRuntime != nil {
		// No edge: the host's own report does the work (RecordTerminalStates). A native client's attach starts a
		// created shell (create-or-get); a close or delete goes to the host in the report's answer; the next report
		// settles the operation. Waiting for an edge spends no attempt, so the worker never fails what the host will
		// do. (Without terminal control at all, creations still end.)
		return s.awaitTerminalRoute(ctx, operationID)
	}
	if s.controlSigner == nil || s.controlRuntime == nil || strings.TrimSpace(route) == "" || strings.TrimSpace(s.issuer) == "" {
		return s.terminalSessionOperationFailed(ctx, operationID, terminalSessionID, operation, attempts, errors.New("user-machine terminal control is unavailable"))
	}
	now := s.now().UTC()
	credential, err := s.signProcessCredential(ctx, mint.CredentialInput{
		Issuer: s.issuer, Audience: "paperboat-machine", Subject: userID, JTI: newID("token"),
		IssuedAt: now, ExpiresAt: now.Add(mint.MaxProofTTL), CredentialClass: "terminal_operation", Scopes: []string{"terminal:operate"},
		EnvironmentID: environmentID, MachineID: userMachineID, UserID: userID, CLIClientSessionID: operationID, SessionID: terminalSessionID,
	})
	if err == nil {
		action := operation
		if action == "delete_history" {
			action = "delete"
		}
		var observed helperruntime.Snapshot
		if action == "create" {
			row, lookupErr := s.db.Queries().GetUserMachineTerminalSession(ctx, dbsqlc.GetUserMachineTerminalSessionParams{ID: terminalSessionID, UserMachineID: userMachineID, UserID: userID})
			if lookupErr != nil {
				err = lookupErr
			} else if creator, ok := s.controlRuntime.(interface {
				CreateTerminal(context.Context, string, string, string, string, string) (helperruntime.Snapshot, error)
			}); !ok {
				err = errors.New("user-machine terminal creation is unavailable")
			} else {
				observed, err = creator.CreateTerminal(ctx, route, credential, terminalSessionID, operationID, row.Name)
				if err == nil && observed.Generation < 1 {
					err = errors.New("host did not start terminal process")
				}
				if err == nil {
					_, err = s.db.SQL().ExecContext(ctx, `UPDATE user_machine_terminal_sessions SET runtime_state=CASE WHEN runtime_state IN ('closed','exited','deleted') THEN runtime_state ELSE $2 END,runtime_generation=greatest(runtime_generation,$4::bigint),last_runtime_sync_at=now(),last_runtime_sequence=$3,updated_at=now() WHERE id=$1`, terminalSessionID, observed.State, int64(observed.LatestSequence), int64(min(observed.Generation, math.MaxInt64)))
				}
			}
		} else {
			observed, err = s.controlRuntime.Terminal(ctx, route, credential, action, terminalSessionID, operationID)
		}
		if err != nil && (action == "close" || action == "delete") && helperruntime.IsSessionUnknown(err) {
			// The host has no such session: what the operation wanted is already true.
			err, observed.State = nil, "closed"
		}
		if err == nil && action == "close" && observed.State != "closed" {
			err = fmt.Errorf("helper runtime acknowledged close in state %q", observed.State)
		}
		if err == nil && action == "close" {
			err = s.db.Queries().MarkUserMachineTerminalSessionRuntimeClosed(ctx, terminalSessionID)
		}
	}
	if err != nil {
		return s.terminalSessionOperationFailed(ctx, operationID, terminalSessionID, operation, attempts, err)
	}
	return s.db.Queries().MarkUserMachineTerminalSessionOperationApplied(ctx, operationID)
}

// terminalSessionOperationFailed reschedules an attempt the host did not apply, or ends a creation that reached the
// configured attempts.
func (s *Service) terminalSessionOperationFailed(ctx context.Context, operationID, terminalSessionID, operation string, attempts int32, cause error) error {
	if operation == "create" && s.policy.TerminalCreateMaxAttempts > 0 && int(attempts)+1 >= s.policy.TerminalCreateMaxAttempts {
		return s.failTerminalSessionCreation(ctx, operationID, terminalSessionID, cause)
	}
	return s.retryTerminalSessionOperation(ctx, operationID, attempts, cause)
}

// failTerminalSessionCreation ends a creation the host never accepted: the operation is failed and the session shows
// "failed" instead of waiting forever. Close and delete keep retrying, because they become true when the host returns.
func (s *Service) failTerminalSessionCreation(ctx context.Context, operationID, terminalSessionID string, cause error) error {
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		failed, err := tx.Exec(ctx, `UPDATE user_machine_terminal_session_operations SET state='failed',attempts=attempts+1,completed_at=now(),updated_at=now(),last_error=$2 WHERE id=$1 AND state='pending'`, operationID, terminalErrorSummary(ctx, cause))
		if err != nil || failed.RowsAffected() == 0 {
			return err // the host reported the session meanwhile: it runs, and must not show failed
		}
		return tx.Queries().MarkUserMachineTerminalSessionRuntimeFailed(ctx, terminalSessionID)
	})
	if err != nil {
		return errors.Join(cause, err)
	}
	// The outcome is recorded (operation failed with its cause, session "failed"); a synchronous caller still gets it.
	return terminalOperationEnded{cause: fmt.Errorf("terminal creation ended after %d attempts: %w", s.policy.TerminalCreateMaxAttempts, cause)}
}

// terminalCreateEdgeWait is how long a create may wait for an edge to start it through.
const terminalCreateEdgeWait = 10 * time.Minute

// awaitTerminalRoute looks again in a minute for an edge to apply a pending operation through while the host's report
// may settle it first (a create waits at most terminalCreateEdgeWait, a close or delete TerminalOperationMaxAge).
func (s *Service) awaitTerminalRoute(ctx context.Context, operationID string) error {
	if _, err := s.db.SQL().ExecContext(ctx, `UPDATE user_machine_terminal_session_operations SET next_attempt_at=now()+interval '1 minute',last_error='no_edge_route',updated_at=now() WHERE id=$1 AND state='pending'`, operationID); err != nil {
		return err
	}
	return terminalOperationRescheduled{cause: errors.New("no edge route; waiting for the host's report")}
}

// terminalOperationEnded is the outcome of a creation the host never accepted: it is settled in the database, so it is
// not a worker failure (a host that stays away would otherwise raise one report per attempted creation).
type terminalOperationEnded struct{ cause error }

func (e terminalOperationEnded) Error() string { return e.cause.Error() }
func (e terminalOperationEnded) Unwrap() error { return e.cause }

// terminalOperationRescheduled is the outcome of an operation the host could not apply yet; it carries the cause so a
// synchronous caller can still report it.
type terminalOperationRescheduled struct{ cause error }

func (e terminalOperationRescheduled) Error() string { return e.cause.Error() }
func (e terminalOperationRescheduled) Unwrap() error { return e.cause }

func (s *Service) retryTerminalSessionOperation(ctx context.Context, id string, attempts int32, cause error) error {
	backoff := 1 << minInt(8, int(attempts)) // 1 s doubling to 256 s
	if err := s.db.Queries().RetryUserMachineTerminalSessionOperation(ctx, dbsqlc.RetryUserMachineTerminalSessionOperationParams{ID: id, RetrySeconds: float64(backoff), LastError: sql.NullString{String: terminalErrorSummary(ctx, cause), Valid: true}}); err != nil {
		return errors.Join(cause, err)
	}
	return terminalOperationRescheduled{cause: cause}
}

func terminalErrorSummary(ctx context.Context, err error) string {
	fault := supportreport.ProjectFault(ctx, "paperboat-server", "worker_machines", "terminal_session_operation", "terminal_operation_failed", err)
	parts := []string{"cause=" + fault.Cause, "error_type=" + fault.ErrorType}
	var protocol interface{ DiagnosticProtocolCode() string }
	if errors.As(err, &protocol) {
		parts = append(parts, "protocol_code="+protocol.DiagnosticProtocolCode())
	}
	if fault.Errno > 0 {
		parts = append(parts, "errno="+strconv.Itoa(fault.Errno))
	}
	if len(fault.ErrorChain) > 0 {
		chain := fault.ErrorChain
		if len(chain) > 2 {
			chain = chain[:2]
		}
		parts = append(parts, "error_chain="+strings.Join(chain, ","))
	}
	return strings.Join(parts, " ")
}

func minInt(left, right int) int {
	if left < right {
		return left
	}
	return right
}

func mapTerminalSession(row dbsqlc.UserMachineTerminalSession) TerminalSession {
	session := TerminalSession{ID: row.ID, Name: row.Name, Named: !naming.Automatic(row.Name), IsDefault: row.IsDefault, State: terminalDisplayState(row.DesiredState, row.RuntimeState, false), CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	if !row.IsDefault {
		session.ExpiresAt = terminalSessionExpiresAt(row.RuntimeState, row.ClosedAt)
	}
	if row.LastActivityAt.Valid {
		value := row.LastActivityAt.Time
		session.LastActiveAt = &value
	}
	return session
}

// terminalReportFresh is how long a host's own signed report of its sessions stands: a host reports a change at once and
// otherwise at most machineservices.MaximumReportGap apart. terminalReportFreshSQL says it in SQL.
const (
	terminalReportFresh    = 2 * machineservices.MaximumReportGap
	terminalReportFreshSQL = `interval '3 hours'`
)

// listedTerminalSession is a stored session on its machine: it runs while the machine is online and its report is fresh.
func (s *Service) listedTerminalSession(row dbsqlc.UserMachineTerminalSession, machine UserMachine) TerminalSession {
	session := mapTerminalSession(row)
	session.Machine = terminaldetails.Text(machine.Alias, 128)
	terminals := machine.Capabilities.TerminalHost
	ready := machine.Online && terminals.Configured && terminals.Observed
	session.State = terminalDisplayState(row.DesiredState, row.RuntimeState, ready && row.LastRuntimeSyncAt.Valid && s.now().Sub(row.LastRuntimeSyncAt.Time) < terminalReportFresh)
	return session
}

func terminalSessionRuntimeClosed(state string) bool {
	return state == "closed" || state == "exited" || state == "deleted"
}

func terminalSessionExpiresAt(runtimeState string, closedAt sql.NullTime) *time.Time {
	if !terminalSessionRuntimeClosed(runtimeState) || !closedAt.Valid {
		return nil
	}
	expiresAt := closedAt.Time.UTC().Add(terminalSessionClosedRecordRetention)
	return &expiresAt
}

// Disconnect explicitly revokes the local enrollment and releases its seat.
// Offline status is intentionally not treated as disconnect.
func (s *Service) Disconnect(ctx context.Context, userID, userMachineID string) error {
	if err := s.revokeUserMachineControl(ctx, userID, userMachineID, false); err != nil {
		return err
	}
	return s.RevokeUserMachineSessions(ctx, userMachineID, "user_machine_disconnected")
}

func expireAuthenticatedMachineInstallationPairingsTx(ctx context.Context, tx *db.Tx, machineID string, now time.Time) error {
	_, err := tx.Queries().ExpireAuthenticatedMachineInstallationPairingsForMachine(ctx, dbsqlc.ExpireAuthenticatedMachineInstallationPairingsForMachineParams{Now: now, UserMachineID: sql.NullString{String: machineID, Valid: true}})
	return err
}

func (s *Service) Delete(ctx context.Context, userID, userMachineID string) error {
	if err := s.revokeUserMachineControl(ctx, userID, userMachineID, true); err != nil {
		return err
	}
	return s.RevokeUserMachineSessions(ctx, userMachineID, "user_machine_deleted")
}

// DeleteMachineTx deletes a machine inside the caller's transaction with the same fences, credential
// cleanup and access-session records as Delete. Host notification stays with RetryPendingRevocations,
// which picks up the sessions this records as revoked. The caller has read the machine with
// GetUserMachineForRemoval, which orders it against ENV transactions (they lock the row FOR SHARE).
func (s *Service) DeleteMachineTx(ctx context.Context, tx *db.Tx, userID string, machine dbsqlc.UserMachine) error {
	return s.revokeUserMachineControlTx(ctx, tx, userID, machine, true)
}

// MachineRef is what DeleteMachinesTx needs of a locked machine row.
type MachineRef struct{ ID, EnvironmentID, Alias string }

// DeleteMachinesTx is DeleteMachineTx for many machines of one account: one statement per table for each chunk of
// 1000 (db.DeleteUserMachinesBatchTx) and one audit event per machine. The caller has locked every row FOR UPDATE.
func (s *Service) DeleteMachinesTx(ctx context.Context, tx *db.Tx, userID string, machines []MachineRef) error {
	now := s.now().UTC()
	for chunk := range slices.Chunk(machines, 1000) {
		ids, envs := make([]string, len(chunk)), make([]string, len(chunk))
		for i, m := range chunk {
			ids[i], envs[i] = m.ID, m.EnvironmentID
		}
		if err := db.DeleteUserMachinesBatchTx(ctx, tx, userID, ids, envs, now); err != nil {
			return err
		}
		for _, m := range chunk {
			if err := s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser,
				EventType: "machine.removed", ResourceType: "user_machine", ResourceID: m.ID,
				IdempotencyKey: "machine.removed:" + m.ID, Metadata: map[string]any{"alias": m.Alias}}); err != nil {
				return err
			}
		}
	}
	return nil
}

// machineRemovalLockSeed keys the account lock a user's revoke or delete and each final-delete batch take
// (hashtextextended(account, seed)): background final deletes of the account's other machines ran back to back,
// and a revoke that overlapped them lost every serializable retry (40001, read/write dependencies).
const machineRemovalLockSeed = 448

func (s *Service) revokeUserMachineControl(ctx context.Context, userID, userMachineID string, deleted bool) error {
	if err := s.revokeMachinePeerCredentials(ctx, userID, userMachineID); err != nil {
		return err
	}
	// The lock is taken before the transaction, so the revoke waits for a final-delete batch to commit and then
	// takes its snapshot, instead of racing it (db.InTxUnderSessionLock).
	return s.db.InTxUnderSessionLock(ctx, userID, machineRemovalLockSeed, func(ctx context.Context, tx *db.Tx) error {
		machine, err := tx.Queries().GetUserMachineForRemoval(ctx, dbsqlc.GetUserMachineForRemovalParams{ID: userMachineID, UserID: userID})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return s.revokeUserMachineControlTx(ctx, tx, userID, machine, deleted)
	})
}

func (s *Service) revokeUserMachineControlTx(ctx context.Context, tx *db.Tx, userID string, machine dbsqlc.UserMachine, deleted bool) error {
	now := s.now().UTC()
	var err error
	var changed int64
	if deleted {
		changed, err = tx.Queries().DeleteUserMachine(ctx, dbsqlc.DeleteUserMachineParams{ID: machine.ID, UserID: userID})
	} else {
		changed, err = tx.Queries().RevokeUserMachine(ctx, dbsqlc.RevokeUserMachineParams{ID: machine.ID, UserID: userID, State: "disconnected", SeatState: "released"})
	}
	if err != nil {
		return err
	}
	if changed != 1 {
		return ErrNotFound
	}
	if _, err := tx.Queries().RevokeUserMachineAccessSessions(ctx, dbsqlc.RevokeUserMachineAccessSessionsParams{UserMachineID: machine.ID, Reason: sql.NullString{String: "user_machine_deleted", Valid: true}}); err != nil {
		return err
	}
	// Revoking (disconnecting) a machine fences every credential it holds in the same transaction, exactly as
	// deleting it does: its CLI sessions, access and refresh tokens, E2EE keys and peer authority. Leaving the
	// pair-time CLI session alive let a revoked machine keep acting as the account until the token expired.
	if err := db.CleanupMachineMachineTx(ctx, tx, machine.ID, now); err != nil {
		return err
	}
	if err := expireAuthenticatedMachineInstallationPairingsTx(ctx, tx, machine.ID, now); err != nil {
		return err
	}
	if err := db.RevokeMachineEnvironmentTx(ctx, tx, machine.EnvironmentID, now); err != nil {
		return err
	}
	event := "machine.disconnected"
	if deleted {
		event = "machine.removed"
	}
	return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: event, ResourceType: "user_machine", ResourceID: machine.ID,
		IdempotencyKey: event + ":" + machine.ID, Metadata: map[string]any{"alias": machine.Alias}})
}

// RevokeUserMachineSessions records revocation before attempting the downstream
// call. Failed calls remain pending for Worker so revocation is eventually
// propagated without keeping the user's disconnect action hostage to an
// offline connector.
func (s *Service) RevokeUserMachineSessions(ctx context.Context, userMachineID, reason string) error {
	if strings.TrimSpace(userMachineID) == "" || strings.TrimSpace(reason) == "" {
		return errors.New("user-machine revocation input is incomplete")
	}
	rows, err := s.db.Queries().RevokeUserMachineAccessSessions(ctx, dbsqlc.RevokeUserMachineAccessSessionsParams{
		UserMachineID: userMachineID, Reason: sql.NullString{String: reason, Valid: true},
	})
	if err != nil {
		return err
	}
	return s.revokeSessionCredentials(ctx, rows)
}

// RevokeUserSessions is called after an entitlement revocation. It has the
// same durable retry behavior as an explicit machine disconnect.
func (s *Service) RevokeUserSessions(ctx context.Context, userID, reason string) error {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(reason) == "" {
		return errors.New("user-machine user revocation input is incomplete")
	}
	rows, err := s.db.Queries().RevokeUserMachineAccessSessionsForUser(ctx, dbsqlc.RevokeUserMachineAccessSessionsForUserParams{UserID: userID, Reason: sql.NullString{String: reason, Valid: true}})
	if err != nil {
		return err
	}
	sessions := make([]dbsqlc.RevokeUserMachineAccessSessionsRow, len(rows))
	for i, row := range rows {
		sessions[i] = dbsqlc.RevokeUserMachineAccessSessionsRow(row)
	}
	return s.revokeSessionCredentials(ctx, sessions)
}

// revokeMachinePeerCredentials revokes the machine's CLI sessions (its enrollment's) and its peer authority (its own
// and those sessions' certificates) before the serializable revoke, in a short READ COMMITTED transaction under the
// same account removal lock. Both bump the peer identities of the account's other machines (triggers
// end_cli_sessions and advance_peer_network_for_certificates), rows those machines' configuration
// requests update all the time: in the serializable revoke the bumps lost every retry to them (40001, a restored prod
// dump, 2026-11-20); at READ COMMITTED they wait for the writers' row locks and apply. The serializable revoke then
// finds no active CLI session and no unrevoked certificate left and writes none of those rows. Invariants:
//   - the actor may manage the machine and it is not deleted: GetUserMachineForRemoval locks the machine row and checks
//     both on its committed state (no machine: nothing here, the serializable revoke reports it);
//   - every active CLI session and unrevoked certificate of the machine ends: each UPDATE re-checks its locked rows;
//     one created after this step is revoked by the serializable revoke's cleanup (the same queries);
//   - ordering with final deletes and other removals of the account: the account removal lock;
//   - the identity bumps are increments on locked rows, with no read-then-write.
//
// If the serializable revoke then fails, the credentials stay revoked: the safe side, and the user's retry completes it.
func (s *Service) revokeMachinePeerCredentials(ctx context.Context, userID, userMachineID string) error {
	return s.db.InReadCommittedTxUnderSessionLock(ctx, userID, machineRemovalLockSeed, func(ctx context.Context, tx *db.Tx) error {
		machine, err := tx.Queries().GetUserMachineForRemoval(ctx, dbsqlc.GetUserMachineForRemovalParams{ID: userMachineID, UserID: userID})
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return db.RevokeMachinesPeerCredentialsTx(ctx, tx, []string{machine.ID}, s.now().UTC())
	})
}
