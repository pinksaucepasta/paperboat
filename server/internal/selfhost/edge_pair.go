package selfhost

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
	"github.com/pinksaucepasta/paperboat/server/internal/machinelatency"
)

// InvalidPairError is ErrInvalid with the sentence a user is shown (regions are named, never nodes).
type InvalidPairError struct{ Message string }

func (e *InvalidPairError) Error() string { return ErrInvalid.Error() + ": " + e.Message }
func (e *InvalidPairError) Unwrap() error { return ErrInvalid }

// ErrEdgePairUnassigned means no edge can serve the workspace yet, so it has no pair to show.
var ErrEdgePairUnassigned = errors.New("the workspace has no edge pair yet")

// PairRegion is one region of a workspace's pair. Users see regions only: which machines of a region serve them is
// the server's business (prior art: tailscale tailcfg.DERPRegion, a region is a set of nodes the client does not
// choose between). Name is Paperboat's display name for a managed region and the region id for the owner's own.
type PairRegion struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Status        string     `json:"status"` // ready | draining | unavailable, folded over the region's nodes
	BestRTTMillis *int       `json:"best_rtt_ms,omitempty"`
	MeasuredAt    *time.Time `json:"measured_at,omitempty"`
}

// EdgePair is the primary and backup region of a workspace. Fallback is absent while only one region can serve it.
type EdgePair struct {
	Kind string `json:"kind"` // managed | self_hosted
	// Automatic: the server keeps the closest regions; false when a person chose them.
	Automatic bool        `json:"automatic"`
	Primary   PairRegion  `json:"primary"`
	Fallback  *PairRegion `json:"fallback,omitempty"`
}

// pairScope is the workspace and the account that stands for it when asking which edges it may use.
func (s *Service) pairScope(ctx context.Context, actor string, scope Scope, write bool) (edgeset.Scope, error) {
	scope, err := s.authorizeScope(ctx, actor, scope, write, false)
	if err != nil {
		return edgeset.Scope{}, err
	}
	if scope.Kind != "account" && scope.Kind != "team" {
		return edgeset.Scope{}, ErrInvalid
	}
	out := edgeset.Scope{Kind: scope.Kind, ID: scope.ID, Account: actor}
	if scope.Kind == "team" {
		if err = s.database.SQL().QueryRowContext(ctx, `SELECT owner_account FROM paperboat.teams WHERE team_id=$1`, scope.ID).Scan(&out.Account); err != nil {
			return edgeset.Scope{}, err
		}
	}
	return out, nil
}

// EdgePair reads the workspace's stored pair of regions (assigning one first when a machine has not yet).
func (s *Service) EdgePair(ctx context.Context, actor string, scope Scope) (EdgePair, error) {
	ws, err := s.pairScope(ctx, actor, scope, false)
	if err != nil {
		return EdgePair{}, err
	}
	var pair storedPair
	err = s.database.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		if err = edgeset.EnsureTx(ctx, tx, ws, s.now().UTC()); err == nil {
			pair, err = readStoredPair(ctx, tx, ws)
		}
		return err
	})
	if err != nil {
		return EdgePair{}, err
	}
	return s.readPair(ctx, actor, ws, pair)
}

type storedPair struct {
	mode    string
	regions []string
	chosen  bool
}

// readStoredPair is ErrEdgePairUnassigned while the workspace has none.
func readStoredPair(ctx context.Context, tx *db.Tx, ws edgeset.Scope) (pair storedPair, err error) {
	err = tx.QueryRow(ctx, `SELECT mode,regions,chosen FROM workspace_edge_sets WHERE scope_kind=$1 AND scope_id=$2`, ws.Kind, ws.ID).Scan(&pair.mode, &pair.regions, &pair.chosen)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && len(pair.regions) == 0 {
		err = ErrEdgePairUnassigned
	}
	return pair, err
}

