package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/steps"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

const (
	stateDir  = "/var/lib/paperboat/backup"
	cronFile  = "/etc/cron.d/paperboat-backup"
	pgbrConf  = pgbackrestDir + "/pgbackrest.conf"
	asyncLog  = "/var/log/pgbackrest/paperboat-archive-push-async.log"
	logWindow = 256 << 10
)

// applied is what SetBackups last put in place completely; it holds the places' credentials and is owner-only.
type applied struct {
	Digest  string  `json:"digest"` // of what they are set up with
	Backups Backups `json:"backups"`
}

// SetBackups makes the backups of this machine's database what b says. It does nothing when nothing changed. A new place
// gets a full copy that is read back before the old one leaves the configuration; when that fails the old one stays.
// Backups at a place that is left are not deleted. b's own plan holds only while nobody set one in the admin panel.
func SetBackups(ctx context.Context, out io.Writer, b Backups, keys MachineKeys, release string) error {
	unlock, err := lockState("setup.lock", true)
	if err != nil {
		return err
	}
	defer unlock()
	return setBackups(ctx, out, b, keys, release)
}

func setBackups(ctx context.Context, out io.Writer, b Backups, keys MachineKeys, release string) error {
	if b.Schedule == "" {
		return backupsOff(ctx)
	}
	if err := refuseForeignConfig(pgbrConf, "/etc/pgbackrest.conf"); err != nil {
		return err
	}
	port, err := clusterPort()
	if err != nil {
		return err
	}
	var old applied
	had := readJSON(filepath.Join(stateDir, "applied.json"), &old)
	if b.BackupPlan, err = planned(ctx, port, b.BackupPlan); err != nil && had == nil {
		b.BackupPlan = old.Backups.BackupPlan // the database does not say: as it was
	}
	config, err := b.backrestConfig(keys)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(config + cronTable(b.Schedule) + strconv.FormatBool(b.AnySecond)))
	next := applied{Digest: hex.EncodeToString(sum[:]), Backups: b}
	if had == nil && old.Digest == next.Digest && exists(cronFile) && archiving(ctx, port) {
		return nil
	}
	if had != nil && !errors.Is(had, os.ErrNotExist) {
		return fmt.Errorf("read what backups are set up: %w", had)
	}
	added := addedPlaces(old.Backups.Places, b.Places)
	for _, p := range added {
		if err := p.test(ctx, keys); err != nil {
			return err
		}
	}
	switch {
	case len(added) == 0:
		err = applySetup(ctx, out, b, keys)
	case had != nil: // the first time
		if err = applySetup(ctx, out, b, keys); err == nil {
			steps.Say(out, "Making the first backup")
			err = backup(ctx, out, release, fullBackup)
		}
	default:
		err = changePlaces(ctx, out, old.Backups, b, added, keys, release)
	}
	if err != nil {
		return err
	}
	if err := writeState(filepath.Join(stateDir, "applied.json"), next, 0o600); err != nil {
		return err
	}
	return check(ctx, out, release, b, "")
}

// planned is the plan the admin panel keeps in the database on port, or otherwise while there is none. With an error the database
// did not say, or holds one that cannot be used.
func planned(ctx context.Context, port int, otherwise installation.BackupPlan) (installation.BackupPlan, error) {
	raw, err := psql(ctx, port, "paperboat", "select coalesce((select value::text from paperboat.installation_settings where name = '"+installation.BackupPlanSetting+"'), '')")
	if err != nil || raw == "" {
		return otherwise, err
	}
	var plan installation.BackupPlan
	if err := json.Unmarshal([]byte(raw), &plan); err != nil {
		return otherwise, fmt.Errorf("read the backup times: %w", err)
	}
	if plan, err = plan.Check(); err != nil {
		return otherwise, fmt.Errorf("the backup times in the database cannot be used: %w", err)
	}
	return plan, nil
}

