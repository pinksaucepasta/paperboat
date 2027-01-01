// Package operator provides the read side of the operator API: the lists and records of customers, the work that waits for
// an operator, the regions' load, the releases' reach and the audit log. What an operator may read depends on their role.
package operator

import (
	"context"
	"database/sql"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

var (
	ErrForbidden = errors.New("operator read forbidden")
	ErrInvalid   = errors.New("invalid operator read")
	ErrNotFound  = errors.New("operator resource not found")
)

type operatorReadFailure struct{ cause error }

func (*operatorReadFailure) Error() string   { return "operator read failed" }
func (e *operatorReadFailure) Unwrap() error { return e.cause }

type Service struct {
	store          *db.DB
	audit          *audit.Writer
	hostStaleAfter time.Duration
	nodeStaleAfter time.Duration
	releaseDir     string // the release origin's directory (signed TUF metadata); empty records no target hashes
	capacity       config.NodeCapacity
	now            func() time.Time     // the capacity page's clock: "today" and "this month" are its UTC day and month
	added          map[string]addedKind // filled while routes are registered, before serving
}

func NewService(store *db.DB) *Service {
	return &Service{store: store, audit: audit.NewWriter(store), hostStaleAfter: config.Default().UserMachines.OfflineAfter, nodeStaleAfter: controlplane.ControlTunnelNodeStaleAfter(), capacity: config.Default().NodeCapacity, now: time.Now}
}

func (s *Service) SetHostStaleAfter(value time.Duration) error {
	if value <= 0 {
		return ErrInvalid
	}
	s.hostStaleAfter = value
	return nil
}

// SetReleaseDirectory names the release origin whose signed targets the Fleet page verifies machines' builds against.
func (s *Service) SetReleaseDirectory(directory string) { s.releaseDir = directory }

type reader = func(ctx context.Context, tx *db.Tx, target, after string, limit int) (any, error)

type addedKind struct {
	rule
	read reader
}

// Add adds a kind an edition reads: roles is who may besides admins, list whether it takes filters and a cursor.
func (s *Service) Add(kind string, roles []auth.Role, list bool, read func(ctx context.Context, tx *db.Tx, target, after string, limit int) (any, error)) {
	if s.added == nil {
		s.added = map[string]addedKind{}
	}
	s.added[kind] = addedKind{rule{roles, list}, read}
}

// rule is who may read a kind besides admins, and whether it is a list (it takes filters and a cursor) or one record.
type rule struct {
	roles []auth.Role
	list  bool
}

const support, billing, operations = auth.RoleSupport, auth.RoleBilling, auth.RoleOperations

var kinds = map[string]rule{
	"overview":           {[]auth.Role{support, billing, operations}, true},
	"search":             {[]auth.Role{support, billing, operations}, true},
	"accounts":           {[]auth.Role{support, billing}, true},
	"account":            {[]auth.Role{support, billing}, false},
	"account_sessions":   {nil, false},
	"account_ips":        {nil, false},
	"invitations":        {nil, true},
	"teams":              {[]auth.Role{support, billing}, true},
	"team":               {[]auth.Role{support, billing}, false},
	"team_members":       {[]auth.Role{support, billing}, false},
	"machines":           {[]auth.Role{support, billing, operations}, true},
	"machine":            {[]auth.Role{support, billing, operations}, false},
	"support_references": {[]auth.Role{support, billing}, true},
	"bug_reports":        {[]auth.Role{support, billing}, true},
	"tunnels":            {[]auth.Role{operations}, true},
	"blocks":             {[]auth.Role{operations}, true},
	"control_operations": {[]auth.Role{operations}, true},
	"mail_failures":      {[]auth.Role{operations}, true},
	"capacity":           {[]auth.Role{operations}, true},
	"fleet_versions":     {[]auth.Role{operations}, true},
	"fleet_rollouts":     {[]auth.Role{operations}, true},
	"operators":          {nil, true},
	"operator_sessions":  {nil, false},
	"audit":              {nil, true},
}

func (s *Service) Read(ctx context.Context, actor auth.User, kind, target, after string, limit int) (any, error) {
	target, after = strings.TrimSpace(target), strings.TrimSpace(after)
	if s == nil || s.store == nil || actor.ID == "" {
		return nil, ErrForbidden
	}
	k, known := kinds[kind]
	var read reader
	if !known {
		var a addedKind
		a, known = s.added[kind]
		k, read = a.rule, a.read
	}
	if !known || limit < 1 || limit > paging.MaximumLimit || len(target) > 1024 || (!k.list && (len(target) > 128 || !safeID(target))) {
		return nil, ErrInvalid
	}
	var value any
	var readErr error
	err := s.store.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		var role auth.Role
		var status string
		if err := tx.QueryRow(ctx, `SELECT role,status FROM operator_accounts WHERE id=$1`, actor.ID).Scan(&role, &status); err != nil {
			return operatorReadAuthorizationError(err)
		}
		if status != "active" || !k.admits(role) {
			return ErrForbidden
		}
		if read != nil {
			value, readErr = read(ctx, tx, target, after, limit)
		} else {
			value, readErr = s.readTx(ctx, tx, role, kind, target, after, limit)
		}
		if readErr == ErrNotFound {
			return nil
		}
		return readErr
	})
	if err != nil {
		return nil, &operatorReadFailure{cause: err}
	}
	if readErr != nil {
		return nil, readErr
	}
	return value, nil
}