// TunnelRegion is one of the two own regions a person picked for the workspace, which a new TCP or UDP tunnel can name.
type TunnelRegion struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"` // an edge of it serves now
	// Primary is the one a tunnel gets when its creator names none.
	Primary bool `json:"primary"`
	// Hostname is the host of its tunnels' addresses, <hostname>:<port>.
	Hostname string `json:"hostname"`
}

// TunnelRegions is where a workspace's TCP and UDP tunnels can come in.
type TunnelRegions struct {
	Regions []TunnelRegion `json:"regions"`
	// DefaultHostname is the host a new one gets when its creator names no region, on Paperboat's edges too; empty when there is none.
	DefaultHostname string `json:"default_hostname"`
}

// OwnTunnelRegions lists them, the primary one first; none while Paperboat chooses the region of a tunnel. base is the tunnel
// base domain.
func (s *Service) OwnTunnelRegions(ctx context.Context, actor string, scope Scope, base string) (TunnelRegions, error) {
	ws, err := s.pairScope(ctx, actor, scope, false)
	if err != nil {
		return TunnelRegions{}, err
	}
	var out TunnelRegions
	if err = s.database.Pool().QueryRow(ctx, `SELECT coalesce(paperboat.tunnel_region_host_v1($1,$2,d.id,d.own,$3),'') FROM paperboat.default_tunnel_region_v1($1,$2) d`, ws.Kind, ws.ID, base).Scan(&out.DefaultHostname); err != nil {
		return TunnelRegions{}, err
	}
	rows, err := s.database.Pool().Query(ctx, `SELECT id,name,online,rank=1,paperboat.tunnel_region_host_v1($1,$2,id,true,$3) FROM paperboat.pickable_tunnel_regions_v1($1,$2) ORDER BY rank`, ws.Kind, ws.ID, base)
	if err != nil {
		return TunnelRegions{}, err
	}
	out.Regions, err = pgx.AppendRows([]TunnelRegion{}, rows, pgx.RowToStructByPos[TunnelRegion])
	return out, err
}

func workspaceTeam(ws edgeset.Scope) any {
	if ws.Kind == "team" {
		return ws.ID
	}
	return nil
}

// readPair describes the first two regions of a stored pair, with the best RTT any of the account's machines
// measured to a node of each.
func (s *Service) readPair(ctx context.Context, actor string, ws edgeset.Scope, stored storedPair) (EdgePair, error) {
	regions := stored.regions
	if len(regions) > edgeset.Size {
		regions = regions[:edgeset.Size]
	}
	pair := EdgePair{Kind: "managed", Automatic: !stored.chosen}
	if stored.mode == "self-hosted-only" {
		pair.Kind = "self_hosted"
	}
	read := make([]PairRegion, 0, len(regions))
	for _, id := range regions {
		r, err := s.readRegion(ctx, actor, ws, pair.Kind, id)
		if err != nil {
			return EdgePair{}, err
		}
		read = append(read, r)
	}
	if len(read) == 0 {
		return EdgePair{}, ErrEdgePairUnassigned
	}
	pair.Primary = read[0]
	if len(read) > 1 {
		pair.Fallback = &read[1]
	}
	return pair, nil
}

// inRegionSQL is whether node n is in region $1 of the kind $7, a workspace's own being the one the workspace $5,$6 has it in.
const inRegionSQL = `CASE WHEN $7::text='self_hosted' THEN paperboat.node_region_v1(n.id,$5,$6) ELSE n.region END=$1`