// followPlan sets the backups up again when the admin panel says other times, and returns the ones in use. While the database does
// not answer, or the new times cannot be set up, the ones on this machine stay.
func followPlan(ctx context.Context, out io.Writer, release string, current Backups) (Backups, error) {
	unlock, err := lockState("setup.lock", false)
	if err != nil {
		return current, nil // a pbh apply or an earlier check is at it
	}
	defer unlock()
	port, err := clusterPort()
	if err != nil {
		return current, nil // the check itself says that the database does not answer
	}
	plan, err := planned(ctx, port, installation.DefaultBackupPlan)
	if err != nil || plan == current.BackupPlan {
		return current, nil
	}
	fmt.Fprintln(out, "The admin panel has other times for the backups: setting them up.")
	keys, err := LoadMachineKeys()
	if err != nil {
		return current, err
	}
	next := current
	next.BackupPlan = plan
	if err := setBackups(ctx, out, next, keys, release); err != nil {
		return current, err
	}
	return next, nil
}

// addedPlaces are the places of next that no place of old is.
func addedPlaces(old, next []Place) []Place {
	var added []Place
	for _, p := range next {
		if !slices.ContainsFunc(old, func(o Place) bool { return o.identity() == p.identity() }) {
			added = append(added, p)
		}
	}
	return added
}

// changePlaces adds the new places one at a time, each beside one that already works (pgBackRest is set up for two at most), and only
// then writes the wanted configuration.
func changePlaces(ctx context.Context, out io.Writer, old, next Backups, added []Place, keys MachineKeys, release string) error {
	// The place to keep meanwhile: one that stays if possible, and one that answers. A broken one is often why they change.
	candidates := slices.Clone(old.Places)
	slices.SortStableFunc(candidates, func(x, y Place) int {
		stays := func(p Place) int {
			if slices.ContainsFunc(next.Places, func(n Place) bool { return n.identity() == p.identity() }) {
				return 0
			}
			return 1
		}
		return stays(x) - stays(y)
	})
	var kept []Place
	for _, p := range candidates {
		if p.test(ctx, keys) == nil {
			kept = []Place{p}
			break
		}
	}
	for _, p := range added {
		step := next
		step.Places = append(slices.Clone(kept), p)
		if err := fillPlace(ctx, out, step, len(step.Places), keys, release); err != nil {
			restore := applySetup(context.WithoutCancel(ctx), out, old, keys)
			err = fmt.Errorf("the new %s did not take a backup, the old configuration stays: %w", p.Describe(), err)
			if restore != nil {
				return errors.Join(err, fmt.Errorf("writing the old configuration back reported: %w", restore))
			}
			return err
		}
		kept = []Place{p}
	}
	return applySetup(ctx, out, next, keys)
}

// fillPlace configures b, makes a full backup and reads back everything in place number n.
func fillPlace(ctx context.Context, out io.Writer, b Backups, n int, keys MachineKeys, release string) error {
	if err := applySetup(ctx, out, b, keys); err != nil {
		return err
	}
	start := time.Now().Add(-time.Minute)
	fmt.Fprintln(out, "Making a backup in the new place")
	// Every place is tried; one that is away must not fail the new one, so what counts is what arrived there.
	backupErr := backup(ctx, out, release, fullBackup)
	info, err := repositories(ctx)
	if err != nil {
		return errors.Join(backupErr, err)
	}
	if !slices.ContainsFunc(info.places(n)[n-1].backups, func(c copyOf) bool { return c.full && !c.stop.Before(start) }) {
		return errors.Join(backupErr, errors.New("no full backup arrived"))
	}
	return verifyPlace(ctx, out, n)
}

func archiving(ctx context.Context, port int) bool {
	mode, err := psql(ctx, port, "postgres", "show archive_mode;")
	return err == nil && mode == "on"
}

// backupsOff removes the schedule and the archiving; the backups that exist stay where they are.
func backupsOff(ctx context.Context) error {
	if err := refuseUnfinishedRestore(dataDir); err != nil {
		return err // it would turn archiving on or off in a database that may still be given up
	}
	if err := removeFiles(cronFile); err != nil {
		return err
	}
	port, err := clusterPort()
	if err != nil {
		return err
	}
	if port != 0 && archiving(ctx, port) {
		if _, err := psql(ctx, port, "postgres", "alter system reset archive_mode;\nalter system reset archive_command;\nalter system reset archive_timeout;"); err != nil {
			return fmt.Errorf("turn archiving off: %w", err)
		}
		if _, err := run(ctx, command{}, "pg_ctlcluster", pgVersion, pgCluster, "restart"); err != nil {
			return fmt.Errorf("restart the database: %w", err)
		}
	}
	return removeFiles(filepath.Join(stateDir, "applied.json"), filepath.Join(stateDir, "memory.json"), filepath.Join(stateDir, "state.json"))
}

