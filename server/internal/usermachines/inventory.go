package usermachines

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/machineaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

type InventoryOptions struct {
	Limit, Offset   int
	Q, State, Owner string
	Closed          *bool
	MachineID       string // the terminal catalog's machine filter
	// After is the machine list's keyset cursor: the page starts after this machine's Position.
	After *InventoryPosition
	// Platform (linux, macos, windows, android, or app) and Tag (a workspace policy tag, without "tag:"; the policy stores it as tag:<name>) narrow the machine list.
	Platform, Tag string
	// Source narrows the list to machines paired from a recipe ("recipe") or not ("direct"); empty lists both.
	Source string
}

// appPlatforms is the one mapping from the Paperboat app kind to operating systems. The app filter
// includes current and planned app platforms; each machine still reports its own OS.
var appPlatforms = []string{"android", "ios", "ipados", "tvos"}

func inventoryPlatformFilter(platform string) string {
	if platform == "app" {
		return strings.Join(appPlatforms, ",")
	}
	return platform
}

func isAppPlatform(platform string) bool {
	for _, appPlatform := range appPlatforms {
		if platform == appPlatform {
			return true
		}
	}
	return false
}

// InventoryPosition is a machine list keyset position: the sort key (online machines first, then the lowercased
// alias) and the id.
type InventoryPosition struct{ Key, ID string }

// Position is where a listed machine stands in the machine list: the key listInventory sorted it by.
func (m UserMachine) Position() InventoryPosition {
	return InventoryPosition{Key: m.sortKey, ID: m.ID}
}

// ListInventory selects the authorized filtered page before describing runtime access; more reports whether
// machines follow the page (by offset or after a cursor).
func (s *Service) ListInventory(ctx context.Context, account string, opts InventoryOptions) (items []UserMachine, total int, more bool, err error) {
	if opts.Limit < 1 || opts.Limit > 200 || opts.Offset < 0 || (opts.After != nil && opts.Offset != 0) {
		return nil, 0, false, ErrInvalidMachineName
	}
	scope, scoped := workspace.FromContext(ctx)
	if scoped {
		if err := workspace.Validate(ctx, s.db, account, scope); err != nil {
			return nil, 0, false, err
		}
	}
	items, total, err = s.inventoryFlights.do(ctx, inventoryKey{account: account, token: auth.ScopedToken(ctx).String, scoped: scoped, scope: scope, opts: opts.key()}, func(ctx context.Context) ([]UserMachine, int, error) {
		return s.listInventory(ctx, account, opts)
	})
	if err != nil {
		return nil, 0, false, err
	}
	// listInventory reads one machine past the page to tell whether more follow.
	if len(items) > opts.Limit {
		return items[:opts.Limit], total, true, nil
	}
	return items, total, false, nil
}

// inventoryIDsRead, when set (tests only), runs between reading a page's ids and loading their rows.
var inventoryIDsRead func()

