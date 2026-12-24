package updates

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

// run is one row of installation_updates with its steps.
type run struct {
	id, version, state, by     string
	shortStop, stopAfterServer bool
	onlyRegion                 string
	hold                       time.Duration
	trafficSteps               int // of the server, each as long as the hold
	started                    time.Time
	finished                   *time.Time
	steps                      []step
}

// step is one machine's part in a run.
type step struct {
	position                       int
	part, region, regionName, name string
	machine, node                  string
	task, state                    string
	broke, late                    bool
	attempt                        int
	from, version, message         string
	changed                        time.Time
	healthy                        *time.Time
	off                            bool // when planned: it did not answer lately
}

// open reports a step that is not at its end.
func (p step) open() bool {
	return p.state == "waiting" || p.state == "running" || p.state == "watching" || p.state == "restoring"
}

const stepColumns = `position,part,region,region_name,name,machine_id,node_id,task,state,broke,late,attempt,from_version,version,message,changed_at,healthy_since`

// run reads a run, the last one when id is empty. The caller's transaction holds it when from is one.
func (s *Service) run(ctx context.Context, from querier, id string) (run, error) {
	r := run{}
	var hold int
	err := from.QueryRow(ctx, `SELECT run_id,version,state,started_by,short_stop,stop_after_server,only_region,hold_seconds,traffic_steps,started_at,finished_at
 FROM paperboat.installation_updates WHERE $1='' OR run_id=$1 ORDER BY started_at DESC,run_id LIMIT 1`, id).
		Scan(&r.id, &r.version, &r.state, &r.by, &r.shortStop, &r.stopAfterServer, &r.onlyRegion, &hold, &r.trafficSteps, &r.started, &r.finished)
	if err != nil {
		return r, err
	}
	r.hold = time.Duration(hold) * time.Second
	rows, err := from.Query(ctx, `SELECT `+stepColumns+` FROM paperboat.installation_update_steps WHERE run_id=$1 ORDER BY position`, r.id)
	if err != nil {
		return r, err
	}
	r.steps, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (p step, err error) {
		err = row.Scan(&p.position, &p.part, &p.region, &p.regionName, &p.name, &p.machine, &p.node, &p.task, &p.state, &p.broke, &p.late, &p.attempt, &p.from, &p.version, &p.message, &p.changed, &p.healthy)
		return p, err
	})
	return r, err
}

func (r run) has(states ...string) bool {
	return slices.ContainsFunc(r.steps, func(p step) bool { return slices.Contains(states, p.state) })
}

func (r run) canRetry() bool { return r.state != "running" && r.has("failed") }

// canContinue: something waits, and nothing failed that the rest needs.
func (r run) canContinue() bool {
	return r.state != "running" && r.has("waiting") && !slices.ContainsFunc(r.steps, func(p step) bool { return p.state == "failed" && p.part != "region" })
}

// view shows a region as one step, whatever its number of machines.
func (r run) view() installation.UpdateRun {
	out := installation.UpdateRun{RunID: r.id, Version: r.version, State: r.state, StartedAt: r.started, FinishedAt: r.finished, Steps: []installation.UpdateStep{},
		CanRetry: r.canRetry(), CanContinue: r.canContinue()}
	for i := 0; i < len(r.steps); {
		j := i + 1
		for r.steps[i].part == "region" && j < len(r.steps) && r.steps[j].part == "region" && r.steps[j].region == r.steps[i].region {
			j++
		}
		out.Steps = append(out.Steps, shown(r.steps[i:j]))
		i = j
	}
	return out
}

func shown(group []step) installation.UpdateStep {
	first := group[0]
	out := installation.UpdateStep{Part: first.part, Region: first.region, Name: first.name}
	if first.part == "region" {
		out.Name = first.regionName
	}
	count := map[string]int{}
	var says []string
	for _, p := range group {
		state := p.state
		switch state {
		case "watching", "restoring":
			state = "running"
		case "restored":
			state = "updated" // the one that broke says that the region went back
		}
		count[state]++
		if p.version != "" && (out.Version == "" || releaseindex.Newer(out.Version, p.version)) {
			out.Version = p.version
		}
		if p.message != "" && (p.state != "updated") {
			if first.part == "region" {
				says = append(says, p.name+": "+p.message)
			} else {
				says = append(says, p.message)
			}
		}
	}
	out.Message = installation.Line(strings.Join(says, " "), 400)
	switch {
	case count["running"] > 0 || count["waiting"] > 0 && count["updated"] > 0 && count["failed"] == 0:
		out.State = "running"
	case count["failed"] > 0:
		out.State = "failed"
	case count["waiting"] > 0:
		out.State = "waiting"
	case count["updated"] == 0:
		out.State = "skipped"
	default:
		out.State = "updated"
	}
	return out
}