// readRegion folds the status of the workspace's nodes in one region (the nodes the workspace may use under its
// current mode: ready if any is, else draining if any is, else unavailable) and takes the best RTT measured to any
// of them. Only the region id and the display name leave this function: never a node id, host or heartbeat.
func (s *Service) readRegion(ctx context.Context, actor string, ws edgeset.Scope, kind, id string) (PairRegion, error) {
	now := s.now().UTC()
	out := PairRegion{ID: id, Name: id, Status: "unavailable"}
	if kind == "managed" {
		if err := s.database.SQL().QueryRowContext(ctx, `SELECT coalesce((SELECT display_name FROM paperboat.operator_regions WHERE id=$1),$1)`, id).Scan(&out.Name); err != nil {
			return PairRegion{}, err
		}
	}
	rows, err := s.database.SQL().QueryContext(ctx, `SELECT n.id,`+edgeset.NodeStatusSQL("$2")+` FROM paperboat.control_tunnel_nodes n
WHERE `+inRegionSQL+` AND n.roles @> ARRAY['edge']::text[] AND n.state<>'retired' AND paperboat.node_workspace_edge_candidate(n.id,$3,$4)
ORDER BY n.id LIMIT 100`, id, now, ws.Account, workspaceTeam(ws), ws.Kind, ws.ID, kind)
	if err != nil {
		return PairRegion{}, err
	}
	defer rows.Close()
	var nodeIDs []string
	rank := map[string]int{"ready": 0, "draining": 1, "unavailable": 2}
	for rows.Next() {
		var node, status string
		if err = rows.Scan(&node, &status); err != nil {
			return PairRegion{}, err
		}
		nodeIDs = append(nodeIDs, node)
		if rank[status] < rank[out.Status] {
			out.Status = status
		}
	}
	if err = rows.Err(); err != nil {
		return PairRegion{}, err
	}
	best, err := machinelatency.BestForAccount(ctx, s.database.SQL(), actor, nodeIDs, now)
	if err != nil {
		return PairRegion{}, err
	}
	for _, b := range best {
		if out.BestRTTMillis == nil || b.RTTMillis < *out.BestRTTMillis {
			rtt, at := b.RTTMillis, b.MeasuredAt
			out.BestRTTMillis, out.MeasuredAt = &rtt, &at
		}
	}
	return out, nil
}

// SetEdgePair makes primary and the backup fallback (region ids; fallback may be empty) the workspace's pair; without either the server
// keeps the closest regions of the kind. It goes through the machinery that already
// assigns edges: the tunnel pool policy (both Paperboat's regions or both the workspace's own), the stored pair
// that placement consults, and the tunnels topic that makes its machines look again. Switching between
// Paperboat's regions and its own servers is refused while tunnels run (LivePublicationsError), as the
// pool is. Errors name regions, never nodes.
func (s *Service) SetEdgePair(ctx context.Context, actor string, scope Scope, kind, primary, fallback string) (EdgePairChange, error) {
	return s.changeEdgePair(ctx, actor, scope, kind, primary, fallback, false)
}

// PreviewEdgePair is what SetEdgePair would do to the workspace's tunnels, the running ones too: the same change, rolled back. New
// addresses are left out, because the port numbers are only chosen when the change is made.
func (s *Service) PreviewEdgePair(ctx context.Context, actor string, scope Scope, kind, primary, fallback string) (TunnelChanges, error) {
	change, err := s.changeEdgePair(ctx, actor, scope, kind, primary, fallback, true)
	for i := range change.NewAddresses {
		change.NewAddresses[i].NewAddress = ""
	}
	return change.TunnelChanges, err
}

var errPreview = errors.New("only a preview")

