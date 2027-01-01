package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

const (
	nodeUpdateLimit   = 45 * time.Minute // pbh's own steps are bounded below this
	nodePickupLimit   = 5 * time.Minute  // pbh asks once a minute
	machineTaskLimit  = 8 * time.Hour    // a backup of a large database, or an update beside its holds; pbh itself reports a task that died
	healthyGrace      = 5 * time.Minute  // on top of the hold: how long a node may take to be healthy without a break
	reachable         = `n.ready AND n.state='ready' AND n.last_heartbeat_at>now()-interval '15 seconds'`
	finishedRequestIn = `('succeeded','rolled_back','failed')`
)

// How long the leading server sleeps before it looks again. Whoever starts or changes an update wakes it (wake).
const (
	whileRunning  = 5 * time.Second
	whileMissing  = time.Minute // a machine was off during the last update, or the hour of the automatic one is here
	otherwise     = time.Hour
	workerSession = 24 * time.Second // the workers' progress is judged by this
)

// Channel is the NOTIFY channel that wakes the worker of whichever server leads.
const Channel = "paperboat_updates"

// Wake makes this server's worker look now. Calling it on a server that does not lead changes nothing.
func (s *Service) Wake() {
	select {
	case s.woken() <- struct{}{}:
	default:
	}
}

func (s *Service) woken() chan struct{} {
	s.once.Do(func() { s.signal = make(chan struct{}, 1) })
	return s.signal
}

// wake wakes the leading server when the transaction commits.
func wake(ctx context.Context, tx *db.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_notify($1,'')`, Channel)
	return err
}

// Worker is the worker of a server that has just begun to lead. Its first turn looks; each later one waits until something is due
// or somebody wakes it, at most workerSession, and asks the database nothing meanwhile.
func (s *Service) Worker() func(context.Context) error {
	var due time.Time
	return func(ctx context.Context) error {
		timer := time.NewTimer(min(time.Until(due), workerSession))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.woken():
		case <-timer.C:
			if time.Now().Before(due) {
				return nil
			}
		}
		due = time.Time{} // a tick that fails is tried again
		next, err := s.Tick(ctx)
		if err == nil {
			due = time.Now().Add(next)
		}
		return err
	}
}

// Tick takes the running update one step further and says when to look again. What it did is in the database, so another server
// goes on where this one stopped.
func (s *Service) Tick(ctx context.Context) (next time.Duration, err error) {
	var running, missing bool
	if running, missing, err = s.open(ctx); err != nil {
		return 0, err
	}
	if running || missing {
		answers, err := s.ask(ctx)
		if err != nil {
			return 0, err
		}
		err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('installation_updates',0))`); err != nil {
				return err
			}
			if err := s.returned(ctx, tx); err != nil {
				return err
			}
			return s.advance(ctx, tx, "", answers)
		})
		if err != nil {
			return 0, err
		}
	}
	hour, err := s.scheduled(ctx)
	if err != nil {
		return 0, err
	}
	if running || missing || hour <= whileMissing { // what was done above may have started or ended an update
		if running, missing, err = s.open(ctx); err != nil {
			return 0, err
		}
	}
	switch {
	case running:
		return whileRunning, nil
	case missing:
		return min(whileMissing, hour), nil
	}
	return hour, nil
}

