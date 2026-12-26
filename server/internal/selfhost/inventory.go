package selfhost

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

type InventoryOptions struct {
	Limit, Offset                  int
	Q, Capability, EnrollmentState string
	// Region keeps one region's installations (its slug); empty is every region.
	Region string
	Ready  *bool
	// Newest orders the newest installation first (sort=newest); the default order is by name.
	Newest bool
	// After continues the list after the row a previous page's next_cursor named; used instead of Offset.
	After string
}
type InventoryPagination struct {
	Limit      int  `json:"limit"`
	Offset     int  `json:"offset"`
	Total      int  `json:"total"`
	NextOffset *int `json:"next_offset"`
	// NextCursor is the keyset position of the page after this one, in the list's sort order.
	NextCursor string `json:"next_cursor,omitempty"`
}
type InventoryCounts struct {
	Ready    int `json:"ready"`
	Enrolled int `json:"enrolled"`
	Pending  int `json:"pending"`
}
type InstallationInventory struct {
	Installations []Installation      `json:"installations"`
	Pagination    InventoryPagination `json:"pagination"`
	Counts        InventoryCounts     `json:"counts"`
}

func (o InventoryOptions) normalized() (InventoryOptions, error) {
	if o.Limit == 0 {
		o.Limit = 50
	}
	if o.Limit < 1 || o.Limit > 200 || o.Offset < 0 || o.Offset > 2147483647 || !utf8.ValidString(o.Q) || len(o.Q) > 160 || strings.ContainsRune(o.Q, '\x00') || !utf8.ValidString(o.Region) || len(o.Region) > 128 || strings.ContainsRune(o.Region, '\x00') || (o.Capability != "" && o.Capability != "relay" && o.Capability != "tunnel") || (o.EnrollmentState != "" && o.EnrollmentState != "pending" && o.EnrollmentState != "enrolled") || (o.After != "" && o.Offset != 0) || len(o.After) > 512 {
		return o, ErrInvalid
	}
	return o, nil
}

// installationMineSQL joins, as mine, the workspace through which the reader has installation i: every account that has a node lists it as
// its own. $1 is operator, $2 the reader; $3 says whether only the workspace $4,$5 is wanted.
const (
	installationMineSQL = ` LEFT JOIN (SELECT DISTINCT ON (s.installation_id) s.installation_id,s.scope_kind,s.scope_id,s.region,s.name,s.created_at FROM paperboat.selfhost_node_scopes s
 WHERE s.scope_id IS DISTINCT FROM s.server_id AND (NOT $3::boolean OR (s.scope_kind=$4::text AND s.scope_id=$5::text))
  AND ($1::boolean OR paperboat.selfhost_scope_visible(s.scope_kind,s.scope_id,$2::text))
  AND ($1::boolean OR $3::boolean OR s.scope_kind<>'team' OR paperboat.team_member_sso_ok(s.scope_id,$2::text))
 ORDER BY s.installation_id,s.owner DESC,s.scope_kind,s.scope_id) mine ON mine.installation_id=i.id`
	installationWorkspaceSQL = `coalesce(mine.scope_kind,i.scope_kind) AS scope_kind,coalesce(mine.scope_id,i.scope_id) AS scope_id`
	installationRegionSQL    = `coalesce(mine.region,n.region,'')`
	installationNameSQL      = `coalesce(mine.name,i.name)` // i's own only where mine is none: a node for everyone
	installationListedSQL    = `i.state='active' AND CASE WHEN $1::boolean AND (NOT $3::boolean OR $4::text='global') THEN NOT $3::boolean OR i.scope_kind='global'
 ELSE mine.installation_id IS NOT NULL END`
)

const installationInventorySQL = `WITH visible AS (
 SELECT i.id,i.node_id,coalesce(n.endpoint_host,'') AS endpoint_host,` + installationRegionSQL + ` AS region,` + installationNameSQL + ` AS name,i.capability,` + installationWorkspaceSQL + `,i.claim_complete,coalesce(mine.created_at,i.created_at) AS created_at,n.last_heartbeat_at,
 (n.state='draining' OR (n.state='offline' AND n.drain_deadline IS NOT NULL)) AS draining,CASE WHEN (n.state='draining' OR (n.state='offline' AND n.drain_deadline IS NOT NULL)) THEN n.drain_deadline END AS drain_deadline,
 coalesce(c.version,'') AS version,
 u.id AS update_id,u.target_version AS update_target,u.state AS update_state,u.detail AS update_detail,u.support_reference AS update_reference,u.updated_at AS update_at,
 ` + installationReadySQL + ` AS ready
 FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 LEFT JOIN paperboat.node_capacity c ON c.node_id=i.node_id
 LEFT JOIN paperboat.selfhost_update_requests u ON u.node_id=i.node_id` + installationMineSQL + `
 WHERE ` + installationListedSQL + `
), filtered AS (
 SELECT * FROM visible WHERE ($6='' OR position(lower($6) in lower(name || ' ' || endpoint_host || ' ' || id || ' ' || node_id))>0)
 AND ($7='' OR capability=$7) AND ($8='' OR claim_complete=($8='enrolled'))
 AND ($9::boolean IS NULL OR ready=$9) AND ($10='' OR region=$10)
) `