// globalNodesSQL is every pbh that runs a node of this server's own, once. pbh asks for updates as its tunnel node when it has one
// (helper containers.OpenUpdateNode). A node whose machine also runs the server is updated with it.
const globalNodesSQL = `SELECT DISTINCT ON (i.installation_public_key) i.node_id,i.name,n.region,coalesce(r.display_name,n.region),coalesce(c.version,''),coalesce(n.last_heartbeat_at,'epoch')
 FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 LEFT JOIN paperboat.operator_regions r ON r.id=n.region LEFT JOIN paperboat.node_capacity c ON c.node_id=i.node_id
 WHERE i.scope_kind='global' AND i.state='active' AND i.claim_complete
  AND NOT EXISTS(SELECT 1 FROM paperboat.installation_machines m WHERE m.node_public_key=i.installation_public_key AND 'server'=ANY(m.parts))
 ORDER BY i.installation_public_key,i.capability DESC`

// plan is what an update does, in order.
func (s *Service) plan(ctx context.Context, from querier, leader leading, settings Settings) ([]step, error) {
	rows, err := from.Query(ctx, `SELECT m.machine_id,m.name,m.parts,coalesce(r.version,m.version),coalesce(r.checked_at,'epoch'),coalesce(m.report->'backup','null')<>'null'
 FROM paperboat.installation_machines m LEFT JOIN paperboat.installation_update_reports r USING (machine_id) ORDER BY m.joined_at,m.machine_id`)
	if err != nil {
		return nil, err
	}
	type machine struct {
		step
		parts   []string
		backups bool
	}
	machines, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (m machine, err error) {
		var at time.Time
		err = row.Scan(&m.machine, &m.name, &m.parts, &m.version, &at, &m.backups)
		m.off = s.Now().Sub(at) > silentAfter
		return m, err
	})
	if err != nil {
		return nil, err
	}
	if rows, err = from.Query(ctx, globalNodesSQL); err != nil {
		return nil, err
	}
	nodes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (step, error) {
		p := step{part: "region", task: installation.TaskUpdate}
		var at time.Time
		err := row.Scan(&p.node, &p.name, &p.region, &p.regionName, &p.version, &at)
		p.off = s.Now().Sub(at) > silentAfter
		return p, err
	})
	if err != nil {
		return nil, err
	}
	place := func(region string) int {
		if i := slices.Index(settings.RegionOrder, region); i >= 0 {
			return i
		}
		return len(settings.RegionOrder)
	}
	slices.SortFunc(nodes, func(a, b step) int {
		if d := place(a.region) - place(b.region); d != 0 {
			return d
		}
		if d := strings.Compare(a.region, b.region); d != 0 {
			return d
		}
		return strings.Compare(a.name+a.node, b.name+b.node)
	})
	var steps []step
	planned := map[string]bool{}
	add := func(part string, title string) {
		for _, m := range machines {
			runs := part == "machine" || slices.Contains(m.parts, part)
			if !runs || part == "machine" && (planned[m.machine] || slices.Equal(m.parts, []string{string(installation.Node)})) || part != "server" && m.machine == leader.id {
				continue
			}
			planned[m.machine] = true
			p := m.step
			p.part, p.task = part, installation.TaskUpdate
			if title != "" {
				p.name = title
			}
			steps = append(steps, p)
		}
	}
	for _, m := range machines {
		if slices.Contains(m.parts, string(installation.Database)) && m.backups {
			p := m.step
			p.part, p.name, p.task = "prepare", "Backup", installation.TaskBackup
			steps = append(steps, p)
		}
	}
	add("server", "Server")
	steps = append(steps, nodes...)
	add("console", "Console")
	add("admin", "Admin panel")
	add("machine", "") // the database, the watcher
	return steps, nil
}