// open says whether an update runs, and whether the newest one left a machine out.
func (s *Service) open(ctx context.Context) (running, missing bool, err error) {
	err = s.Store.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.installation_updates WHERE state='running'),EXISTS(
 SELECT 1 FROM paperboat.installation_update_steps WHERE state='skipped' AND run_id=(SELECT run_id FROM paperboat.installation_updates ORDER BY started_at DESC,run_id LIMIT 1))`).Scan(&running, &missing)
	return running, missing, err
}

// ask tries the public address of every tunnel node in a region that is being watched, before the transaction that uses it.
func (s *Service) ask(ctx context.Context) (map[string]error, error) {
	rows, err := s.Store.Pool().Query(ctx, `SELECT i.id,i.node_id FROM paperboat.installation_updates u JOIN paperboat.installation_update_steps w ON w.run_id=u.run_id AND w.state='watching'
 JOIN paperboat.installation_update_steps p ON p.run_id=u.run_id AND p.region=w.region AND p.state IN ('watching','updated')
 JOIN paperboat.selfhost_installations o ON o.node_id=p.node_id JOIN paperboat.selfhost_installations i ON i.installation_public_key=o.installation_public_key AND i.state='active'
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id WHERE u.state='running' AND i.capability='tunnel' AND `+reachable)
	if err != nil {
		return nil, err
	}
	nodes := map[string]string{}
	var id, node string
	if _, err = pgx.ForEachRow(rows, []any{&id, &node}, func() error { nodes[id] = node; return nil }); err != nil {
		return nil, err
	}
	out := map[string]error{}
	for id, node := range nodes {
		if s.Answers != nil {
			out[node] = s.Answers(ctx, id)
		}
	}
	return out, ctx.Err()
}

// returned gives a machine that was off during the last update its turn, when it is back.
func (s *Service) returned(ctx context.Context, tx *db.Tx) error {
	r, err := s.run(ctx, tx, "")
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || r.state == "running" || r.version != s.Version {
		return err
	}
	for _, p := range r.steps {
		// The version that failed in its region is not for it either, until somebody tries the region again.
		if p.state != "skipped" || slices.ContainsFunc(r.steps, func(q step) bool { return q.state == "failed" && q.part == p.part && q.region == p.region }) {
			continue
		}
		on, _, err := s.seen(ctx, tx, p)
		if err != nil {
			return err
		}
		if !on {
			continue
		}
		p.late, p.message = true, ""
		if err = s.set(ctx, tx, r, p, "waiting"); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE paperboat.installation_updates SET state='running',finished_at=NULL WHERE run_id=$1`, r.id)
		return err // one at a time
	}
	return nil
}