func allowed(role auth.Role, kind string) bool {
	k, known := kinds[kind]
	return known && k.admits(role)
}

func (k rule) admits(role auth.Role) bool {
	return role == auth.RoleAdmin || slices.Contains(k.roles, role)
}

func safeID(v string) bool {
	if v == "" {
		return false
	}
	for _, r := range v {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-.:/", r)) {
			return false
		}
	}
	return true
}

func operatorReadAuthorizationError(err error) error {
	if directNoRows(err) {
		return ErrForbidden
	}
	return err
}

func directNoRows(err error) bool {
	return err == pgx.ErrNoRows || err == sql.ErrNoRows
}

func closeRowsError(rows pgx.Rows, operationErr error) error {
	rows.Close()
	return errors.Join(operationErr, rows.Err())
}

func (s *Service) readTx(ctx context.Context, tx *db.Tx, role auth.Role, kind, target, after string, limit int) (any, error) {
	switch kind {
	case "overview":
		return s.readOverview(ctx, tx, role)
	case "search":
		return readSearch(ctx, tx, role, target)
	case "accounts":
		return readAccounts(ctx, tx, target, after, limit)
	case "account":
		return readAccount(ctx, tx, target)
	case "account_sessions":
		return readAccountSessions(ctx, tx, target, after, limit)
	case "account_ips":
		return readAccountIPs(ctx, tx, target)
	case "invitations":
		return readInvitations(ctx, tx, target, after, limit)
	case "teams":
		return readTeams(ctx, tx, target, after, limit)
	case "team":
		return readTeam(ctx, tx, target)
	case "team_members":
		return readTeamMembers(ctx, tx, target, after, limit)
	case "machines":
		return s.readMachines(ctx, tx, target, after, limit)
	case "machine":
		return s.readMachine(ctx, tx, target)
	case "support_references":
		return readSupportReferences(ctx, tx, target, after, limit)
	case "bug_reports":
		return readBugReports(ctx, tx, target, after, limit)
	case "tunnels":
		return readTunnels(ctx, tx, target, after, limit)
	case "blocks":
		return readBlocks(ctx, tx, role, target, after, limit)
	case "control_operations":
		return readControlOperations(ctx, tx, target, after, limit)
	case "mail_failures":
		return readMailFailures(ctx, tx, target, after, limit)
	case "capacity":
		return s.readCapacity(ctx, tx, after, limit)
	case "fleet_versions":
		return s.readFleetVersions(ctx, tx)
	case "fleet_rollouts":
		return s.readFleetRollouts(ctx, tx)
	case "operators":
		return readOperators(ctx, tx, target, after, limit)
	case "operator_sessions":
		return readOperatorSessions(ctx, tx, target, after, limit)
	case "audit":
		return readAudit(ctx, tx, target, after, limit)
	default:
		return nil, ErrInvalid
	}
}

func scanErr(err error) error {
	if directNoRows(err) {
		return ErrNotFound
	}
	return err
}