// listInventory computes one inventory page; ListInventory shares it between identical requests.
func (s *Service) listInventory(ctx context.Context, account string, opts InventoryOptions) ([]UserMachine, int, error) {
	with, predicate, args := inventoryFilter(ctx, account, opts)
	// One pass computes the page and the total; only a page past the end (offset > 0, no rows) needs a count.
	// The account's own personal machines short-circuit the access functions with their first branch (own,
	// personal, not deleted), which is what they would return: the functions cost ~1 ms per machine under load.
	total := -1
	// The window counts the whole filtered set before the cursor narrows it, so the total is the same on every page.
	var afterKey, afterID any
	if opts.After != nil {
		afterKey, afterID = opts.After.Key, opts.After.ID
	}
	n := len(args)
	// Phones are a branch of their own, only ever the account's own: the access rules above never see them.
	rowsOf := `(SELECT m.id,CASE WHEN m.online THEN '0' ELSE '1' END||lower(m.alias) AS k,false AS phone` + predicate + `
 UNION ALL SELECT p.id,CASE WHEN ` + phoneOnline + ` THEN '0' ELSE '1' END||lower(p.name),true` + phoneFilter + `) i`
	page := fmt.Sprintf(`) AS x WHERE $%d::text IS NULL OR (x.k,x.id) > ($%d::text,$%d::text) ORDER BY x.k,x.id LIMIT $%d OFFSET $%d`, n+1, n+1, n+2, n+3, n+4)
	ids := []string{}
	var out []UserMachine
	var items []*UserMachine // the computers of out
	var unleased []string
	phonesByID := map[string]UserMachine{}
	keys := map[string]string{}
	recipes := map[string]string{}
	// The page's ids and their rows come from one snapshot: read separately, a machine retired (disconnected,
	// revoked, deleted) between the two reads failed the whole list with 500.
	err := s.db.InReadOnlySnapshotKeepingPlans(ctx, func(ctx context.Context, tx *db.Tx) error {
		ids, total, unleased = ids[:0], -1, nil
		phoneIDs := []string{}
		clear(phonesByID)
		clear(recipes)
		clear(keys)
		rows, err := tx.Query(ctx, with+`SELECT x.id,x.total,coalesce((SELECT r.name FROM recipe_machines rm JOIN recipes r ON r.id=rm.recipe_id WHERE rm.machine_id=x.id AND (($3::text IS NOT NULL AND r.team_id=$3) OR ($3::text IS NULL AND r.team_id IS NULL AND r.account_id=$1) OR (NOT $2::boolean AND r.team_id IN (SELECT team_id FROM team_members WHERE account_id=$1 AND active))) LIMIT 1),''),x.k,x.phone FROM (SELECT i.*,count(*) OVER () AS total FROM `+rowsOf+page,
			append(args, afterKey, afterID, opts.Limit+1, opts.Offset)...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, recipe, key string
			var phone bool
			if err := rows.Scan(&id, &total, &recipe, &key, &phone); err != nil {
				rows.Close()
				return err
			}
			ids, keys[id] = append(ids, id), key
			if phone {
				phoneIDs = append(phoneIDs, id)
			}
			// The recipe each machine was paired from (the console's From recipes tab), read in the page's own query.
			if recipe != "" {
				recipes[id] = recipe
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if total < 0 && (opts.Offset != 0 || opts.After != nil) {
			if err := tx.QueryRow(ctx, with+"SELECT count(*) FROM "+rowsOf, args...).Scan(&total); err != nil {
				return err
			}
		}
		if inventoryIDsRead != nil {
			inventoryIDsRead()
		}
		// One query for the rows and one for their access description, not a Get (two queries, ~15 function calls
		// per machine) for each of up to 200 machines: an account with ~50 machines paid seconds per list.
		loaded, err := tx.Queries().ListUserMachinesByIDs(ctx, ids)
		if err != nil {
			return err
		}
		if len(phoneIDs) > 0 {
			found, err := phones(ctx, tx, account, phoneIDs, s.now().UTC().Add(-collectWithin))
			if err != nil {
				return err
			}
			for _, phone := range found {
				phonesByID[phone.ID] = phone
			}
		}
		byID := make(map[string]dbsqlc.UserMachine, len(loaded))
		for _, row := range loaded {
			byID[row.ID] = row
		}
		out = make([]UserMachine, 0, len(ids))
		for _, id := range ids {
			machine, ok := phonesByID[id]
			if row, computer := byID[id]; computer {
				machine, ok = mapMachine(row), true
				machine.Recipe = recipes[id]
			}
			if !ok {
				return fmt.Errorf("machine inventory changed: %w", ErrNotFound)
			}
			machine.sortKey = keys[id]
			out = append(out, machine)
		}
		items = make([]*UserMachine, 0, len(out))
		for i := range out {
			if out[i].Phone == nil {
				items = append(items, &out[i])
			}
		}
		if len(items) > 0 {
			unleased, err = readMachineAccess(ctx, tx, account, items)
		}
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	total = max(total, 0)
	if err := s.finishMachineAccess(ctx, account, unleased, items); err != nil {
		return nil, 0, err
	}
	if err := s.describeManagedSSH(ctx, account, items...); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// phoneFilter is the machine list's filters ($1..$10, inventoryFilter) over the account's own signed-in phones: personal,
// never in a team's list, for a scoped token ($10), and not from a recipe.
const phoneFilter = ` FROM` + signedInPhone + `WHERE p.user_id=$1 AND $3::text IS NULL
 AND ($4='' OR position(lower($4) in lower(p.name||' '||p.id))>0)
 AND ($5='' OR $5=CASE WHEN ` + phoneOnline + ` THEN 'online' ELSE 'offline' END)
 AND $6 IN ('','mine',$1) AND ($7='' OR p.os=ANY(string_to_array($7,','))) AND $9<>'recipe' AND $10::text IS NULL
 AND ($8='' OR EXISTS(SELECT 1 FROM workspace_policy_tags tg JOIN workspace_policies o ON o.id=tg.policy_id
  WHERE o.owner_account=$1 AND tg.machine_id=p.id AND tg.tag='tag:'||$8))`

func (s *Service) ListTerminalSessionInventory(ctx context.Context, account, machineID string, opts InventoryOptions) ([]TerminalSession, int, error) {
	if opts.Limit < 1 || opts.Limit > 200 || opts.Offset < 0 {
		return nil, 0, ErrTerminalSessionInvalidName
	}
	machine, err := s.Get(ctx, account, machineID)
	if err != nil {
		return nil, 0, err
	}
	// Each listed session is loaded through the terminal capability check; a machine the
	// caller may not use for terminals (revoked, capability off) lists none instead of
	// selecting ids it then cannot load (a revoked machine's daemon got 500s polling this).
	var terminalAllowed bool
	if err := s.db.SQL().QueryRowContext(ctx, `SELECT paperboat.machine_capability_allowed($1,$2,'terminal') AND ($3::text IS NULL OR paperboat.api_token_scope_sees($3,$2,ARRAY['terminal']))`, account, machineID, auth.ScopedToken(ctx)).Scan(&terminalAllowed); err != nil {
		return nil, 0, err
	}
	if !terminalAllowed {
		return []TerminalSession{}, 0, nil
	}
	scoped, team := machineaccess.WorkspaceTeam(ctx)
	var teamID any
	if team.Valid {
		teamID = team.String
	}
	var closed any
	if opts.Closed != nil {
		closed = *opts.Closed
	}
	predicate := ` FROM user_machine_terminal_sessions t WHERE t.user_machine_id=$1 AND t.owner_account=$2 AND t.deleted_at IS NULL
 AND (NOT $3::boolean OR t.owner_team_id IS NOT DISTINCT FROM $4::text)
 AND ($5='' OR position(lower($5) in lower(t.name||' '||t.id))>0)
 AND ($6='' OR CASE WHEN t.desired_state<>'open' OR t.runtime_state IN ('closed','exited','deleted') THEN 'closed' WHEN t.runtime_state='running' THEN 'running' ELSE 'unavailable' END=$6)
 AND ($7='' OR $7='mine' OR t.owner_account=$7)
 AND ($8::boolean IS NULL OR (t.desired_state<>'open' OR t.runtime_state IN ('closed','exited','deleted'))=$8)`
	args := []any{machineID, account, scoped, teamID, opts.Q, opts.State, opts.Owner, closed}
	// Count, selected IDs and durable records belong to one inventory snapshot.
	tx, err := s.db.Pool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	var total int
	if err = tx.QueryRow(ctx, "SELECT count(*)"+predicate, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := tx.Query(ctx, "SELECT t.id"+predicate+" ORDER BY t.is_default DESC,t.last_activity_at DESC NULLS LAST,t.id LIMIT $9 OFFSET $10", append(args, opts.Limit, opts.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, 0, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, 0, err
	}
	records, err := listTerminalSessions(ctx, dbsqlc.New(tx), ids, machineID, account)
	if err != nil {
		return nil, 0, err
	}
	out := make([]TerminalSession, 0, len(records))
	for _, row := range records {
		out = append(out, s.listedTerminalSession(row, machine))
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// teamManager: $1 owns or administers team $3. Such an account, and the sharer of a machine, list the team's bound
// machines before any grant exists, so the machine they just added or moved can be found and given access.
const teamManager = `EXISTS(SELECT 1 FROM teams mt JOIN team_members mm ON mm.team_id=mt.team_id AND mm.account_id=$1 AND mm.active WHERE mt.team_id=$3 AND (mt.owner_account=$1 OR mm.role='admin'))`

// inventoryFilter is the machine list's authorization and filters ($1..$10) as a WITH clause and a FROM/WHERE
// predicate over live_user_machines m.
func inventoryFilter(ctx context.Context, account string, opts InventoryOptions) (with, predicate string, args []any) {
	scoped, team := machineaccess.WorkspaceTeam(ctx)
	var teamID any
	if team.Valid {
		teamID = team.String
	}
	// The candidates are a set-based superset of every access rule below: own personal machines, machines owned by a
	// team the account owns or administers (management), and team machines that a policy allow rule for a machine action
	// or a service of the machine may give the account (any role, account or group subject; denies left to the functions).
	// The access functions then decide each candidate. Without candidates they ran for every machine in the database
	// (28 s at 5k machines); with all of a team's machines as candidates, the ones the account cannot use failed
	// seven function calls each (1.5-4 s per list on production, the largest database load).
	// A team-scoped list ($3) takes candidates from that team only: the account's own personal machines failed six
	// team function calls each there (4.5-7 s per team list on production, 2026-11-16; every daemon lists each team).
	with = `WITH rules AS (
 SELECT tm.team_id,r.policy_id,r.target_kind,r.target_id FROM team_members tm
 JOIN workspace_policies p ON p.team_id=tm.team_id
 JOIN workspace_policy_rules r ON r.policy_id=p.id AND NOT r.deny AND r.action IN ('terminal','exec','managed_ssh','files','tunnel_manage','private_access','exit_node','inspect','replay','recording_view','machine_manage')
 WHERE tm.account_id=$1 AND tm.active AND ($3::text IS NULL OR tm.team_id=$3) AND (r.subject_kind IN ('all','role') OR (r.subject_kind='account' AND r.subject_id=$1)
  OR (r.subject_kind='group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id=r.policy_id AND g.group_name=r.subject_id AND g.account_id=$1)))
), candidates AS (
 SELECT m.id FROM user_machines m WHERE $3::text IS NULL AND m.user_id=$1 AND m.owner_team_id IS NULL
 UNION SELECT m.id FROM teams t JOIN team_members tm ON tm.team_id=t.team_id AND tm.account_id=$1 AND tm.active AND (t.owner_account=$1 OR tm.role='admin')
  AND ($3::text IS NULL OR t.team_id=$3)
  JOIN user_machines m ON m.owner_team_id=t.team_id
 UNION SELECT b.resource_id FROM team_resource_bindings b WHERE $3::text IS NOT NULL AND b.team_id=$3 AND b.resource_kind='machine' AND b.active
  AND (b.owner_account=$1 OR ` + teamManager + `)
 UNION SELECT b.resource_id FROM rules r JOIN team_resource_bindings b ON b.team_id=r.team_id AND b.resource_kind='machine' AND b.active AND b.resource_id=r.target_id WHERE r.target_kind IN ('machine','machine_services')
 UNION SELECT b.resource_id FROM rules r JOIN workspace_policy_tags tg ON tg.policy_id=r.policy_id AND tg.tag=r.target_id
  JOIN team_resource_bindings b ON b.team_id=r.team_id AND b.resource_kind='machine' AND b.active AND b.resource_id=tg.machine_id WHERE r.target_kind='tag'
 UNION SELECT b.resource_id FROM rules r JOIN team_resource_bindings b ON b.team_id=r.team_id AND b.resource_kind='machine' AND b.active WHERE r.target_kind='all_machines'
 UNION SELECT b.resource_id FROM rules r JOIN machine_port_names n ON n.id=r.target_id AND (n.scope='machine' OR n.kind<>'port')
  JOIN team_resource_bindings b ON b.team_id=r.team_id AND b.resource_kind='machine' AND b.active AND b.resource_id=n.machine_id AND b.team_id=n.owner_team_id WHERE r.target_kind='service'
 UNION SELECT b.resource_id FROM rules r JOIN team_resource_bindings b ON b.team_id=r.team_id AND b.resource_kind='machine' AND b.active
  WHERE r.target_kind='all_services' AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id=b.resource_id AND n.owner_team_id=b.team_id AND (n.scope='machine' OR n.kind<>'port'))
) `
	// The team branch is team_machine_capability_allowed's body: the binding once per machine, then the policy per
	// capability (the private_access switch does not apply to these six). Nested in SQL functions, every call planned
	// the inner functions again (~1 ms per machine and capability).
	// OFFSET 0 keeps the candidates a fence: without it the planner scanned every machine in the database and ran
	// the access functions on each before applying the candidate list (1 s per unscoped list on prod at ~300
	// machines in total, 2026-11-12; the edges' and daemons' control calls queued behind it).
	predicate = ` FROM (SELECT l.* FROM candidates c CROSS JOIN LATERAL (SELECT * FROM live_user_machines WHERE id=c.id OFFSET 0) l OFFSET 0) m WHERE (
 (NOT $2::boolean AND ((m.owner_team_id IS NULL AND m.user_id=$1) OR machine_upkeep_allowed($1,m.id) OR EXISTS(SELECT 1 FROM unnest(ARRAY['terminal','exec','managed_ssh','files','tunnel_manage']) cap WHERE machine_capability_allowed($1,m.id,cap))
  OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=m.id AND b.active AND team_machine_reached($1,b.team_id,m.id))))
 OR ($2::boolean AND $3::text IS NULL AND m.user_id=$1 AND m.owner_team_id IS NULL)
 OR ($2::boolean AND $3::text IS NOT NULL AND EXISTS(SELECT 1 FROM teams t JOIN team_members member USING(team_id) WHERE t.team_id=$3 AND t.deleted_at IS NULL AND NOT t.suspended AND member.account_id=$1 AND member.active)
 AND ((m.owner_team_id=$3 AND machine_upkeep_allowed($1,m.id)) OR (team_machine_bound_for($1,$3,m.id) AND EXISTS(SELECT 1 FROM unnest(ARRAY['terminal','exec','managed_ssh','files','tunnel_manage']) cap WHERE NOT isempty(workspace_policy_rule_ports($1,$3,m.id,cap))))
  OR (team_machine_bound_for($1,$3,m.id) AND ((m.owner_team_id IS NULL AND m.user_id=$1) OR ` + teamManager + `)) OR team_machine_reached($1,$3,m.id))))
 AND ($4='' OR position(lower($4) in lower(m.alias||' '||m.id||' '||coalesce((SELECT '127.100.'||(l.address_slot/256)||'.'||(l.address_slot%256)
  FROM control_sync_leases l WHERE l.account_id=$1 AND l.machine_id=m.id),'')))>0 OR lower(m.alias)=split_part(lower($4),'.',1))
 AND ($5='' OR m.state=$5)
 AND ($6='' OR ($6='mine' AND m.user_id=$1 AND m.owner_team_id IS NULL) OR ($6='shared' AND (m.user_id<>$1 OR m.owner_team_id IS NOT NULL)) OR m.user_id=$6)
 AND (($7='' AND $8='' AND $9='') OR machine_details_visible($1,m.id))
 AND ($7='' OR m.platform=ANY(string_to_array($7,',')))
 AND ($8='' OR EXISTS(SELECT 1 FROM workspace_policy_tags tg JOIN workspace_policies p ON p.id=tg.policy_id
  WHERE tg.machine_id=m.id AND tg.tag='tag:'||$8 AND (($3::text IS NOT NULL AND p.team_id=$3)
   OR ($3::text IS NULL AND p.team_id IS NULL AND p.owner_account=$1)
   OR (NOT $2::boolean AND p.team_id IN (SELECT team_id FROM team_members WHERE account_id=$1 AND active)))))
 AND ($9='' OR ($9='recipe')=EXISTS(SELECT 1 FROM recipe_machines rm JOIN recipes r ON r.id=rm.recipe_id WHERE rm.machine_id=m.id AND (($3::text IS NOT NULL AND r.team_id=$3) OR ($3::text IS NULL AND r.team_id IS NULL AND r.account_id=$1) OR (NOT $2::boolean AND r.team_id IN (SELECT team_id FROM team_members WHERE account_id=$1 AND active)))))
 AND ($10::text IS NULL OR api_token_scope_sees($10,m.id,NULL))`
	return with, predicate, []any{account, scoped, teamID, opts.Q, opts.State, opts.Owner, inventoryPlatformFilter(opts.Platform), opts.Tag, opts.Source, auth.ScopedToken(ctx)}
}