// refuseForeignConfig: pgBackRest has one configuration per machine, and one that serves another database is not ours.
func refuseForeignConfig(paths ...string) error {
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "[") && line != "[paperboat]" && line != "[global]" && !strings.HasPrefix(line, "[global:") {
				return fmt.Errorf("this machine already uses pgBackRest for another database (%s); pbh will not change that configuration", path)
			}
		}
	}
	return nil
}

// RunScheduled is what cron runs as `pbh database backup auto`, `verify`, `restore-test` and `check`: the step, then the
// checks, and the result in state.json.
func RunScheduled(ctx context.Context, out io.Writer, release string, args []string) error {
	step := strings.Join(args, " ")
	if step != "backup auto" && step != "verify" && step != "restore-test" && step != "check" {
		return errors.New("use pbh database backup auto, verify, restore-test or check")
	}
	var current applied
	if err := readJSON(filepath.Join(stateDir, "applied.json"), &current); err != nil {
		return fmt.Errorf("backups are not set up on this machine: %w", err)
	}
	if step != "check" {
		fmt.Fprintf(out, "%s pbh database %s\n", time.Now().UTC().Format(time.RFC3339), step)
	}
	var stepErr error
	switch step {
	case "backup auto":
		stepErr = backup(ctx, out, release, autoBackup)
	case "verify":
		stepErr = verify(ctx, out)
	case "restore-test":
		_, stepErr = testRestore(ctx, out, time.Time{})
	case "check":
		step = ""
		if current.Backups, stepErr = followPlan(ctx, out, release, current.Backups); stepErr != nil {
			stepErr = fmt.Errorf("the backup times of the admin panel could not be set up, the earlier ones stay: %w", stepErr)
		}
		if err := remember(func(m *memory) { m.record("plan", stepErr, time.Now()) }); err != nil {
			return errors.Join(stepErr, err)
		}
	}
	if step != "" {
		if err := remember(func(m *memory) { m.record(step, stepErr, time.Now()) }); err != nil {
			return errors.Join(stepErr, err)
		}
	}
	return errors.Join(stepErr, check(ctx, out, release, current.Backups, step))
}

// memory is what one check leaves for the next; state.json is only what others read.
type memory struct {
	FailedCount int64              `json:"failed_count"`
	StatsReset  float64            `json:"stats_reset"`
	ArchivedAt  float64            `json:"archived_at"` // of the WAL position below
	Position    string             `json:"position"`
	DropSeen    string             `json:"drop_seen"` // time of the newest "dropped WAL" line handled
	NeedsFull   bool               `json:"needs_full"`
	Failures    map[string]failure `json:"failures"`
	LastGood    time.Time          `json:"last_good"`
}

type failure struct {
	At      time.Time `json:"at"`
	Message string    `json:"message"`
}

var failureText = map[string]string{
	"backup auto":  "The last backup did not finish.",
	"backup full":  "The new full backup did not finish.",
	"verify":       "The stored backups did not pass their check.",
	"restore-test": "The last restore test failed.",
	"plan":         "The changed backup times could not be set up. The earlier ones stay in use.",
}

func (m *memory) record(step string, err error, now time.Time) {
	if step == "backup full" || step == "backup auto" {
		// Either kind of backup that works settles both.
		if err == nil {
			delete(m.Failures, "backup auto")
			delete(m.Failures, "backup full")
		}
	}
	if err == nil {
		delete(m.Failures, step)
		return
	}
	if m.Failures == nil {
		m.Failures = map[string]failure{}
	}
	m.Failures[step] = failure{At: now.UTC(), Message: failureText[step]}
}

// remember changes memory.json under a lock: a check runs every five minutes, also while a long backup does.
func remember(change func(*memory)) error {
	unlock, err := lockState("memory.lock", true)
	if err != nil {
		return err
	}
	defer unlock()
	path := filepath.Join(stateDir, "memory.json")
	var m memory
	if err := readJSON(path, &m); err != nil && !errors.Is(err, os.ErrNotExist) {
		m = memory{} // a damaged memory only loses what the next checks learn again
	}
	change(&m)
	return writeState(path, m, 0o600)
}