// advance does what can be done now for run id, or the running one. It returns with nothing to do, or with a machine at work.
func (s *Service) advance(ctx context.Context, tx *db.Tx, id string, answers map[string]error) error {
	if id == "" {
		err := tx.QueryRow(ctx, `SELECT run_id FROM paperboat.installation_updates WHERE state='running' FOR UPDATE`).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	for {
		r, err := s.run(ctx, tx, id)
		if err != nil {
			return err
		}
		if r.state != "running" {
			return nil
		}
		p, ok := r.next()
		if !ok {
			return s.finish(ctx, tx, r)
		}
		moved, err := s.drive(ctx, tx, r, p, answers)
		if err != nil || !moved {
			return err
		}
	}
}

// next is the step to work on: first a region that goes back, then a machine that came back late, then the first open step whose
// part did not fail.
func (r run) next() (step, bool) {
	for _, want := range []func(step) bool{
		func(p step) bool { return p.state == "restoring" },
		func(p step) bool { return p.late && p.open() },
		func(p step) bool {
			return p.open() && !(r.stopAfterServer && r.onlyRegion == "" && p.part != "prepare" && p.part != "server") && (r.onlyRegion == "" || p.region == r.onlyRegion) && !r.failed(p.region, p.part)
		},
	} {
		for _, p := range r.steps {
			if want(p) {
				return p, true
			}
		}
	}
	return step{}, false
}

func (r run) failed(region, part string) bool {
	for _, p := range r.steps {
		if p.state == "failed" && p.region == region && p.part == part && !p.late {
			return true
		}
	}
	return false
}

func (s *Service) finish(ctx context.Context, tx *db.Tx, r run) error {
	state := "done"
	switch {
	case r.has("failed"):
		state = "failed"
	case r.has("waiting"):
		state = "stopped"
	}
	return s.end(ctx, tx, r, state)
}

func (s *Service) end(ctx context.Context, tx *db.Tx, r run, state string) error {
	_, err := tx.Exec(ctx, `UPDATE paperboat.installation_updates SET state=$2,finished_at=$3 WHERE run_id=$1`, r.id, state, s.Now().UTC())
	return err
}

// set stores p in state.
func (s *Service) set(ctx context.Context, tx *db.Tx, r run, p step, state string) error {
	if state != p.state {
		p.changed = s.Now().UTC()
	}
	_, err := tx.Exec(ctx, `UPDATE paperboat.installation_update_steps SET state=$3,broke=$4,late=$5,attempt=$6,from_version=$7,version=$8,message=$9,changed_at=$10,healthy_since=$11
 WHERE run_id=$1 AND position=$2`, r.id, p.position, state, p.broke, p.late, p.attempt, p.from, p.version, installation.Line(p.message, 400), p.changed, p.healthy)
	return err
}

// taskID names one try of one step: a report about an earlier try finds nothing.
func (r run) taskID(p step) string { return fmt.Sprintf("%s.%d.%d", r.id, p.position, p.attempt) }

// seen reports whether the step's machine answers now, and the version it runs. A machine that was removed never answers again.
func (s *Service) seen(ctx context.Context, tx *db.Tx, p step) (on bool, version string, err error) {
	var at time.Time
	if p.node != "" {
		err = tx.QueryRow(ctx, `SELECT coalesce(n.last_heartbeat_at,'epoch'),coalesce(c.version,'') FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 LEFT JOIN paperboat.node_capacity c ON c.node_id=n.id WHERE i.node_id=$1 AND i.state='active'`, p.node).Scan(&at, &version)
	} else {
		err = tx.QueryRow(ctx, `SELECT checked_at,version FROM paperboat.installation_update_reports WHERE machine_id=$1`, p.machine).Scan(&at, &version)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	return err == nil && s.Now().Sub(at) <= silentAfter, version, err
}

// drive moves p as far as it goes; moved is false while a machine is at work or watched.
func (s *Service) drive(ctx context.Context, tx *db.Tx, r run, p step, answers map[string]error) (moved bool, err error) {
	switch p.state {
	case "waiting":
		return s.begin(ctx, tx, r, p)
	case "running", "restoring":
		return s.working(ctx, tx, r, p)
	default: // watching
		return s.watch(ctx, tx, r, p, answers)
	}
}

func (s *Service) begin(ctx context.Context, tx *db.Tx, r run, p step) (bool, error) {
	on, version, err := s.seen(ctx, tx, p)
	if err != nil {
		return false, err
	}
	if version != "" {
		p.version = version
	}
	p.from, p.broke, p.healthy = p.version, false, nil
	switch {
	case !on && (p.part == "server" || p.part == "prepare"):
		p.message = "pbh on this machine does not answer. Run pbh status there."
		return s.fail(ctx, tx, r, p)
	case !on:
		p.message = "Does not answer. It is updated when it returns."
		return true, s.set(ctx, tx, r, p, "skipped")
	case p.task == installation.TaskUpdate && p.version == r.version && p.node != "":
		return true, s.set(ctx, tx, r, p, "watching")
	case p.task == installation.TaskUpdate && p.version == r.version:
		p.message = ""
		return true, s.set(ctx, tx, r, p, "updated")
	}
	p.attempt++
	if p.node != "" {
		asked, err := s.request(ctx, tx, r, p, r.version)
		if err != nil || !asked {
			return false, err // somebody updates this node by hand; it is this run's turn after that
		}
	}
	p.message = ""
	return false, s.set(ctx, tx, r, p, "running")
}

// request asks a node's pbh to go to version, as the Update button of one node does (selfhost.RequestUpdate).
func (s *Service) request(ctx context.Context, tx *db.Tx, r run, p step, version string) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO paperboat.selfhost_update_requests(node_id,id,target_version,requested_by,state,created_at,updated_at,way_back_hours) VALUES($1,$2,$3,$4,'requested',$5,$5,$6)
 ON CONFLICT (node_id) DO UPDATE SET id=excluded.id,target_version=excluded.target_version,requested_by=excluded.requested_by,state='requested',detail='',support_reference='',created_at=excluded.created_at,updated_at=excluded.updated_at,way_back_hours=excluded.way_back_hours
 WHERE selfhost_update_requests.state IN `+finishedRequestIn, p.node, r.taskID(p), version, r.by, s.Now().UTC(), int(r.wayBack(p)/time.Hour))
	return tag.RowsAffected() == 1, err
}

// wayBack is how long p's node must let itself be taken back: until the last node of its region was updated and watched, one
// after the other, each at its longest. At least a week.
func (r run) wayBack(p step) time.Duration {
	nodes := 0
	for _, q := range r.steps {
		if q.node != "" && q.region == p.region {
			nodes++
		}
	}
	return max(7*24*time.Hour, time.Duration(nodes)*(nodePickupLimit+nodeUpdateLimit+2*r.hold+healthyGrace)+time.Hour)
}

// working looks at how far a node is with its request. The machines of the installation report by themselves (Ask).
func (s *Service) working(ctx context.Context, tx *db.Tx, r run, p step) (bool, error) {
	waited := s.Now().Sub(p.changed)
	if p.node == "" {
		limit := machineTaskLimit
		switch {
		case p.part != "server":
		case r.shortStop: // it takes over at once
			limit += r.hold
		default:
			limit += time.Duration(r.trafficSteps) * r.hold
		}
		if waited < limit {
			return false, nil
		}
		return s.ended(ctx, tx, r, p, installation.TaskReport{State: installation.TaskFailed, Detail: "it did not finish in time"})
	}
	var state, detail, reference string
	err := tx.QueryRow(ctx, `SELECT state,detail,support_reference FROM paperboat.selfhost_update_requests WHERE node_id=$1 AND id=$2`, p.node, r.taskID(p)).Scan(&state, &detail, &reference)
	switch {
	case errors.Is(err, pgx.ErrNoRows): // the node was removed
		return s.ended(ctx, tx, r, p, installation.TaskReport{State: installation.TaskFailed, Detail: "this node was removed"})
	case err != nil:
		return false, err
	case state == "succeeded", state == "rolled_back", state == "failed":
		return s.ended(ctx, tx, r, p, installation.TaskReport{State: state, Detail: detail, SupportReference: reference})
	case state == "requested" && waited > nodePickupLimit, waited > nodeUpdateLimit:
		detail = "it did not finish in time"
		if state == "requested" {
			detail = "pbh does not ask for updates"
		}
		// Taken back, so that it does not start hours later.
		if _, err = tx.Exec(ctx, `UPDATE paperboat.selfhost_update_requests SET state='failed',detail=$3,updated_at=$4 WHERE node_id=$1 AND id=$2`, p.node, r.taskID(p), detail, s.Now().UTC()); err != nil {
			return false, err
		}
		return s.ended(ctx, tx, r, p, installation.TaskReport{State: installation.TaskFailed, Detail: detail})
	}
	doing := nodeDoing[state]
	if p.state == "restoring" || p.message == doing { // what broke stays to be read while it goes back
		return false, nil
	}
	p.message = doing
	return false, s.set(ctx, tx, r, p, p.state)
}

// nodeDoing is what a node's pbh reports, in words.
var nodeDoing = map[string]string{"requested": "Waiting for pbh to start.", "downloading": "Downloading the new version.", "verifying": "Checking its signature.",
	"swapping": "Installing it.", "checking": "Starting it."}

// ended is a machine that finished its task, forward or back.
func (s *Service) ended(ctx context.Context, tx *db.Tx, r run, p step, report installation.TaskReport) (bool, error) {
	why := report.Detail
	if report.SupportReference != "" {
		why += " (support reference " + report.SupportReference + ")"
	}
	if p.state == "restoring" {
		state, before := "restored", p.message
		if p.broke {
			state = "failed"
		}
		if report.State == installation.TaskSucceeded {
			p.version, p.message = p.from, strings.TrimSpace(before+" Back on "+p.from+".")
		} else {
			state, p.message = "failed", strings.TrimSpace(before+" It could not go back to "+p.from+": "+why)
		}
		if err := s.set(ctx, tx, r, p, state); err != nil {
			return false, err
		}
		return s.wentBack(ctx, tx, r)
	}
	if report.State == installation.TaskSucceeded {
		p.message = ""
		if p.task == installation.TaskBackup {
			return true, s.set(ctx, tx, r, p, "updated")
		}
		p.version = r.version
		if p.node != "" {
			return true, s.set(ctx, tx, r, p, "watching")
		}
		return true, s.set(ctx, tx, r, p, "updated")
	}
	p.message = why
	if report.State == installation.TaskRolledBack {
		p.message = "Back on " + p.from + ". " + why
	}
	return s.fail(ctx, tx, r, p)
}

// watch waits until the node and its whole region were healthy for the hold without a break.
func (s *Service) watch(ctx context.Context, tx *db.Tx, r run, p step, answers map[string]error) (bool, error) {
	problem, err := s.unhealthy(ctx, tx, r, p, answers)
	if err != nil {
		return false, err
	}
	now := s.Now().UTC()
	switch {
	case problem == "" && p.healthy != nil && now.Sub(*p.healthy) >= r.hold:
		p.message = ""
		return true, s.set(ctx, tx, r, p, "updated")
	case problem == "" && p.healthy == nil:
		p.healthy, p.message = &now, "Watching it before the next one."
	case problem != "" && now.Sub(p.changed) > r.hold+healthyGrace:
		p.message = problem
		return s.fail(ctx, tx, r, p)
	case problem != "":
		p.healthy, p.message = nil, problem
	default:
		return false, nil
	}
	return false, s.set(ctx, tx, r, p, "watching")
}

// unhealthy says what is wrong with the machines of p's region that this update touched.
func (s *Service) unhealthy(ctx context.Context, tx *db.Tx, r run, p step, answers map[string]error) (string, error) {
	var nodes []string
	for _, q := range r.steps {
		if q.position == p.position || !p.late && q.part == "region" && q.region == p.region && q.state == "updated" {
			nodes = append(nodes, q.node)
		}
	}
	// A node that was taken out of service by hand is not ready, and that is no failure.
	rows, err := tx.Query(ctx, `SELECT i.node_id,o.name,i.capability,coalesce(c.version,''),n.state='draining',(`+reachable+`) IS TRUE FROM paperboat.selfhost_installations o
 JOIN paperboat.selfhost_installations i ON i.installation_public_key=o.installation_public_key AND i.state='active' JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 LEFT JOIN paperboat.node_capacity c ON c.node_id=i.node_id WHERE o.node_id=ANY($1) AND o.state='active' ORDER BY i.node_id`, nodes)
	if err != nil {
		return "", err
	}
	var node, name, capability, version, problem string
	var draining, ready bool
	_, err = pgx.ForEachRow(rows, []any{&node, &name, &capability, &version, &draining, &ready}, func() error {
		switch failed, asked := answers[node]; {
		case problem != "" || draining:
		case !ready:
			problem = fmt.Sprintf("The %s part of %s did not become ready after the update.", capability, name)
		case version != r.version:
			problem = fmt.Sprintf("The %s part of %s still runs %s.", capability, name, version)
		case capability != "tunnel" || s.Answers == nil:
		case !asked:
			problem = fmt.Sprintf("%s was not asked from outside yet.", name)
		case failed != nil:
			problem = fmt.Sprintf("%s did not answer on port 443 after the update.", name)
		}
		return nil
	})
	return problem, err
}

// fail ends the update at p. A region goes back as a whole first; a machine that came back late goes alone.
func (s *Service) fail(ctx context.Context, tx *db.Tx, r run, p step) (bool, error) {
	p.broke = true
	forward := p.state == "watching" // it runs the new version, which is not healthy
	if err := s.set(ctx, tx, r, p, "failed"); err != nil {
		return false, err
	}
	if p.part == "region" {
		for _, q := range r.steps {
			own := q.position == p.position
			if own {
				q = p
			}
			if own && !forward || !own && (p.late || q.part != "region" || q.region != p.region || q.state != "updated") || q.from == "" || q.from == r.version {
				continue // it runs the version before, or was new before this update
			}
			q.attempt++
			asked, err := s.request(ctx, tx, r, q, q.from)
			if err != nil {
				return false, err
			}
			if !asked {
				q.message += " It could not go back to " + q.from + ": another update of it runs."
				if err = s.set(ctx, tx, r, q, "failed"); err != nil {
					return false, err
				}
				continue
			}
			if err = s.set(ctx, tx, r, q, "restoring"); err != nil {
				return false, err
			}
		}
	}
	return s.wentBack(ctx, tx, r)
}

// wentBack stops the update once nothing goes back any more.
func (s *Service) wentBack(ctx context.Context, tx *db.Tx, r run) (bool, error) {
	now, err := s.run(ctx, tx, r.id)
	if err != nil || now.has("restoring") {
		return false, err
	}
	return true, s.end(ctx, tx, r, "failed")
}

// scheduled starts the automatic update in its hour, and says when to look again.
func (s *Service) scheduled(ctx context.Context) (next time.Duration, err error) {
	settings, err := s.settings(ctx)
	if err != nil || !settings.Automatic {
		return otherwise, err
	}
	now := s.Now().UTC()
	if now.Hour() != settings.Hour {
		return now.Truncate(time.Hour).Add(time.Hour).Sub(now), nil
	}
	leader, err := s.leader(ctx, s.Store.Pool())
	if err != nil || !releaseindex.Newer(leader.server.Available, s.Version) {
		return whileMissing, err
	}
	var tried bool
	if err = s.Store.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.installation_updates WHERE version=$1 OR state='running')`, leader.server.Available).Scan(&tried); err != nil || tried {
		return whileMissing, err
	}
	_, err = s.Start(ctx, Start{Version: leader.server.Available, By: bySchedule})
	if errors.As(err, new(*NotReady)) || errors.As(err, new(*NeedsShortStop)) || errors.Is(err, ErrRunning) {
		return whileMissing, nil // the Updates page says why; the next minute of this hour tries again
	}
	return whileMissing, err
}

