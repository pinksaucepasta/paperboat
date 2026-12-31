package teams

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// The workspace policy (PLAN F18) is part of team permissions: the store lives here so that a
// save is serialized with membership and machine changes (Lock) and fences decisions through
// the team generation exactly as a grant change did.

var (
	ErrPolicyConflict    = errors.New("the policy changed since it was read; reload it and try again")
	ErrPolicyForbidden   = errors.New("you cannot change this part of the policy")
	ErrPolicyUnavailable = errors.New("this policy version does not exist")
)

// PolicyInvalidError carries the validation errors of a refused policy file.
type PolicyInvalidError struct{ Errors policy.Errors }

func (e *PolicyInvalidError) Error() string { return "the policy file is invalid: " + e.Errors.Error() }

// refusalFor is a refused save as a member with role may see it: the file's own tests and rules name people and machines
// one who does not read the policy does not see.
func refusalFor(role string, err error) error {
	var invalid *PolicyInvalidError
	if errors.As(err, &invalid) && !ReadsPolicy(role) {
		return &PolicyInvalidError{Errors: policy.Errors{{Code: "policy_refuses", Message: "the access policy does not allow this change; ask an owner or admin"}}}
	}
	return err
}

// PolicyUnconfirmedError is returned by a save that changes access without the matching
// confirmation; the caller shows Changes and repeats the request with Confirm.
type PolicyUnconfirmedError struct {
	Changes []policy.Change
	Confirm string
}

func (e *PolicyUnconfirmedError) Error() string {
	return fmt.Sprintf("this save changes %d access entries; confirm them", len(e.Changes))
}

// Workspace names one policy: a team, or a personal workspace by its owner.
type Workspace struct {
	TeamID string
	Owner  string
}

func (w Workspace) column() (string, string) {
	if w.TeamID != "" {
		return "team_id", w.TeamID
	}
	return "owner_account", w.Owner
}

type storedPolicy struct {
	id                 int64
	version            uint64
	source             string
	digest             string
	allowPrivateAccess bool
	updatedAt          time.Time
	updatedBy          string
	apiToken           string
	recipe             string
	message            string
}