// check looks at the database and the places, starts the full backup that dropped changes ask for, and writes state.json.
func check(ctx context.Context, out io.Writer, release string, b Backups, step string) error {
	s, sampleErr := takeSample(ctx, len(b.Places))
	dropped := newestDrop(asyncLog)
	var needsFull bool
	if err := remember(func(m *memory) {
		if dropped > m.DropSeen {
			m.DropSeen, m.NeedsFull = dropped, true
		}
		needsFull = m.NeedsFull
	}); err != nil {
		return err
	}
	// Only the five-minute check starts it, once until it works; a second check finds the lock held.
	if needsFull && step == "" {
		if unlock, err := lockState("full.lock", false); err == nil {
			fmt.Fprintln(out, "Changes were dropped while a backup place was away: making a new full backup.")
			fullErr := backup(ctx, out, release, fullBackup)
			unlock()
			if err := remember(func(m *memory) {
				m.record("backup full", fullErr, time.Now())
				m.NeedsFull = fullErr != nil
				needsFull = m.NeedsFull
			}); err != nil {
				return err
			}
			s, sampleErr = takeSample(ctx, len(b.Places))
		}
	}
	var report state
	err := remember(func(m *memory) {
		var found map[string]string
		if sampleErr != nil {
			found = map[string]string{"backup_archiver": "the database does not answer"}
		} else {
			if s.archived != m.ArchivedAt || m.Position == "" {
				m.ArchivedAt, m.Position = s.archived, s.position
			}
			s.written = s.position != m.Position
			found = problems(s, *m, limitsFor(b))
			m.FailedCount, m.StatsReset = s.failedCount, s.statsReset
			if newest := s.newest(); newest.After(m.LastGood) {
				m.LastGood = newest.UTC()
			}
		}
		if needsFull {
			found["backup_fresh"] = strings.TrimPrefix(found["backup_fresh"]+"; changes were lost while a backup place was away, a new full backup is needed", "; ")
		}
		report = buildState(*m, found, time.Now())
	})
	if err != nil {
		return err
	}
	return writeState(filepath.Join(stateDir, "state.json"), report, 0o644)
}

// state is /var/lib/paperboat/backup/state.json. It holds no secrets, host or bucket names, or tool output.
type state struct {
	CheckedAt  string            `json:"checked_at"`
	LastGoodAt string            `json:"last_good_at,omitempty"`
	FailedAt   string            `json:"failed_at,omitempty"`
	Message    string            `json:"message"`
	Problems   map[string]string `json:"problems"`
}

func buildState(m memory, found map[string]string, now time.Time) state {
	stamp := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	}
	var last failure
	for _, f := range m.Failures {
		if f.At.After(last.At) {
			last = f
		}
	}
	return state{CheckedAt: stamp(now), LastGoodAt: stamp(m.LastGood), FailedAt: stamp(last.At), Message: last.Message, Problems: found}
}

// newestDrop is the time of the last line in which pgBackRest says it dropped WAL because the queue was full
// (archive-push-queue-max; command/archive/push/push.c: PostgreSQL is told the file is archived, so only this log knows).
func newestDrop(path string) string {
	data, _ := readEnd(path, logWindow)
	return dropTime(string(data))
}

// readEnd reads at most the last n bytes of a file.
func readEnd(path string, n int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > n {
		if _, err := file.Seek(-n, io.SeekEnd); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(file, n))
}

func dropTime(log string) string {
	newest := ""
	for _, line := range strings.Split(log, "\n") {
		if len(line) > 23 && strings.Contains(line, "dropped WAL file") {
			if at := line[:23]; at > newest {
				if _, err := time.Parse("2006-01-02 15:04:05.000", at); err == nil {
					newest = at
				}
			}
		}
	}
	return newest
}

func lockState(name string, wait bool) (func(), error) {
	if err := ensureDir(stateDir, 0o755, os.Geteuid(), os.Getegid()); err != nil {
		return nil, err
	}
	return lockFile(filepath.Join(stateDir, name), wait)
}

func readJSON(path string, into any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, into)
}

func writeState(path string, value any, mode os.FileMode) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := ensureDir(filepath.Dir(path), 0o755, os.Geteuid(), os.Getegid()); err != nil {
		return err
	}
	_, err = writeFile(path, data, mode, os.Geteuid(), os.Getegid())
	return err
}