// Ask answers a machine: it keeps what the machine said, takes its report of a task and gives it its next one.
func (s *Service) Ask(ctx context.Context, r *http.Request, body []byte) (installation.UpdateAnswer, error) {
	var out installation.UpdateAnswer
	id, parts, err := s.Machines.Signer(ctx, r, body)
	if err != nil {
		return out, err
	}
	var in installation.UpdateReport
	if json.Unmarshal(body, &in) != nil || in.Validate() != nil {
		return out, ErrInvalid
	}
	var tracker *installation.TrackerMachine
	if slices.Contains(parts, string(installation.Server)) {
		if tracker, err = s.Machines.TrackerMachine(ctx); err != nil {
			return out, err
		}
	}
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = installation.UpdateAnswer{Tracker: tracker}
		if _, err := tx.Exec(ctx, `INSERT INTO paperboat.installation_update_reports(machine_id,version,checked_at,server) SELECT machine_id,$2,$3,$4 FROM paperboat.installation_machines WHERE machine_id=$1
 ON CONFLICT (machine_id) DO UPDATE SET version=excluded.version,checked_at=excluded.checked_at,server=excluded.server`, id, in.Version, s.Now().UTC(), in.Server); err != nil {
			return err
		}
		current, err := s.run(ctx, tx, "")
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// Every machine asks once a minute: a wake that got lost while a server's listener reconnected is made good here.
		if current.state == "running" {
			if err = wake(ctx, tx); err != nil {
				return err
			}
		}
		if current.state == "running" && in.Task != nil {
			if err = s.reported(ctx, tx, current, id, *in.Task); err != nil {
				return err
			}
			if current, err = s.run(ctx, tx, current.id); err != nil {
				return err
			}
		}
		view := current.view()
		out.Run = &view
		if p, ok := current.next(); ok && current.state == "running" && p.machine == id && p.state == "running" {
			out.Task = &installation.UpdateTask{ID: current.taskID(p), Kind: p.task, Version: current.version, ShortStop: current.shortStop && p.part == "server"}
		}
		return nil
	})
	return out, err
}