func digest(source []byte) string {
	sum := sha256.Sum256(source)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// DefaultAccess is who can open a new tunnel of the workspace when its creator does not choose: the policy
// file's default_access, public when it sets none. A stored file that cannot be read is an error, never public.
func DefaultAccess(ctx context.Context, database *db.DB, w Workspace) (policy.DefaultAccess, error) {
	col, key := w.column()
	var source string
	err := database.Pool().QueryRow(ctx, `SELECT source FROM paperboat.workspace_policies WHERE `+col+`=$1`, key).Scan(&source)
	if errors.Is(err, pgx.ErrNoRows) {
		return policy.Document{}.Defaults(), nil
	}
	if err != nil {
		return policy.DefaultAccess{}, err
	}
	return parseDefaultAccess(source)
}

func parseDefaultAccess(source string) (policy.DefaultAccess, error) {
	d, errs := policy.Parse([]byte(source))
	if len(errs) > 0 {
		return policy.DefaultAccess{}, fmt.Errorf("read the workspace policy's default access: %w", errs)
	}
	return d.Defaults(), nil
}

// DefaultAccessTx is DefaultAccess for the account's personal workspace (key "") and each of these teams.
func DefaultAccessTx(ctx context.Context, tx *db.Tx, account string, teamIDs []string) (map[string]policy.DefaultAccess, error) {
	out := map[string]policy.DefaultAccess{"": policy.Document{}.Defaults()}
	for _, id := range teamIDs {
		out[id] = policy.Document{}.Defaults()
	}
	rows, err := tx.Query(ctx, `SELECT coalesce(team_id,''),source FROM workspace_policies WHERE owner_account=$1 OR team_id=ANY($2)`, account, teamIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var team, source string
		if err := rows.Scan(&team, &source); err != nil {
			return nil, err
		}
		if out[team], err = parseDefaultAccess(source); err != nil {
			// One unreadable file must not hide every workspace; the forms then start from private.
			out[team] = policy.DefaultAccess{Tunnels: policy.AccessPrivate}
		}
	}
	return out, rows.Err()
}

// RecordingSharingTx is who the workspace's recordings may be shared with: the policy file's recording_sharing. A stored
// file that cannot be read shares nothing.
func RecordingSharingTx(ctx context.Context, tx *db.Tx, w Workspace) (string, error) {
	col, key := w.column()
	var source string
	err := tx.QueryRow(ctx, `SELECT source FROM workspace_policies WHERE `+col+`=$1`, key).Scan(&source)
	if errors.Is(err, pgx.ErrNoRows) {
		return policy.Document{}.RecordingShares(), nil
	}
	if err != nil {
		return "", err
	}
	d, errs := policy.Parse([]byte(source))
	if len(errs) > 0 {
		return policy.RecordingSharingOff, nil
	}
	return d.RecordingShares(), nil
}

// HoldFilesTx is team's rule on which machines may keep files for an offline computer (hold_files): it answers for one
// kind of machine, policy.HoldFilesOwn, Team or Any. In a personal workspace (team is "") only machines of the sender
// hold. A stored policy that cannot be read lets nothing hold.
func HoldFilesTx(ctx context.Context, tx *db.Tx, team string) (func(kind string) bool, error) {
	if team == "" {
		return func(kind string) bool { return kind == policy.HoldFilesOwn }, nil
	}
	var source string
	err := tx.QueryRow(ctx, `SELECT source FROM workspace_policies WHERE team_id=$1`, team).Scan(&source)
	if errors.Is(err, pgx.ErrNoRows) {
		return policy.Document{}.MayHoldFiles, nil
	}
	if err != nil {
		return nil, err
	}
	d, errs := policy.Parse([]byte(source))
	if len(errs) != 0 {
		return func(string) bool { return false }, nil
	}
	return d.MayHoldFiles, nil
}

// emptyPolicy is version 1 of a workspace that has none yet.
const emptyPolicy = "{\n" + defaultAccessLine + "  \"rules\": []\n}\n"

// defaultAccessLine says what holds without it, so that people find where to change it.
const defaultAccessLine = "  \"default_access\": {\"tunnels\": \"public\"},\n"

// teamDefaultPolicy is a new team's version 1: owners and admins use the team ENV, as before
// the policy owned it (the owner keeps it regardless, by the owner guardrail).
const teamDefaultPolicy = "{\n  \"allow_private_access\": false,\n  \"approve_new_machines\": true,\n" + defaultAccessLine + "  \"rules\": [\n    {\"src\": [\"role:admin\"], \"dst\": [\"env:team\"], \"allow\": [\"env_read\", \"env_write\"]}\n  ]\n}\n"

// policyTx returns the workspace's current policy, creating version 1 when it has none (a
// personal workspace; teams get theirs when created). Lock must be held.
func policyTx(ctx context.Context, tx *db.Tx, w Workspace) (storedPolicy, error) {
	col, key := w.column()
	var p storedPolicy
	err := tx.QueryRow(ctx, `SELECT id,version,source,digest,allow_private_access,updated_at,coalesce(updated_by,''),coalesce(updated_with_api_token,''),coalesce(updated_with_recipe,''),message FROM workspace_policies WHERE `+col+`=$1 FOR UPDATE`, key).
		Scan(&p.id, &p.version, &p.source, &p.digest, &p.allowPrivateAccess, &p.updatedAt, &p.updatedBy, &p.apiToken, &p.recipe, &p.message)
	if !errors.Is(err, pgx.ErrNoRows) {
		return p, err
	}
	source := emptyPolicy
	if w.TeamID != "" {
		source = teamDefaultPolicy
	}
	p = storedPolicy{version: 1, source: source, digest: digest([]byte(source))}
	err = tx.QueryRow(ctx, `INSERT INTO workspace_policies(`+col+`,version,source,digest) VALUES($1,1,$2,$3) RETURNING id,updated_at`, key, p.source, p.digest).Scan(&p.id, &p.updatedAt)
	if err != nil {
		return p, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO workspace_policy_versions(policy_id,version,kind,source,digest) VALUES($1,1,'saved',$2,$3)`, p.id, p.source, p.digest); err != nil {
		return p, err
	}
	inv, err := policyInventoryTx(ctx, tx, w)
	if err != nil {
		return p, err
	}
	return p, storeRowsTx(ctx, tx, p.id, compileStored(p.source, inv).Store(), inv)
}

// InitTeamPolicyTx gives a team just created (owner already a member) its version 1.
func InitTeamPolicyTx(ctx context.Context, tx *db.Tx, team string) error {
	_, err := policyTx(ctx, tx, Workspace{TeamID: team})
	return err
}

// policyInventoryTx is what a policy of w is compiled against: the stored file, and drafts that are not stored.
func policyInventoryTx(ctx context.Context, tx *db.Tx, w Workspace, drafts ...string) (policy.Inventory, error) {
	inv := policy.Inventory{Team: w.TeamID != "", TeamID: w.TeamID}
	var rows pgx.Rows
	var err error
	if w.TeamID != "" {
		rows, err = tx.Query(ctx, `SELECT m.account_id,u.primary_email,u.display_name,CASE WHEN t.owner_account=m.account_id THEN 'owner' ELSE m.role END FROM team_members m JOIN teams t USING(team_id) JOIN users u ON u.id=m.account_id WHERE m.team_id=$1 AND m.active ORDER BY m.account_id`, w.TeamID)
	} else {
		rows, err = tx.Query(ctx, `SELECT id,primary_email,display_name,'owner' FROM users WHERE id=$1`, w.Owner)
	}
	if err != nil {
		return inv, err
	}
	for rows.Next() {
		var m policy.Member
		if err = rows.Scan(&m.AccountID, &m.Email, &m.Name, &m.Role); err != nil {
			rows.Close()
			return inv, err
		}
		inv.Members = append(inv.Members, m)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return inv, err
	}
	return inv, policyObjectsTx(ctx, tx, w, &inv, drafts...)
}

// policyInventoryForTx is policyInventoryTx for a decision about the stored file source and a few accounts, without the
// team's whole member list: its members are accounts, those source names, and the owners of the workspace's machines,
// services, tunnels. Every other member differs from the next only by role and by the provider's groups that the file names,
// so one member stands for all of a role in the same groups: others has their number by the policy label of the one ("user:..."). With nil accounts it reads every member.
func policyInventoryForTx(ctx context.Context, tx *db.Tx, w Workspace, source string, accounts []string) (inv policy.Inventory, others map[string]int, err error) {
	named, ok := policy.NamedAccounts([]byte(source))
	if w.TeamID == "" || !ok || accounts == nil {
		inv, err = policyInventoryTx(ctx, tx, w)
		return inv, nil, err
	}
	inv = policy.Inventory{Team: true, TeamID: w.TeamID}
	if err = policyObjectsTx(ctx, tx, w, &inv); err != nil {
		return inv, nil, err
	}
	named = append(named, accounts...)
	for _, m := range inv.Machines {
		named = append(named, m.PersonalOwner)
	}
	for _, s := range inv.Services {
		named = append(named, s.Publisher)
	}
	for _, r := range inv.Resources {
		named = append(named, r.Owner)
	}
	slices.Sort(named)
	named = slices.Compact(named) // once each: a team has thousands of tunnels and few owners
	groups, people := []string{}, []string{}
	for _, g := range inv.ProviderGroups {
		for _, a := range g.Accounts {
			groups, people = append(groups, g.ID), append(people, a)
		}
	}
	rows, err := tx.Query(ctx, `WITH members AS (
 SELECT m.account_id,CASE WHEN t.owner_account=m.account_id THEN 'owner' ELSE m.role END AS role,m.account_id=ANY($2::text[]) AS named,coalesce(g.in_groups,'') AS in_groups
 FROM team_members m JOIN teams t USING(team_id)
 LEFT JOIN (SELECT account,string_agg(DISTINCT id,' ' ORDER BY id) AS in_groups FROM unnest($3::text[],$4::text[]) x(id,account) GROUP BY account) g ON g.account=m.account_id
 WHERE m.team_id=$1 AND m.active)
SELECT m.account_id,u.primary_email,m.role,0,'' FROM members m JOIN users u ON u.id=m.account_id WHERE m.named
UNION ALL SELECT rtrim('*'||role||' '||in_groups),rtrim('*'||role||' '||in_groups),role,count(*)::int,in_groups FROM members WHERE NOT named GROUP BY role,in_groups ORDER BY 1`, w.TeamID, named, groups, people)
	if err != nil {
		return inv, nil, err
	}
	defer rows.Close()
	others = map[string]int{}
	for rows.Next() {
		var m policy.Member
		var alike int
		var in string
		if err = rows.Scan(&m.AccountID, &m.Email, &m.Role, &alike, &in); err != nil {
			return inv, nil, err
		}
		inv.Members = append(inv.Members, m)
		if alike > 0 {
			others["user:"+m.Email] = alike
			for i, g := range inv.ProviderGroups {
				if slices.Contains(strings.Fields(in), g.ID) {
					inv.ProviderGroups[i].Accounts = append(g.Accounts, m.AccountID)
				}
			}
		}
	}
	return inv, others, rows.Err()
}

// policyObjectsTx fills in what a policy of w names besides members.
func policyObjectsTx(ctx context.Context, tx *db.Tx, w Workspace, inv *policy.Inventory, drafts ...string) error {
	var rows pgx.Rows
	var err error
	if w.TeamID != "" {
		// A shared personal machine's own policy can turn a service off there for everyone (Machine.Off) or for its owner.
		rows, err = tx.Query(ctx, `SELECT m.id,m.alias,CASE WHEN m.owner_team_id IS NULL THEN m.user_id ELSE '' END,m.user_id,
		 ARRAY(SELECT c FROM unnest($2::text[]) c WHERE m.owner_team_id IS NULL AND machine_policy_denies('',m.id,c)),
		 ARRAY(SELECT c FROM unnest($2::text[]) c WHERE m.owner_team_id IS NULL AND machine_policy_denies(m.user_id,m.id,c))
		 FROM team_resource_bindings b JOIN live_user_machines m ON m.id=b.resource_id WHERE b.team_id=$1 AND b.resource_kind='machine' AND b.active ORDER BY m.id`, w.TeamID,
			slices.Concat(policy.MachineCapabilities, []string{policy.ActionPublishService, policy.ActionPublicTunnel}, policy.SharedTerminalActions))
	} else {
		rows, err = tx.Query(ctx, `SELECT id,alias,user_id,user_id,'{}'::text[],'{}'::text[] FROM live_user_machines WHERE user_id=$1 AND owner_team_id IS NULL ORDER BY id`, w.Owner)
	}
	if err != nil {
		return err
	}
	for rows.Next() {
		var m policy.Machine
		if err = rows.Scan(&m.ID, &m.Alias, &m.PersonalOwner, &m.AddedBy, &m.Off, &m.OwnerOff); err != nil {
			rows.Close()
			return err
		}
		inv.Machines = append(inv.Machines, m)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if w.TeamID == "" {
		if err = policyAppsTx(ctx, tx, w.Owner, inv); err != nil {
			return err
		}
	}
	if w.TeamID != "" {
		if err = policyLeftTx(ctx, tx, w.TeamID, inv); err != nil {
			return err
		}
	}
	if err = policyFileTx(ctx, tx, w, inv, drafts); err != nil {
		return err
	}
	// Services the workspace publishes on those machines, for service: rules (a name list per machine: names under it, and its LAN hosts with a workspace name).
	if w.TeamID != "" {
		rows, err = tx.Query(ctx, `SELECT n.id,n.name||coalesce((SELECT '.'||d.name FROM machine_port_names d WHERE d.id=n.device_id),''),n.machine_id,n.kind,coalesce(n.port,0),coalesce(n.target,''),n.created_by FROM team_resource_bindings b JOIN live_user_machines m ON m.id=b.resource_id
		 JOIN machine_port_names n ON n.machine_id=m.id AND n.owner_team_id=b.team_id AND (n.scope='machine' OR n.kind<>'port') WHERE b.team_id=$1 AND b.resource_kind='machine' AND b.active ORDER BY n.id`, w.TeamID)
	} else {
		rows, err = tx.Query(ctx, `SELECT n.id,n.name||coalesce((SELECT '.'||d.name FROM machine_port_names d WHERE d.id=n.device_id),''),n.machine_id,n.kind,coalesce(n.port,0),coalesce(n.target,''),n.created_by FROM live_user_machines m
		 JOIN machine_port_names n ON n.machine_id=m.id AND n.owner_account_id=$1 AND (n.scope='machine' OR n.kind<>'port') WHERE m.user_id=$1 AND m.owner_team_id IS NULL ORDER BY n.id`, w.Owner)
	}
	if err != nil {
		return err
	}
	for rows.Next() {
		var s policy.Service
		if err = rows.Scan(&s.ID, &s.Name, &s.MachineID, &s.Kind, &s.Port, &s.Target, &s.Publisher); err != nil {
			rows.Close()
			return err
		}
		inv.Services = append(inv.Services, s)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	// Unpublished services a deny still names: the deny holds for their port or target (policy.Service.Gone).
	col, key := w.column()
	rows, err = tx.Query(ctx, `SELECT DISTINCT r.target_id,r.service_machine,r.service_kind,coalesce(r.service_port,0),coalesce(r.service_target,'') FROM workspace_policies w JOIN workspace_policy_rules r ON r.policy_id=w.id
	 WHERE w.`+col+`=$1 AND r.deny AND r.target_kind='service' AND r.service_machine IS NOT NULL AND NOT EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id=r.target_id) ORDER BY 1`, key)
	if err != nil {
		return err
	}
	for rows.Next() {
		s := policy.Service{Gone: true}
		if err = rows.Scan(&s.ID, &s.MachineID, &s.Kind, &s.Port, &s.Target); err != nil {
			rows.Close()
			return err
		}
		if slices.ContainsFunc(inv.Machines, func(m policy.Machine) bool { return m.ID == s.MachineID }) {
			inv.Services = append(inv.Services, s)
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil || w.TeamID == "" {
		return err
	}
	// Tunnels bound to the team, for inspect/replay rules.
	rows, err = tx.Query(ctx, `SELECT t.id,t.name,t.created_by_host_id,coalesce(tunnel_maker(t.id),'') FROM team_resource_bindings b JOIN tunnels t ON t.id=b.resource_id
	   WHERE b.team_id=$1 AND b.resource_kind='tunnel' AND b.active AND t.deleted_at IS NULL AND `+endpoints.UnlapsedTunnel+` ORDER BY t.id`, w.TeamID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r policy.Resource
		if err = rows.Scan(&r.ID, &r.Name, &r.MachineID, &r.Owner); err != nil {
			return err
		}
		inv.Resources = append(inv.Resources, r)
	}
	return rows.Err()
}

// policyFileTx adds what the workspace connected and the stored file names: the config sync repositories, and a team's groups
// from its identity provider with its domains. What the file still names after it is gone is added too.
func policyFileTx(ctx context.Context, tx *db.Tx, w Workspace, inv *policy.Inventory, drafts []string) error {
	repositories := `SELECT external_repository_id AS id,display_name AS name,num_nonnulls(installation_id,token_ciphertext)>0 AS server_reads FROM team_config_repositories WHERE team_id=$1`
	file := policyFileSQL
	if w.TeamID == "" {
		repositories = `SELECT id,display_name AS name,false AS server_reads FROM control_config_repositories WHERE owner_user_id=$1 AND state='active' AND credential_capability IS DISTINCT FROM 'team_repository'`
		file = `coalesce((SELECT source FROM workspace_policies WHERE owner_account=$1),''),'[]'::jsonb,false,'{}'::text[]`
	}
	_, key := w.column()
	var source string
	var signIn bool
	// One query for all of it, also while the first version is made and there is no file yet.
	if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT jsonb_agg(jsonb_build_object('ID',r.id,'Name',r.name,'ServerReads',r.server_reads) ORDER BY r.id) FROM (`+repositories+`) r),'[]'),`+file, key).
		Scan(&inv.Repositories, &source, &inv.ProviderGroups, &signIn, &inv.Domains); err != nil {
		return err
	}
	for _, r := range policy.StoredRepositories([]byte(source)) {
		if !slices.ContainsFunc(inv.Repositories, func(known policy.Repository) bool { return known.ID == r.ID }) {
			r.Gone = true
			inv.Repositories = append(inv.Repositories, r)
		}
	}
	return providerGroupsTx(ctx, tx, w.TeamID, inv, signIn, source, drafts)
}

