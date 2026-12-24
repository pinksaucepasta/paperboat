// Package updates updates a whole self-hosted installation: a backup, the server, then region by region, then the console, the
// admin panel and what is left. The database holds how far it is, so it goes on whichever server leads and after a restart. A
// machine's pbh does its own part and goes back by itself when the new version does not become healthy; this package decides who is
// next, watches a region before the next one, and takes a whole region back when one of its machines fails.
//
// Prior art: teleport's halt-on-error rollout by groups (lib/autoupdate/rollout/strategy_haltonerror.go).
package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	installed "github.com/pinksaucepasta/paperboat/server/internal/installation"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

// Service runs the updates of this installation.
type Service struct {
	Store    *db.DB
	Machines *installed.Machines
	Audit    *audit.Writer
	// Answers asks a tunnel node from outside, on its public address; nil when it answers.
	Answers func(ctx context.Context, installationID string) error
	Version string // the release this server runs
	Now     func() time.Time

	once   sync.Once
	signal chan struct{}
	due    time.Time // when the worker looks again; only the worker uses it
}

const (
	bySchedule = "schedule"
	byPbh      = "pbh"

	settingName = "updates"
	// A machine or node that said nothing for this long is off: it is skipped, and updated when it returns.
	silentAfter = 5 * time.Minute
)

var (
	ErrRunning  = errors.New("an update is running already")
	ErrNotFound = errors.New("not found")
	ErrInvalid  = errors.New("the update settings are invalid")
	ErrState    = errors.New("this update has nothing to try again or to go on with")
)

// NotReady says why an update cannot start.
type NotReady struct{ Message string }

func (e *NotReady) Error() string { return e.Message }

// NeedsShortStop is an update that has no room for a second server, and nobody accepted a short stop.
type NeedsShortStop struct{ Message string }

func (e *NeedsShortStop) Error() string { return e.Message }

// Settings are when and in which order updates run. Hour is UTC; weekday 0 is Sunday.
type Settings struct {
	Automatic   bool     `json:"automatic"`
	Weekday     int      `json:"weekday"`
	Hour        int      `json:"hour"`
	RegionOrder []string `json:"region_order"`
}

func (s Settings) valid() bool {
	seen := map[string]bool{}
	for _, region := range s.RegionOrder {
		if region == "" || len(region) > 63 || seen[region] {
			return false
		}
		seen[region] = true
	}
	return s.Weekday >= 0 && s.Weekday <= 6 && s.Hour >= 0 && s.Hour <= 23 && len(s.RegionOrder) <= 100
}

func (s *Service) settings(ctx context.Context) (Settings, error) {
	out, err := installed.Setting(ctx, s.Store, settingName, Settings{Hour: 3})
	if out.RegionOrder == nil {
		out.RegionOrder = []string{}
	}
	return out, err
}

// SetSettings keeps when and in which order updates run.
func (s *Service) SetSettings(ctx context.Context, operator string, in Settings) (Settings, error) {
	if !in.valid() {
		return Settings{}, ErrInvalid
	}
	err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := installed.SetTx(ctx, tx, settingName, in, operator); err != nil {
			return err
		}
		if err := wake(ctx, tx); err != nil {
			return err
		}
		return s.record(ctx, tx, operator, "update.settings_changed", "updates", "")
	})
	if err != nil {
		return Settings{}, err
	}
	return s.settings(ctx)
}

func (s *Service) record(ctx context.Context, tx *db.Tx, actor, event, id, name string) error {
	kind := audit.ActorAdmin
	if actor == bySchedule || actor == byPbh {
		actor, kind = "", audit.ActorSystem
	}
	return s.Audit.WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: kind, EventType: event, ResourceType: "update", ResourceID: id, TargetName: name})
}

// Available is a release that can be installed.
type Available struct {
	Version     string    `json:"version"`
	PublishedAt time.Time `json:"published_at"`
}

// Updates is the Updates page.
type Updates struct {
	Version   string                  `json:"version"`
	Channel   string                  `json:"channel"`
	Available *Available              `json:"available,omitempty"`
	Run       *installation.UpdateRun `json:"run,omitempty"`
	Settings  Settings                `json:"settings"`
	// OwnNodesBehind are nodes people added themselves, on an older version. Their owners update them.
	OwnNodesBehind int `json:"own_nodes_behind"`
}