// reported takes what machine id says about the task it was given. A report of an earlier try or another machine's task changes nothing.
func (s *Service) reported(ctx context.Context, tx *db.Tx, r run, id string, report installation.TaskReport) error {
	for _, p := range r.steps {
		if p.machine != id || p.state != "running" || r.taskID(p) != report.ID {
			continue
		}
		if report.State == installation.TaskRunning {
			if p.message = report.Detail; p.message == "" {
				return nil
			}
			return s.set(ctx, tx, r, p, p.state)
		}
		if _, err := s.ended(ctx, tx, r, p, report); err != nil {
			return err
		}
		return s.advance(ctx, tx, r.id, nil)
	}
	return nil
}

// StartFromMachine is `pbh update` on the server's own machine.
func (s *Service) StartFromMachine(ctx context.Context, r *http.Request, body []byte) (installation.UpdateRun, error) {
	id, parts, err := s.Machines.Signer(ctx, r, body)
	if err != nil {
		return installation.UpdateRun{}, err
	}
	var in installation.UpdateStart
	if json.Unmarshal(body, &in) != nil || in.RunID == "" {
		return installation.UpdateRun{}, ErrInvalid
	}
	leads := false
	for _, part := range parts {
		leads = leads || part == string(installation.Server)
	}
	if !leads || id == "" {
		return installation.UpdateRun{}, &NotReady{"Start the update on the machine that runs the server, or on the Updates page."}
	}
	return s.Start(ctx, Start{RunID: in.RunID, Version: in.Version, ShortStop: in.ShortStop, By: byPbh})
}