// policyLeftTx adds who added a machine the team owns and is no longer in it: added-by: targets go on naming them.
func policyLeftTx(ctx context.Context, tx *db.Tx, team string, inv *policy.Inventory) error {
	rows, err := tx.Query(ctx, `SELECT u.id,u.primary_email FROM users u WHERE u.id IN (SELECT m.user_id FROM team_resource_bindings b
	  JOIN live_user_machines m ON m.id=b.resource_id WHERE b.team_id=$1 AND b.resource_kind='machine' AND b.active AND m.owner_team_id=$1)
	 AND NOT EXISTS(SELECT 1 FROM team_members t WHERE t.team_id=$1 AND t.account_id=u.id AND t.active) ORDER BY u.id`, team)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var m policy.Member
		if err := rows.Scan(&m.AccountID, &m.Email); err != nil {
			return err
		}
		inv.Left = append(inv.Left, m)
	}
	return rows.Err()
}

// policyAppsTx adds the account's signed-in apps, those its machine list shows: they can be tagged.
func policyAppsTx(ctx context.Context, tx *db.Tx, owner string, inv *policy.Inventory) error {
	rows, err := tx.Query(ctx, `SELECT p.id,p.name FROM phones p JOIN cli_client_sessions s ON s.id=p.session_id AND s.user_id=p.user_id
	 WHERE p.user_id=$1 AND s.device_type='app' AND s.state='active' AND s.revoked_at IS NULL ORDER BY p.id`, owner)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		a := policy.Machine{PersonalOwner: owner}
		if err := rows.Scan(&a.ID, &a.Alias); err != nil {
			return err
		}
		inv.Apps = append(inv.Apps, a)
	}
	return rows.Err()
}