func (s *Service) changeEdgePair(ctx context.Context, actor string, scope Scope, kind, primary, fallback string, preview bool) (EdgePairChange, error) {
	if kind != "managed" && kind != "self_hosted" {
		return EdgePairChange{}, &InvalidPairError{"kind must be managed or self_hosted."}
	}
	regions := []string{}
	for _, region := range []string{primary, fallback} {
		if region != "" {
			regions = append(regions, region)
		}
	}
	if primary == "" && fallback != "" {
		return EdgePairChange{}, &InvalidPairError{"fallback_region needs a primary_region."}
	}
	for _, region := range regions {
		if !validRegion(region) {
			return EdgePairChange{}, &InvalidPairError{"primary_region and fallback_region must be region names."}
		}
	}
	if primary != "" && primary == fallback {
		return EdgePairChange{}, &InvalidPairError{"Choose two different regions."}
	}
	ws, err := s.pairScope(ctx, actor, scope, true)
	if err != nil {
		return EdgePairChange{}, err
	}
	// Read before the transaction, as ReconcileScope asks; the times are those of the kind in use now.
	rtt, err := edgeset.ReadLatency(ctx, s.database.Pool(), ws, s.now().UTC())
	if err != nil {
		return EdgePairChange{}, err
	}
	var pair storedPair
	var changes TunnelChanges
	err = s.database.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		before, err := publicAddresses(ctx, tx, ws)
		if err != nil {
			return err
		}
		var mode string
		if err = tx.QueryRow(ctx, `SELECT paperboat.workspace_edge_mode($1,$2)`, ws.Account, workspaceTeam(ws)).Scan(&mode); err != nil {
			return err
		}
		if err = s.storePair(ctx, tx, actor, ws, kind, regions, rtt, preview); err != nil {
			return err
		}
		if changes, err = tunnelChanges(ctx, tx, ws, before, mode == "managed-only"); err != nil {
			return err
		}
		if preview {
			return errPreview
		}
		pair, err = readStoredPair(ctx, tx, ws)
		return err
	})
	if preview && errors.Is(err, errPreview) {
		return EdgePairChange{TunnelChanges: changes}, nil
	}
	if err != nil {
		return EdgePairChange{}, portTaken(err)
	}
	// The pair is stored; a failed wake-up only leaves machines to see it when their attachment next refreshes.
	edgeset.DrainWakesLogged(ctx, s.database)
	read, err := s.readPair(ctx, actor, ws, pair)
	return EdgePairChange{EdgePair: read, TunnelChanges: changes}, err
}

// storePair writes the policy, the pair and (for the workspace's own servers) the pool, in this order: the pair
// is stored before anything resolves edges (repointing the domains, judging the regions), because those go
// through node_workspace_edge_eligible, which follows the stored pair.
func (s *Service) storePair(ctx context.Context, tx *db.Tx, actor string, ws edgeset.Scope, kind string, regions []string, rtt map[string]int, preview bool) error {
	now := s.now().UTC()
	// The same lock the pool policy takes, so a pool change and a pair change never interleave.
	if err := edgeset.LockWorkspace(ctx, tx, ws); err != nil {
		return err
	}
	team := workspaceTeam(ws)
	if err := requireTeamManager(ctx, tx, actor, Scope{Kind: ws.Kind, ID: ws.ID}); err != nil {
		return err
	}
	mode := "managed-only"
	if kind == "self_hosted" {
		mode = "self-hosted-only"
	}
	var current string
	if err := tx.QueryRow(ctx, `SELECT paperboat.workspace_edge_mode($1,$2)`, ws.Account, team).Scan(&current); err != nil {
		return err
	}
	if current != mode && !preview {
		if err := refuseLiveEdgeChange(ctx, tx, ws.Account, team); err != nil {
			return err
		}
	}
	was, err := readStoredPair(ctx, tx, ws)
	if err != nil && !errors.Is(err, ErrEdgePairUnassigned) {
		return err
	}
	// The pool is the pair: the policy decides which servers may serve the workspace (every own server of the pair's
	// regions, filled in below), the stored pair which regions do.
	if _, err := tx.Exec(ctx, `INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES($1,$2,'tunnel',$3,'{}')
ON CONFLICT(scope_kind,scope_id,capability) DO UPDATE SET mode=excluded.mode,installation_ids=excluded.installation_ids`, ws.Kind, ws.ID, mode); err != nil {
		return err
	}
	if len(regions) > 0 {
		if err := edgeset.Store(ctx, tx, ws, mode, regions, now); err != nil {
			return err
		}
	}
	if err := edgeset.MarkChosen(ctx, tx, ws, len(regions) > 0); err != nil {
		return err
	}
	if err := syncTunnelPool(ctx, tx, ws); err != nil {
		return err
	}
	if len(regions) == 0 {
		if current != mode {
			rtt = nil
		}
		if err := assignPair(ctx, tx, ws, mode, rtt, now); err != nil {
			return err
		}
	}
	if current != mode {
		if err := requireAddressableEdges(ctx, tx, ws.Account, team); err != nil {
			return err
		}
	}
	is, err := readStoredPair(ctx, tx, ws)
	if err != nil {
		return err
	}
	choice := map[bool]string{false: "automatic", true: "by hand"}
	if err := recordRouting(ctx, tx, actor, "server.edges_changed", Scope{Kind: ws.Kind, ID: ws.ID},
		audit.Change{Field: "kind", Before: edgeKind(was.mode), After: kind},
		audit.Change{Field: "choice", Before: choice[was.chosen], After: choice[is.chosen]},
		audit.Change{Field: "regions", Before: strings.Join(was.regions, ", "), After: strings.Join(is.regions, ", ")}); err != nil {
		return err
	}
	// Eligibility is judged under the new mode, and a region nobody has heard from lately would be replaced by the
	// next reconcile, silently undoing the choice.
	for _, region := range regions {
		if err := s.requireRegionReady(ctx, tx, ws, kind, region, now); err != nil {
			return err
		}
	}
	return nil
}