// Read is the Updates page.
func (s *Service) Read(ctx context.Context) (Updates, error) {
	out := Updates{Version: s.Version, Channel: releaseindex.ChannelStable}
	var err error
	if out.Settings, err = s.settings(ctx); err != nil {
		return out, err
	}
	if out.Run, err = s.lastRun(ctx, s.Store.Pool()); err != nil {
		return out, err
	}
	leader, err := s.leader(ctx, s.Store.Pool())
	if err != nil {
		return out, err
	}
	if leader.server.Channel != "" {
		out.Channel = leader.server.Channel
	}
	if v := leader.server.Available; releaseindex.Newer(v, s.Version) {
		// A release is named after the day it was made.
		day, _ := time.Parse("2006.01.02", v[:strings.LastIndex(v, ".")])
		out.Available = &Available{Version: v, PublishedAt: day}
	}
	rows, err := s.Store.Pool().Query(ctx, `SELECT min(c.version) FROM paperboat.selfhost_installations i JOIN paperboat.node_capacity c ON c.node_id=i.node_id
 WHERE i.scope_kind<>'global' AND i.state='active' AND c.version<>'' GROUP BY i.installation_public_key`)
	if err != nil {
		return out, err
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, version := range versions {
		if releaseindex.Newer(s.Version, version) {
			out.OwnNodesBehind++
		}
	}
	return out, err
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// leading is the machine that runs the server, as its pbh last described it.
type leading struct {
	id, name string
	at       time.Time // zero: it never asked
	server   installation.UpdateServer
}

func (s *Service) leader(ctx context.Context, from querier) (leading, error) {
	var out leading
	var at *time.Time
	var raw []byte
	err := from.QueryRow(ctx, `SELECT m.machine_id,m.name,r.checked_at,r.server FROM paperboat.installation_machines m
 LEFT JOIN paperboat.installation_update_reports r USING (machine_id) WHERE 'server'=ANY(m.parts) ORDER BY m.joined_at,m.machine_id LIMIT 1`).Scan(&out.id, &out.name, &at, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil || at == nil || raw == nil {
		return out, err
	}
	out.at = *at
	return out, json.Unmarshal(raw, &out.server)
}

// Check is one line of what is looked at before an update.
type Check struct {
	Name    string `json:"name"` // machines, images, backup or room
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

type Checks struct {
	Ready bool `json:"ready"`
	// ShortStop: there is no room for a second server beside the old one.
	ShortStop bool    `json:"short_stop"`
	Checks    []Check `json:"checks"`
}

// Check says whether an update can start. pbh looks at the room once more before it changes anything.
func (s *Service) Check(ctx context.Context) (Checks, error) {
	leader, err := s.leader(ctx, s.Store.Pool())
	if err != nil {
		return Checks{}, err
	}
	machines, err := s.machinesCheck(ctx, leader)
	if err != nil {
		return Checks{}, err
	}
	backup, err := s.backupCheck(ctx)
	if err != nil {
		return Checks{}, err
	}
	images := Check{"images", true, "The images of the new version can be fetched."}
	if leader.server.ImagesProblem != "" {
		images = Check{"images", false, leader.server.ImagesProblem}
	}
	room, short, err := s.roomCheck(ctx, leader.server.Room)
	if err != nil {
		return Checks{}, err
	}
	out := Checks{ShortStop: short, Checks: []Check{machines, images, backup, room}}
	// No room for two servers is a question, not a refusal.
	out.Ready = machines.OK && images.OK && backup.OK && (room.OK || short)
	return out, nil
}

func (s *Service) machinesCheck(ctx context.Context, leader leading) (Check, error) {
	switch {
	case leader.id == "":
		return Check{"machines", false, "The server's machine is not set up with pbh, so it cannot be updated from here."}, nil
	case s.Now().Sub(leader.at) > silentAfter:
		return Check{"machines", false, "pbh on " + leader.name + ", the server's machine, does not answer. Run pbh status there."}, nil
	}
	steps, err := s.plan(ctx, s.Store.Pool(), leader, Settings{})
	if err != nil {
		return Check{}, err
	}
	var off []string
	for _, step := range steps {
		switch {
		case step.off && step.task == installation.TaskUpdate && !slices.Contains(off, step.name):
			off = append(off, step.name)
		case !step.off && step.part == "region" && releaseindex.Newer(s.Version, step.version):
			// The server accepts nodes one version back, not two.
			return Check{"machines", false, step.name + " in " + step.regionName + " still runs " + step.version + ". Update that region first."}, nil
		}
	}
	switch len(off) {
	case 0:
		return Check{"machines", true, "Every machine answers."}, nil
	case 1:
		return Check{"machines", true, off[0] + " does not answer. It is updated when it returns."}, nil
	}
	return Check{"machines", true, installation.Line(strings.Join(off, ", "), 300) + " do not answer. They are updated when they return."}, nil
}

// backupCheck reads what the database's machine reported about its backups (installation_machines.report).
func (s *Service) backupCheck(ctx context.Context) (Check, error) {
	var raw []byte
	err := s.Store.Pool().QueryRow(ctx, `SELECT coalesce(report->'backup','null') FROM paperboat.installation_machines WHERE 'database'=ANY(parts) ORDER BY joined_at,machine_id LIMIT 1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return Check{"backup", true, "pbh does not run the database, so it makes no backup of it before the update."}, nil
	}
	if err != nil {
		return Check{}, err
	}
	var backup *struct {
		LastGoodAt *time.Time        `json:"last_good_at"`
		Problems   map[string]string `json:"problems"`
	}
	if err = json.Unmarshal(raw, &backup); err != nil {
		return Check{}, fmt.Errorf("read the backup report: %w", err)
	}
	switch {
	case backup == nil:
		return Check{"backup", true, "Backups are off."}, nil
	case backup.LastGoodAt == nil:
		return Check{"backup", false, "No backup has worked yet."}, nil
	case len(backup.Problems) > 0:
		return Check{"backup", false, "The backups have a problem. See Problems."}, nil
	}
	return Check{"backup", true, "The last backup is good. Another one is made before the update."}, nil
}

// roomCheck reports whether a second server fits beside this one, and when not, whether a short stop would do.
func (s *Service) roomCheck(ctx context.Context, room installation.Room) (Check, bool, error) {
	if room.DiskNeeded > room.DiskFree {
		return Check{"room", false, fmt.Sprintf("The new version needs %s of disk space, %s are free.", size(room.DiskNeeded), size(room.DiskFree))}, false, nil
	}
	if room.MemoryNeeded > room.MemoryFree {
		return Check{"room", false, fmt.Sprintf("A second server needs %s of memory, %s are free. The update can stop the server for a moment instead.", size(room.MemoryNeeded), size(room.MemoryFree))}, true, nil
	}
	// The second server opens as many database connections as this one may.
	needed, free := int(s.Store.Pool().Config().MaxConns), 0
	err := s.Store.Pool().QueryRow(ctx, `SELECT current_setting('max_connections')::int-current_setting('superuser_reserved_connections')::int
 -(SELECT count(*) FROM pg_stat_activity WHERE backend_type='client backend')::int`).Scan(&free)
	if err != nil {
		return Check{}, false, err
	}
	if needed > free {
		return Check{"room", false, fmt.Sprintf("A second server may need %d database connections, %d are free. The update can stop the server for a moment instead.", needed, max(free, 0))}, true, nil
	}
	return Check{"room", true, "There is room for the new server beside the old one."}, false, nil
}

func size(bytes uint64) string {
	if bytes >= 10_000_000_000 {
		return fmt.Sprintf("%d GB", bytes/1_000_000_000)
	}
	return fmt.Sprintf("%d MB", bytes/1_000_000)
}

// Start is a new update.
type Start struct {
	RunID           string // empty: a new one
	Version         string
	ShortStop       bool // whoever starts it accepts one
	StopAfterServer bool
	By              string
}

// Start starts an update of every machine.
func (s *Service) Start(ctx context.Context, in Start) (installation.UpdateRun, error) {
	var none installation.UpdateRun
	if in.RunID == "" {
		in.RunID = "upd_" + uuid.NewString()
	}
	if !runID(in.RunID) || !releaseindex.IsVersion(in.Version) {
		return none, ErrInvalid
	}
	if known, err := s.run(ctx, s.Store.Pool(), in.RunID); err == nil {
		return known.view(), nil // the same request again
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return none, err
	}
	leader, err := s.leader(ctx, s.Store.Pool())
	if err != nil {
		return none, err
	}
	// Only pbh, whose admin names a version on the server's own machine, may choose another one than the newest.
	if in.By != byPbh && in.Version != leader.server.Available {
		return none, &NotReady{"This version is not the newest one any more. Reload the page."}
	}
	if !releaseindex.Newer(in.Version, s.Version) {
		return none, &NotReady{"The server runs " + s.Version + " already. An update never goes back to an older version; restore a backup for that."}
	}
	checks, err := s.Check(ctx)
	if err != nil {
		return none, err
	}
	for _, check := range checks.Checks {
		if check.OK || check.Name == "images" && in.By == byPbh { // pbh asked for the images of the version it names
			continue
		}
		if check.Name != "room" || !checks.ShortStop {
			return none, &NotReady{check.Message}
		}
		if !in.ShortStop {
			return none, &NeedsShortStop{check.Message}
		}
	}
	settings, err := s.settings(ctx)
	if err != nil {
		return none, err
	}
	run := run{id: in.RunID, version: in.Version, state: "running", by: in.By, shortStop: checks.ShortStop, stopAfterServer: in.StopAfterServer, hold: time.Duration(leader.server.HoldSeconds) * time.Second, trafficSteps: leader.server.TrafficSteps}
	return s.create(ctx, run, "update.started", func(tx *db.Tx) ([]step, error) { return s.plan(ctx, tx, leader, settings) })
}

func runID(id string) bool {
	return strings.HasPrefix(id, "upd_") && len(id) >= 12 && len(id) <= 64 && !strings.ContainsFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	})
}

// create stores a run with its steps and takes its first step.
func (s *Service) create(ctx context.Context, r run, event string, steps func(*db.Tx) ([]step, error)) (installation.UpdateRun, error) {
	err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := onlyOne(ctx, tx, r.id); errors.Is(err, errKnown) {
			return nil
		} else if err != nil {
			return err
		}
		planned, err := steps(tx)
		if err != nil {
			return err
		}
		r.started = s.Now().UTC()
		if _, err = tx.Exec(ctx, `INSERT INTO paperboat.installation_updates(run_id,version,state,started_by,short_stop,stop_after_server,only_region,hold_seconds,traffic_steps,started_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, r.id, r.version, r.state, r.by, r.shortStop, r.stopAfterServer, r.onlyRegion, int(r.hold/time.Second), r.trafficSteps, r.started); err != nil {
			return err
		}
		for i, p := range planned {
			if _, err = tx.Exec(ctx, `INSERT INTO paperboat.installation_update_steps(run_id,position,part,region,region_name,name,machine_id,node_id,task,version,changed_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, r.id, i, p.part, p.region, p.regionName, p.name, p.machine, p.node, p.task, p.version, r.started); err != nil {
				return err
			}
		}
		if err = s.record(ctx, tx, r.by, event, r.id, r.version); err != nil {
			return err
		}
		if err = wake(ctx, tx); err != nil {
			return err
		}
		return s.advance(ctx, tx, r.id, nil)
	})
	if err != nil {
		return installation.UpdateRun{}, err
	}
	return s.view(ctx, r.id)
}

// errKnown is a start that was sent twice.
var errKnown = errors.New("this update was started already")

// onlyOne makes starts wait for each other and refuses a second update. started is the id of a new one.
func onlyOne(ctx context.Context, tx *db.Tx, started string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('installation_updates',0))`); err != nil {
		return err
	}
	var known, running bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.installation_updates WHERE run_id=$1),EXISTS(SELECT 1 FROM paperboat.installation_updates WHERE state='running')`, started).Scan(&known, &running); err != nil {
		return err
	}
	if known {
		return errKnown
	}
	if running {
		return ErrRunning
	}
	return nil
}

// Retry repeats the part that failed, a region with all its machines, and goes on.
func (s *Service) Retry(ctx context.Context, operator, id string) (installation.UpdateRun, error) {
	return s.resume(ctx, operator, id, "update.retried", func(ctx context.Context, tx *db.Tx, r run) error {
		if !r.canRetry() {
			return ErrState
		}
		_, err := tx.Exec(ctx, `UPDATE paperboat.installation_update_steps s SET state='waiting',broke=false,message='',healthy_since=NULL,changed_at=$2
 WHERE run_id=$1 AND state IN ('failed','restored') AND EXISTS(SELECT 1 FROM paperboat.installation_update_steps f WHERE f.run_id=s.run_id AND f.state='failed' AND f.part=s.part AND f.region=s.region)`, id, s.Now().UTC())
		return err
	})
}

// Continue leaves a region that failed on its old version and finishes the rest. After "stop after the server" it does the rest.
func (s *Service) Continue(ctx context.Context, operator, id string) (installation.UpdateRun, error) {
	return s.resume(ctx, operator, id, "update.continued", func(ctx context.Context, tx *db.Tx, r run) error {
		if !r.canContinue() {
			return ErrState
		}
		_, err := tx.Exec(ctx, `UPDATE paperboat.installation_updates SET stop_after_server=false,only_region='' WHERE run_id=$1`, id)
		return err
	})
}

// resume lets the last run go on after change.
func (s *Service) resume(ctx context.Context, operator, id, event string, change func(context.Context, *db.Tx, run) error) (installation.UpdateRun, error) {
	err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := onlyOne(ctx, tx, ""); err != nil {
			return err
		}
		r, err := s.run(ctx, tx, "")
		if errors.Is(err, pgx.ErrNoRows) || err == nil && r.id != id {
			return ErrNotFound // only the last one: an older one names an older version
		}
		if err != nil {
			return err
		}
		if err = change(ctx, tx, r); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE paperboat.installation_updates SET state='running',finished_at=NULL WHERE run_id=$1`, id); err != nil {
			return err
		}
		if err = s.record(ctx, tx, operator, event, id, r.version); err != nil {
			return err
		}
		if err = wake(ctx, tx); err != nil {
			return err
		}
		return s.advance(ctx, tx, id, nil)
	})
	if err != nil {
		return installation.UpdateRun{}, err
	}
	return s.view(ctx, id)
}

// UpdateRegion brings one region to the version the server runs, never to a newer one.
func (s *Service) UpdateRegion(ctx context.Context, operator, region string) (installation.UpdateRun, error) {
	if !releaseindex.IsVersion(s.Version) {
		return installation.UpdateRun{}, &NotReady{"This server is not a release, so there is no version to bring the region to."}
	}
	last, err := s.run(ctx, s.Store.Pool(), "")
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return installation.UpdateRun{}, err
	}
	if err == nil && last.version == s.Version && slices.ContainsFunc(last.steps, func(p step) bool { return p.region == region && region != "" }) {
		return s.resume(ctx, operator, last.id, "update.region_started", func(ctx context.Context, tx *db.Tx, _ run) error {
			if _, err := tx.Exec(ctx, `UPDATE paperboat.installation_updates SET only_region=$2 WHERE run_id=$1`, last.id, region); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE paperboat.installation_update_steps SET state='waiting',broke=false,late=false,message='',healthy_since=NULL,changed_at=$3 WHERE run_id=$1 AND region=$2`, last.id, region, s.Now().UTC())
			return err
		})
	}
	leader, err := s.leader(ctx, s.Store.Pool())
	if err != nil {
		return installation.UpdateRun{}, err
	}
	hold := time.Duration(max(leader.server.HoldSeconds, 1)) * time.Second
	r := run{id: "upd_" + uuid.NewString(), version: s.Version, state: "running", by: operator, onlyRegion: region, hold: hold, trafficSteps: max(leader.server.TrafficSteps, 1)}
	return s.create(ctx, r, "update.region_started", func(tx *db.Tx) ([]step, error) {
		all, err := s.plan(ctx, tx, leader, Settings{})
		if err != nil {
			return nil, err
		}
		steps := slices.DeleteFunc(all, func(p step) bool { return p.region != region || region == "" })
		if len(steps) == 0 {
			return nil, ErrNotFound
		}
		return steps, nil
	})
}

func (s *Service) lastRun(ctx context.Context, from querier) (*installation.UpdateRun, error) {
	r, err := s.run(ctx, from, "")
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	view := r.view()
	return &view, nil
}

func (s *Service) view(ctx context.Context, id string) (installation.UpdateRun, error) {
	r, err := s.run(ctx, s.Store.Pool(), id)
	return r.view(), err
}