// approveExceptGroup holds the accounts of approve_new_machines' except among the policy's stored groups; no group of a
// file can have this name.
const approveExceptGroup = "approve_new_machines:except"

// storeRowsTx replaces the enforcement rows of a policy. A service: rule also stores what the service was then.
func storeRowsTx(ctx context.Context, tx *db.Tx, id int64, s policy.Stored, inv policy.Inventory) error {
	services := map[string]policy.Service{}
	for _, v := range inv.Services {
		services[v.ID] = v
	}
	for _, table := range []string{"workspace_policy_rules", "workspace_policy_groups", "workspace_policy_tags"} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE policy_id=$1`, id); err != nil {
			return err
		}
	}
	for _, r := range s.Rows {
		var named policy.Service
		if r.TargetKind == "service" {
			named = services[r.TargetID]
		}
		for _, p := range r.Ports {
			if _, err := tx.Exec(ctx, `INSERT INTO workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports,service_machine,service_kind,service_target,service_port,service_range)
			 VALUES($1,$2,$3,$4,$5,$6,$7,$8,int4range($9,$10,'[]'),nullif($11,''),nullif($12,''),nullif($13,''),nullif($14::int,0),nullif($15,''))`,
				id, r.Rule, r.Deny, r.SubjectKind, r.SubjectID, r.TargetKind, r.TargetID, r.Action, p.From, p.To, named.MachineID, named.Kind, named.Target, named.Port, r.TargetRange); err != nil {
				return err
			}
		}
	}
	for name, accounts := range storedGroups(s) {
		if _, err := tx.Exec(ctx, `INSERT INTO workspace_policy_groups(policy_id,group_name,account_id) SELECT $1,$2,a FROM unnest($3::text[]) a ON CONFLICT DO NOTHING`, id, name, accounts); err != nil {
			return err
		}
	}
	for name, machines := range s.Tags {
		for _, m := range machines {
			if _, err := tx.Exec(ctx, `INSERT INTO workspace_policy_tags(policy_id,tag,machine_id) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, id, name, m); err != nil {
				return err
			}
		}
	}
	return nil
}