// assignPair lets the server choose the workspace's regions of mode now.
func assignPair(ctx context.Context, tx *db.Tx, ws edgeset.Scope, mode string, rtt map[string]int, now time.Time) error {
	if _, err := edgeset.ReconcileScope(ctx, tx, ws, rtt, now); err != nil {
		return err
	}
	pair, err := readStoredPair(ctx, tx, ws)
	if errors.Is(err, ErrEdgePairUnassigned) || err == nil && pair.mode != mode {
		return &InvalidPairError{"No region is ready for this workspace right now. Try again in a minute."}
	}
	return err
}

// requireRegionReady refuses a region the workspace cannot be served from right now. A value that is no region of
// the workspace's kind (for Paperboat's, an enabled operator region; for its own, the region of one of its own tunnel
// servers, as the pool counts them) gets an answer that does not echo it, so a node id typed here is never repeated;
// a known region needs a node the workspace may use (node_workspace_edge_candidate: the pair being decided cannot be a
// condition of itself) with a heartbeat inside edgeset.ReplaceAfter, else it is named (display name, or region id for own).
func (s *Service) requireRegionReady(ctx context.Context, tx *db.Tx, ws edgeset.Scope, kind, region string, now time.Time) error {
	var name string
	var known, ready bool
	if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT display_name FROM paperboat.operator_regions WHERE id=$1),$1),
 CASE WHEN $7::text='self_hosted' THEN EXISTS(SELECT 1 FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
  WHERE i.capability='tunnel' AND i.state='active' AND i.claim_complete AND i.scope_kind<>'global' AND `+inRegionSQL+`
   AND paperboat.selfhost_node_usable_v1(i.id,$5,$6))
  ELSE EXISTS(SELECT 1 FROM paperboat.operator_regions WHERE id=$1 AND enabled) END,
 EXISTS(SELECT 1 FROM paperboat.control_tunnel_nodes n WHERE `+inRegionSQL+` AND n.roles @> ARRAY['edge']::text[]
  AND paperboat.node_workspace_edge_candidate(n.id,$2,$3) AND n.last_heartbeat_at>$4::timestamptz-make_interval(secs=>$8::float8)
  AND n.ready AND n.state='ready' AND (n.drain_deadline IS NULL OR n.drain_deadline>$4::timestamptz) AND n.registry_expires_at>$4::timestamptz)`,
		region, ws.Account, workspaceTeam(ws), now, ws.Kind, ws.ID, kind, edgeset.ReplaceAfter.Seconds()).Scan(&name, &known, &ready); err != nil {
		return err
	}
	if !known {
		return &InvalidPairError{"That is not a region this workspace can use; choose one from the list."}
	}
	if kind == "self_hosted" {
		name = region
	}
	if !ready {
		return &InvalidPairError{name + " is not available to this workspace right now; choose a region that is ready."}
	}
	return nil
}