// ListScopedInventory authorizes before discovery and counts and reads the page
// in one consistent snapshot. Public discovery is never admission-limited.
func (s *Service) ListScopedInventory(ctx context.Context, actor string, scope Scope, operator bool, options InventoryOptions) (result InstallationInventory, returnErr error) {
	out := InstallationInventory{Installations: []Installation{}}
	options, err := options.normalized()
	if err != nil {
		return out, err
	}
	if !s.available() || actor == "" || (scope.Kind == "" && scope.ID != "") {
		return out, ErrUnauthorized
	}
	filtered := scope.Kind != ""
	if filtered {
		scope, err = s.authorizeScope(ctx, actor, scope, false, operator)
		if err != nil {
			return out, err
		}
	}
	tx, err := s.database.SQL().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer func() { returnErr = withTransactionRollbackFailure("list_inventory", returnErr, tx.Rollback()) }()
	args := []any{operator, actor, filtered, scope.Kind, scope.ID, options.Q, options.Capability, options.EnrollmentState, options.Ready, options.Region}
	out.Pagination = InventoryPagination{Limit: options.Limit, Offset: options.Offset}
	err = tx.QueryRowContext(ctx, installationInventorySQL+`SELECT count(*),count(*) FILTER(WHERE ready),count(*) FILTER(WHERE claim_complete),count(*) FILTER(WHERE NOT claim_complete) FROM filtered`, args...).Scan(&out.Pagination.Total, &out.Counts.Ready, &out.Counts.Enrolled, &out.Counts.Pending)
	if err != nil {
		return out, err
	}
	order, keyed := "name,capability,id", `($13::text IS NULL OR (name,capability,id)>($13,$14::text,$15::text))`
	if options.Newest {
		order, keyed = "created_at DESC,id DESC", `($13::timestamptz IS NULL OR (created_at,id)<($13,$14::text))`
	}
	after, err := decodeInventoryCursor(options.After, options.Newest)
	argc := 3 - btoi(options.Newest)
	if err != nil {
		return out, err
	}
	rows, err := tx.QueryContext(ctx, installationInventorySQL+`SELECT id,node_id,endpoint_host,region,name,capability,scope_kind,scope_id,claim_complete,ready,created_at,last_heartbeat_at,draining,drain_deadline,version,update_id,update_target,update_state,update_detail,update_reference,update_at FROM filtered WHERE `+keyed+` ORDER BY `+order+` LIMIT $11 OFFSET $12`, append(args, append([]any{options.Limit + 1, options.Offset}, after[:argc]...)...)...)
	if err != nil {
		return out, err
	}
	var created []time.Time
	for rows.Next() {
		var i Installation
		var complete bool
		var at time.Time
		var updateID, target, state, detail, reference sql.NullString
		var updated sql.NullTime
		if err = rows.Scan(&i.InstallationID, &i.NodeID, &i.EndpointHost, &i.Region, &i.Name, &i.Capability, &i.ScopeKind, &i.ScopeID, &complete, &i.Ready, &at, &i.LastHeartbeat, &i.Draining, &i.DrainDeadline, &i.Version,
			&updateID, &target, &state, &detail, &reference, &updated); err != nil {
			return out, errors.Join(err, rows.Close())
		}
		if updateID.Valid {
			i.Update = &UpdateStatus{ID: updateID.String, TargetVersion: target.String, State: state.String, Detail: detail.String, SupportReference: reference.String, UpdatedAt: updated.Time}
		}
		i.EnrollmentState = "pending"
		if complete {
			i.EnrollmentState = "enrolled"
		}
		i.TrustNotice = "Native private traffic remains end-to-end encrypted."
		if i.Capability == "tunnel" {
			i.TrustNotice = "Browser HTTP TLS terminates on this node; origin TLS pass-through remains origin-terminated."
		}
		out.Installations = append(out.Installations, i)
		created = append(created, at)
	}
	err = rows.Err()
	closeErr := rows.Close()
	if err = errors.Join(err, closeErr); err != nil {
		return out, err
	}
	// The page read one row past the limit: another follows when it is there.
	if len(out.Installations) > options.Limit {
		out.Installations, created = out.Installations[:options.Limit], created[:options.Limit]
		last := out.Installations[options.Limit-1]
		key := []string{last.Name, last.Capability, last.InstallationID}
		if options.Newest {
			key = []string{created[options.Limit-1].UTC().Format(time.RFC3339Nano), last.InstallationID}
		}
		raw, _ := json.Marshal(key)
		out.Pagination.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		if options.After == "" {
			next := options.Offset + options.Limit
			out.Pagination.NextOffset = &next
		}
	}
	return out, tx.Commit()
}