// external renders a stored file (machine:#<id>, user:#<account>) with current names.
func external(source string, inv policy.Inventory) []byte {
	out, err := policy.Externalize([]byte(source), inv)
	if err != nil {
		return []byte(source)
	}
	return out
}

// compileStored compiles a stored policy for comparison. A stored file always compiles after
// Externalize dropped departed references; if it does not (a bug), it compares as empty.
func compileStored(source string, inv policy.Inventory) policy.Compiled {
	d, errs := policy.Parse(external(source, inv))
	if len(errs) == 0 {
		if c, errs := policy.Compile(d, inv, policy.Limits{}); len(errs) == 0 {
			return c
		}
	}
	empty, _ := policy.Compile(policy.Document{}, inv, policy.Limits{})
	return empty
}

// confirmation is the digest of a change list: a save with changes must quote it.
func confirmation(changes []policy.Change) string {
	b, _ := json.Marshal(changes)
	return digest(b)
}

// policySave is one write of a policy file.
type policySave struct {
	actor    string // account; empty for a system rewrite
	recipe   string
	source   []byte
	expected uint64 // 0 skips the version check (system rewrites)
	message  string
	confirm  string // ignored when confirmed is true
	kind     string // saved, restored or rewritten
	// confirmed skips the access-change confirmation: system rewrites (renames, removals) and
	// the simple view's own edits, which the user made explicitly.
	confirmed bool
	// inv and others are policyInventoryForTx's answer, when source was edited against that; without them the save reads
	// every member, which the confirmation's change list needs.
	inv    *policy.Inventory
	others map[string]int
}

// compileForSave validates a file being saved. A system rewrite (a machine unshared, a member
// gone) only drops references, so it is compiled without the file's tests, which may name
// what is gone.
func compileForSave(in policySave, inv policy.Inventory, limits policy.Limits) (policy.Compiled, policy.Errors) {
	inv.KeepsGroups = in.confirmed // an edit of something else is not refused for a group that is gone
	if in.kind != "rewritten" {
		_, c, errs := policy.Validate(in.source, inv, limits)
		return c, errs
	}
	d, errs := policy.Parse(in.source)
	if len(errs) > 0 {
		return policy.Compiled{}, errs
	}
	return policy.Compile(d, inv, policy.Limits{})
}

// refreshPolicyTx stores the policy again after machines or members left the workspace,
// without their references (a machine shared again or a member who rejoins starts with no
// access, as with grants before). Lock must be held.
func refreshPolicyTx(ctx context.Context, tx *db.Tx, w Workspace, actor string) error {
	_, err := followPolicyTx(ctx, tx, w, actor, "Removed machines or members that left the workspace")
	return err
}

// savePolicyTx validates and stores a new version. Lock must be held; callers check rights.
// cfg bounds the file; its zero value (system rewrites) checks no limits and prunes nothing.
func savePolicyTx(ctx context.Context, tx *db.Tx, w Workspace, cfg config.WorkspacePolicy, in policySave) (storedPolicy, []policy.Change, error) {
	cur, err := policyTx(ctx, tx, w)
	if err != nil {
		return cur, nil, err
	}
	if in.expected != 0 && in.expected != cur.version {
		return cur, nil, ErrPolicyConflict
	}
	inv := policy.Inventory{}
	if in.inv != nil {
		inv = *in.inv
	} else if inv, err = policyInventoryTx(ctx, tx, w, string(in.source)); err != nil {
		return cur, nil, err
	}
	next, errs := compileForSave(in, inv, cfg.Limits())
	if len(errs) == 0 && w.TeamID != "" && in.kind != "rewritten" {
		errs, err = recordingEntitlementTx(ctx, tx, w.TeamID, next)
		if err != nil {
			return cur, nil, err
		}
	}
	if len(errs) > 0 {
		return cur, nil, &PolicyInvalidError{Errors: errs}
	}
	changes := policy.Changes(compileStored(cur.source, inv), next)
	if len(changes) > 0 && !in.confirmed && in.confirm != confirmation(changes) {
		return cur, changes, &PolicyUnconfirmedError{Changes: changes, Confirm: confirmation(changes)}
	}
	internal, err := policy.Internalize(in.source, inv)
	if err != nil {
		return cur, nil, err
	}
	in.source = internal
	if digest(in.source) == cur.digest {
		return cur, nil, nil
	}
	gained, lost := changeCounts(changes, in.others)
	next0 := cur
	next0.version, next0.source, next0.digest, next0.message = cur.version+1, string(in.source), digest(in.source), in.message
	next0.updatedBy, next0.apiToken, next0.recipe = in.actor, "", in.recipe
	next0.allowPrivateAccess = next.AllowPrivateAccess && w.TeamID != ""
	// Rules first: advancing the version runs the trigger that revokes sessions the new rules
	// no longer allow, and tells the team's machines to refresh their access.
	if err = applyRowsTx(ctx, tx, w, cur.id, next, inv); err != nil {
		return cur, nil, err
	}
	if err = readNewGroupsTx(ctx, tx, w.TeamID, cur.source, next0.source); err != nil {
		return cur, nil, err
	}
	err = tx.QueryRow(ctx, `UPDATE workspace_policies SET version=$2,source=$3,digest=$4,allow_private_access=$8,terminal_sharing=$9,updated_at=now(),updated_by=nullif($5,''),updated_with_recipe=nullif($6,''),message=$7 WHERE id=$1 RETURNING updated_at`,
		cur.id, next0.version, next0.source, next0.digest, in.actor, in.recipe, in.message, next0.allowPrivateAccess, next.TerminalSharing).Scan(&next0.updatedAt)
	if err != nil {
		return cur, nil, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO workspace_policy_versions(policy_id,version,kind,source,digest,author,recipe,message,gained,lost) VALUES($1,$2,$3,$4,$5,nullif($6,''),nullif($7,''),$8,$9,$10)`,
		cur.id, next0.version, in.kind, next0.source, next0.digest, in.actor, in.recipe, in.message, gained, lost); err != nil {
		return cur, nil, err
	}
	if cfg.VersionsKept > 0 {
		if _, err = tx.Exec(ctx, `DELETE FROM workspace_policy_versions WHERE policy_id=$1 AND version<=$2`, cur.id, int64(next0.version)-int64(cfg.VersionsKept)); err != nil {
			return cur, nil, err
		}
	}
	event := "policy." + map[string]string{"saved": "updated", "restored": "restored", "rewritten": "rewritten"}[in.kind]
	metadata := map[string]any{"version": next0.version, "gained": gained, "lost": lost, "recipe": in.recipe}
	if message := []rune(strings.Join(strings.Fields(in.message), " ")); len(message) > 0 {
		metadata["message"] = string(message[:min(len(message), 120)])
	}
	edits := policyEdits(external(cur.source, inv), external(next0.source, inv))
	about := hidePeople(edits, slices.Concat(inv.Members, inv.Left))
	line := audit.Event{ActorUserID: in.actor, ActorType: audit.ActorUser, EventType: event, ResourceType: "team", ResourceID: w.TeamID,
		IdempotencyKey: in.actor + ":policy:" + w.TeamID + ":" + fmt.Sprint(next0.version), Metadata: metadata, Targets: about, Changes: edits}
	if w.TeamID == "" {
		line.ResourceType, line.ResourceID, line.IdempotencyKey = "workspace_policy", w.Owner, "policy:"+w.Owner+":"+fmt.Sprint(next0.version)
		err = audit.NewWriter(nil).WriteTx(ctx, tx, line)
		return next0, changes, err
	}
	if err = advance(ctx, tx, w.TeamID); err != nil {
		return cur, nil, err
	}
	if err = storeTeamSettingsTx(ctx, tx, w.TeamID, next); err != nil {
		return cur, nil, err
	}
	if err = dropLostKeysTx(ctx, tx, w.TeamID, slices.ContainsFunc(changes, func(c policy.Change) bool { return c.Target == "env:team" })); err != nil {
		return cur, nil, err
	}
	err = audit.NewWriter(nil).WriteTx(ctx, tx, line)
	return next0, changes, err
}

// applyRowsTx makes next what the workspace is decided on, and stops what it no longer allows. The caller ends the sessions, by
// the triggers of the policy's row.
func applyRowsTx(ctx context.Context, tx *db.Tx, w Workspace, policyID int64, next policy.Compiled, inv policy.Inventory) error {
	tagsBefore, err := tagRowsTx(ctx, tx, policyID)
	if err != nil {
		return err
	}
	if err = storeRowsTx(ctx, tx, policyID, next.Store(), inv); err != nil {
		return err
	}
	if err = publishTagChangesTx(ctx, tx, policyID, tagsBefore); err != nil {
		return err
	}
	// A src ["*"] deny turns a service off on the machines this policy is home to: their switch column follows the new
	// rules (its change revokes sessions and refreshes peers), and their next runtime observation answer carries the
	// new on/off set, so they observe now.
	if _, err = tx.Exec(ctx, `WITH home AS (SELECT array_agg(id) AS ids FROM live_user_machines
 WHERE CASE WHEN $1::text = '' THEN user_id=$2 AND owner_team_id IS NULL ELSE owner_team_id=$1 END)
 SELECT paperboat.refresh_machine_switches(coalesce(ids, '{}')), paperboat.publish_machine_topic(coalesce(ids, '{}'), 'config') FROM home`, w.TeamID, w.Owner); err != nil {
		return err
	}
	// Temporary tunnels the policy no longer allows stop now, like terminal sessions do (the ended lease wakes the machine,
	// which stops serving them). Stopping one stays the owner's even with tunnels denied; starting one does not.
	var denied []string
	if err = tx.QueryRow(ctx, `SELECT coalesce(array_agg(l.tunnel_id ORDER BY l.tunnel_id),'{}') FROM tunnel_leases l JOIN tunnels t ON t.id=l.tunnel_id JOIN live_user_machines m ON m.id=l.owner_machine_id
 WHERE l.end_reason IS NULL
  AND CASE WHEN $1::text = '' THEN m.user_id=$2 AND m.owner_team_id IS NULL ELSE m.owner_team_id=$1 OR EXISTS(SELECT 1
   FROM team_resource_bindings b WHERE b.team_id=$1 AND b.resource_kind='machine' AND b.resource_id=m.id AND b.active) END
  AND l.owner_session_kind <> 'lazy_runtime' -- these are private access (machine_service_authorities), not tunnels somebody opened
  -- A tunnel on the team's own machine is the team's: it ends when no member may make such a one there, whoever made it.
  AND CASE WHEN m.owner_team_id IS NULL THEN NOT paperboat.machine_capability_allowed(t.account_id, m.id, 'tunnel_manage')
    OR t.access_mode='public' AND paperboat.tunnel_public_denied(t.account_id, t.owner_team_id, m.id)
   ELSE paperboat.team_paid_entitled(m.owner_team_id) AND NOT paperboat.team_host_acts(m.owner_team_id, m.id, t.access_mode='public') END`, w.TeamID, w.Owner).Scan(&denied); err != nil {
		return err
	}
	_, err = endpoints.EndLeasesTx(ctx, tx, denied, "stopped", time.Now().UTC())
	return err
}

// storeTeamSettingsTx keeps the file's approve_new_machines and recording_start on the team row, where every list of
// teams and the machines' recording policy read them. The team's machines learn of a change right away.
func storeTeamSettingsTx(ctx context.Context, tx *db.Tx, team string, next policy.Compiled) error {
	tag, err := tx.Exec(ctx, `UPDATE teams SET approve_new_machines=$2,recording_admins_only=$3
 WHERE team_id=$1 AND (approve_new_machines,recording_admins_only) IS DISTINCT FROM ($2,$3)`, team, next.ApproveNewMachines, next.RecordingAdminsOnly)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `SELECT paperboat.publish_team_recording_policy(ARRAY[$1::text])`, team)
	return err
}

// changeCounts counts access gained and lost; others has how many members a change stands for (policyInventoryForTx).
func changeCounts(changes []policy.Change, others map[string]int) (gained, lost int) {
	for _, c := range changes {
		n := max(1, others[c.Subject])
		if c.Change == "gained" {
			gained += n
		} else {
			lost += n
		}
	}
	return gained, lost
}

// recordingEntitlementTx refuses allow rules for session recordings in a team without the Team plan (a system
// rewrite after a downgrade keeps them; machines then record nothing, shared/recording Policy.Enabled).
func recordingEntitlementTx(ctx context.Context, tx *db.Tx, team string, next policy.Compiled) (policy.Errors, error) {
	var errs policy.Errors
	for _, r := range next.Store().Rows {
		if !r.Deny && slices.Contains(policy.RecordingActions, r.Action) {
			errs = append(errs, policy.Error{Path: fmt.Sprintf("/rules/%d", r.Rule), Code: "team_plan_required", Message: "session recordings (record, recording_view) are part of the Team plan"})
			break
		}
	}
	if len(errs) == 0 {
		return nil, nil
	}
	var paid bool
	if err := tx.QueryRow(ctx, `SELECT team_paid_entitled($1)`, team).Scan(&paid); err != nil || paid {
		return nil, err
	}
	return errs, nil
}

// dropLostKeysTx takes keys from who the policy lets use them no more. A member who may not read the team ENV (env: that may
// have changed) loses their key exactly as `pb env team revoke` takes it. Nothing else moves: the remaining members keep their
// ENV and their key. One it lets replay nowhere loses their copy of the recording key (history stays as it is).
func dropLostKeysTx(ctx context.Context, tx *db.Tx, team string, env bool) error {
	if env {
		if _, err := tx.Exec(ctx, `WITH lost AS (
	  UPDATE environment_vault_team_members e SET grant_epoch=0
	  WHERE e.team_id=$1 AND e.grant_epoch>0 AND team_env_permission(e.account_id,e.team_id)=''
	  RETURNING e.account_id
	) DELETE FROM environment_vault_team_grants g USING lost WHERE g.team_id=$1 AND g.account_id=lost.account_id`, team); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `DELETE FROM recording_key_grants WHERE team_id=$1 AND account_id NOT IN (SELECT paperboat.recording_viewers($1))`, team)
	return err
}

// tagRowsTx is a policy's stored tags as "machine|tag" entries (neither contains '|').
func tagRowsTx(ctx context.Context, tx *db.Tx, policyID int64) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `SELECT machine_id||'|'||tag FROM workspace_policy_tags WHERE policy_id=$1`, policyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var entry string
		if err := rows.Scan(&entry); err != nil {
			return nil, err
		}
		out[entry] = true
	}
	return out, rows.Err()
}

// publishTagChangesTx tells every account that lists a machine whose tags changed to refresh its
// inventory (machine items and the daemons' status carry tags).
func publishTagChangesTx(ctx context.Context, tx *db.Tx, policyID int64, before map[string]bool) error {
	after, err := tagRowsTx(ctx, tx, policyID)
	if err != nil {
		return err
	}
	changed := map[string]bool{}
	for entry := range before {
		if !after[entry] {
			changed[strings.SplitN(entry, "|", 2)[0]] = true
		}
	}
	for entry := range after {
		if !before[entry] {
			changed[strings.SplitN(entry, "|", 2)[0]] = true
		}
	}
	if len(changed) == 0 {
		return nil
	}
	machines := make([]string, 0, len(changed))
	for m := range changed {
		machines = append(machines, m)
	}
	if err := machineevents.PublishAudience(ctx, tx, machines, machineevents.TopicInventory); err != nil {
		return err
	}
	// An app is in no machine audience; only its own account lists it.
	_, err = tx.Exec(ctx, `SELECT paperboat.publish_account_topic(ARRAY(SELECT DISTINCT user_id FROM phones WHERE id=ANY($1::text[])),$2)`, machines, machineevents.TopicInventory)
	return err
}