var ErrInstallationNotFound = errors.New("installation not found")

func (s *Service) GetInstallation(ctx context.Context, actor, id string, operator bool) (Installation, error) {
	var i Installation
	if actor == "" {
		return i, ErrUnauthorized
	}
	if id == "" || len(id) > 128 || !utf8.ValidString(id) || strings.ContainsRune(id, '\x00') {
		return i, ErrInvalid
	}
	var complete bool
	err := s.database.SQL().QueryRowContext(ctx, `SELECT i.id,i.node_id,coalesce(n.endpoint_host,''),`+installationRegionSQL+`,`+installationNameSQL+`,i.capability,`+installationWorkspaceSQL+`,i.claim_complete,
 `+installationReadySQL+`,n.last_heartbeat_at,`+installationDrainSQL+`
 FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id`+installationMineSQL+`
 WHERE i.id=$6 AND i.state='active' AND CASE WHEN $1::boolean THEN i.scope_kind='global' ELSE mine.installation_id IS NOT NULL END`, operator, actor, false, "", "", id).Scan(&i.InstallationID, &i.NodeID, &i.EndpointHost, &i.Region, &i.Name, &i.Capability, &i.ScopeKind, &i.ScopeID, &complete, &i.Ready, &i.LastHeartbeat, &i.Draining, &i.DrainDeadline)
	if err == sql.ErrNoRows {
		return i, s.installationMissing(ctx, actor, id, operator)
	}
	if err == nil && !operator && i.ScopeKind == "team" {
		err = s.askTeam(ctx, actor, i.ScopeID, false)
	}
	if err != nil {
		return Installation{}, err
	}
	i.EnrollmentState = "pending"
	if complete {
		i.EnrollmentState = "enrolled"
	}
	i.TrustNotice = "Native private traffic remains end-to-end encrypted."
	if i.Capability == "tunnel" {
		i.TrustNotice = "Browser HTTP TLS terminates on this node; origin TLS pass-through remains origin-terminated."
	}
	return i, nil
}

// installationMissing says why actor does not see installation id: only their SSO sign-in in its team is due, or it is not there.
func (s *Service) installationMissing(ctx context.Context, actor, id string, operator bool) error {
	var due bool
	if err := s.database.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_node_scopes s JOIN paperboat.selfhost_installations i ON i.id=s.installation_id AND i.state='active'
 WHERE s.installation_id=$1 AND s.scope_kind='team' AND paperboat.selfhost_scope_visible(s.scope_kind,s.scope_id,$2) AND NOT paperboat.team_member_sso_ok(s.scope_id,$2))`, id, actor).Scan(&due); err != nil {
		return err
	}
	if due && !operator {
		return teams.ErrSSORequired
	}
	return ErrInstallationNotFound
}

// decodeInventoryCursor returns the three cursor arguments of the list's order (nil for the first page).
func decodeInventoryCursor(cursor string, newest bool) ([3]any, error) {
	var out [3]any
	if cursor == "" {
		return out, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	var key []string
	if err != nil || json.Unmarshal(raw, &key) != nil || len(key) != 3-btoi(newest) {
		return out, ErrInvalid
	}
	for i, part := range key {
		if !utf8.ValidString(part) || strings.ContainsRune(part, 0) {
			return out, ErrInvalid
		}
		out[i] = part
	}
	if newest {
		if _, err := time.Parse(time.RFC3339Nano, key[0]); err != nil {
			return out, ErrInvalid
		}
		out[2] = nil
	}
	return out, nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
