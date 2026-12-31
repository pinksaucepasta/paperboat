package database

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A restore takes the place of the database of this machine in two steps. begin moves the data folder aside, whole, and brings another
// state into its place; then accept goes on with that one, or undo returns. Until accept, the folder aside is what counts: nothing deletes
// it, and every failure, signal or restart of the machine leads back to it. The folders beside the data folder say how far a restore got:
//
//	.before-restore  the database from before, while a restore waits for accept or undo
//	.given-up        a restored copy on its way out
//	.accepting       accept began and has not finished
//	.replaced-TIME   the database from before an accepted restore, kept for a week

var (
	ErrRestoreUnfinished   = errors.New("finish or undo the restore first")
	ErrNoUnfinishedRestore = errors.New("there is no unfinished restore")
	ErrRestoreRunning      = errors.New("another restore is running")
	ErrDatabaseInUse       = errors.New("the database is in use: stop every server first")
	ErrDatabaseNotEmpty    = errors.New("the database here is not empty, so nothing was changed. Restore onto an empty machine")
	// ErrNotSetAside: the database could not be stopped or moved, and is where and as it was.
	ErrNotSetAside = errors.New("the database that is here could not be moved aside. Nothing was changed")
	// ErrNothingAside: there is no complete database to return to, so the one in use stays.
	ErrNothingAside = errors.New("there is no complete database from before the restore. Nothing was deleted")
	errStopped      = errors.New("the restored database stopped before it was ready")
)

// machine is what a restore does to the computer it runs on. The tests have one that fails at any chosen step.
type machine interface {
	running(ctx context.Context) (bool, error)
	start(ctx context.Context) error
	stop(ctx context.Context, now bool) error // now: without waiting for a checkpoint
	query(ctx context.Context, database, sql string) (string, error)
	backRest(ctx context.Context, out io.Writer, limit time.Duration, args ...string) error
	makeData(path string) error // an empty data folder
	rename(from, to string) error
	remove(path string) error
	mountPoint(path string) (bool, error)
	space(path string) (used, free uint64, err error)
}

type restorer struct {
	on    machine
	live  string // the data folder
	lock  string
	log   string // PostgreSQL's
	out   io.Writer
	pause time.Duration // between two looks at a database that is replaying
}

func newRestorer(out io.Writer) (*restorer, error) {
	port, err := clusterPort()
	if err != nil {
		return nil, err
	}
	if port == 0 {
		return nil, errors.New("the database of this machine is not installed")
	}
	return &restorer{on: thisMachine{port}, live: dataDir, lock: "/run/lock/paperboat-restore.lock", out: out, pause: 2 * time.Second,
		log: "/var/log/postgresql/postgresql-" + pgVersion + "-" + pgCluster + ".log"}, nil
}

func (r *restorer) aside() string     { return r.live + ".before-restore" }
func (r *restorer) givenUp() string   { return r.live + ".given-up" }
func (r *restorer) accepting() string { return r.live + ".accepting" }

// wasEmpty is a file in the folder aside: that database held nothing, so nobody needs it for a week.
const wasEmpty = "paperboat-was-empty"

func (r *restorer) claim() (func(), error) {
	unlock, err := lockFile(r.lock, false)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, ErrRestoreRunning
	}
	return unlock, err
}

// complete: a whole database is at path. A rename moves all of it or nothing.
func complete(path string) bool {
	for _, name := range []string{"PG_VERSION", "global/pg_control"} {
		if info, err := os.Stat(filepath.Join(path, name)); err != nil || info.Size() == 0 {
			return false
		}
	}
	return true
}

// begin brings the state at (zero: the newest) into the place of the database. With ontoEmpty, what is there
// must be the empty database of a new machine.
func (r *restorer) begin(ctx context.Context, ontoEmpty bool, at time.Time) error {
	unlock, err := r.claim()
	if err != nil {
		return err
	}
	defer unlock()
	if err := refuseUnfinishedRestore(r.live); err != nil {
		return err
	}
	if mounted, err := r.on.mountPoint(r.live); err != nil {
		return err
	} else if mounted {
		return fmt.Errorf("%s is a disk of its own, so the database there cannot be kept aside. Mount the disk one folder higher", r.live)
	}
	if ontoEmpty {
		err = r.mustBeEmpty(ctx)
	} else {
		err = r.prepare(ctx)
	}
	if err != nil {
		return err
	}
	if err := r.setAside(ctx); err != nil {
		return err
	}
	if err := r.bringBack(ctx, ontoEmpty, at); err != nil {
		r.showLog()
		fmt.Fprintln(r.out, "The restore failed. Returning to the database that was here ...")
		if backErr := r.putBack(context.WithoutCancel(ctx)); backErr != nil {
			return errors.Join(fmt.Errorf("the restore failed: %w", err), backErr)
		}
		return fmt.Errorf("the restore failed, and the database that was here is back: %w", err)
	}
	return nil
}

// mustBeEmpty: a restore on a new machine never replaces data. What cannot be looked at counts as data.
func (r *restorer) mustBeEmpty(ctx context.Context) error {
	up, err := r.on.running(ctx)
	if err == nil && !up {
		err = r.on.start(ctx)
	}
	if err != nil {
		return fmt.Errorf("the database that is here cannot be looked into, so it is not replaced: %w", err)
	}
	if err := r.noClients(ctx); err != nil {
		return err
	}
	databases, err := r.on.query(ctx, "postgres", "select datname from pg_database where datname <> 'template0' order by 1;")
	if err != nil {
		return fmt.Errorf("list the databases that are here: %w", err)
	}
	for _, name := range strings.Split(databases, "\n") {
		if !slices.Contains([]string{"postgres", "template1", dbName}, name) {
			return fmt.Errorf("%w (it has a database %q)", ErrDatabaseNotEmpty, name)
		}
		n, err := r.on.query(ctx, name, `select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace
 where n.nspname !~ '^pg_' and n.nspname <> 'information_schema';`)
		if err != nil {
			return fmt.Errorf("look into the database %q: %w", name, err)
		}
		if n != "0" {
			return fmt.Errorf("%w (%s objects in %q)", ErrDatabaseNotEmpty, n, name)
		}
	}
	return nil
}

// prepare makes sure that the present state stays on the disk beside the restored one, and that all of it is at the backup places too.
func (r *restorer) prepare(ctx context.Context) error {
	used, free, err := r.on.space(r.live)
	if err != nil {
		return fmt.Errorf("measure the database: %w", err)
	}
	if need := used + used/10 + 1<<30; free <= need {
		return fmt.Errorf("not enough disk to keep the present database beside the restored one: %s free, needs %s", gib(free), gib(need))
	}
	up, err := r.on.running(ctx)
	if err != nil || !up {
		return err // stopped by a person who restores without what is in it
	}
	if err := r.noClients(ctx); err != nil {
		return err
	}
	if err := commitNow(ctx, r.on.query); err != nil {
		return err
	}
	if err := r.on.backRest(ctx, r.out, 10*time.Minute, "check"); err != nil {
		return fmt.Errorf("the newest changes do not arrive at the backup place, so a restore could lose them: %w", err)
	}
	return nil
}

// noClients: the error tracker does not count. It may run on another machine, loses nothing of Paperboat and connects again by itself.
func (r *restorer) noClients(ctx context.Context) error {
	n, err := r.on.query(ctx, "postgres", "select count(*) from pg_stat_activity where backend_type = 'client backend' and pid <> pg_backend_pid() and usename <> '"+trackerDB+"';")
	if err != nil {
		return fmt.Errorf("count the connections to the database: %w", err)
	}
	if n != "0" {
		return fmt.Errorf("%w (%s connections)", ErrDatabaseInUse, n)
	}
	return nil
}

// commitNow makes a commit after any moment before now: a replay to such a moment stops only when it sees a later commit.
func commitNow(ctx context.Context, query func(context.Context, string, string) (string, error)) error {
	if _, err := query(ctx, dbName, "select pg_current_xact_id();"); err != nil {
		return fmt.Errorf("write to the database: %w", err)
	}
	return nil
}

// setAside stops the database and moves it beside its place. When it fails, the database is where it was, and started again. What counts
// is where the database is, not what stop and rename answered.
func (r *restorer) setAside(ctx context.Context) error {
	always := context.WithoutCancel(ctx)
	up, err := r.on.running(always)
	if err == nil && up {
		if stopErr := r.on.stop(ctx, false); stopErr != nil {
			err = fmt.Errorf("stop the database: %w", stopErr)
		}
		var lookErr error
		if up, lookErr = r.on.running(always); lookErr != nil {
			up, err = true, errors.Join(err, lookErr)
		}
	}
	if err == nil && !up {
		err = ctx.Err()
	}
	if err == nil && !up {
		err = r.on.rename(r.live, r.aside())
	}
	if complete(r.aside()) {
		return nil
	}
	if up, lookErr := r.on.running(always); lookErr != nil || !up {
		if startErr := r.on.start(always); startErr != nil {
			err = errors.Join(err, fmt.Errorf("start the database again: %w", startErr))
		}
	}
	return errors.Join(ErrNotSetAside, err)
}

// bringBack fills the empty place from the backups and replays to at. Archiving stays off until accept: a restored database that is given
// up must not leave a newer timeline at the backup places, which every later restore would follow instead of the real one.
func (r *restorer) bringBack(ctx context.Context, empty bool, at time.Time) error {
	marker := filepath.Join(r.aside(), wasEmpty)
	if err := r.on.remove(marker); err != nil {
		return err
	}
	if empty {
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			return err
		}
	}
	if err := r.on.makeData(r.live); err != nil {
		return fmt.Errorf("make the data folder: %w", err)
	}
	args := []string{"--archive-mode=off", "restore"}
	what := "the newest state"
	if !at.IsZero() {
		args = append(targetTime(at), args...)
		what = "the state of " + at.UTC().Format(time.DateTime) + " UTC"
	}
	fmt.Fprintf(r.out, "Bringing back %s ...\n", what)
	if err := r.on.backRest(ctx, r.out, 4*time.Hour, args...); err != nil {
		return err
	}
	// Off during the replay: with it on, PostgreSQL refuses settings lower than those of the machine that made the backup.
	if err := appendLine(filepath.Join(r.live, "postgresql.auto.conf"), "hot_standby = 'off'"); err != nil {
		return err
	}
	startErr := r.on.start(ctx) // a long replay outlasts its wait; ready watches it to the end
	if err := ready(ctx, r.pause, r.on); err != nil {
		return errors.Join(err, startErr)
	}
	if _, err := r.on.query(ctx, dbName, issuerEpoch); err != nil {
		return fmt.Errorf("raise the counters that computers compare: %w", err)
	}
	holds, err := readContents(ctx, r.on.query)
	if err != nil {
		return err
	}
	fmt.Fprintf(r.out, "Brought back %s.\n", holds)
	return nil
}

// targetTime are pgBackRest's options for a replay that ends at a moment.
func targetTime(at time.Time) []string {
	return []string{"--type=time", "--target=" + at.UTC().Format("2006-01-02 15:04:05.000000") + "+00", "--target-action=promote"}
}

func appendLine(path, line string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = file.WriteString(line + "\n")
	return errors.Join(err, file.Close())
}

// ready waits until a restored database has replayed all it should and takes changes.
func ready(ctx context.Context, pause time.Duration, on interface {
	running(context.Context) (bool, error)
	query(context.Context, string, string) (string, error)
}) error {
	bounded, cancel := context.WithTimeout(ctx, 4*time.Hour)
	defer cancel()
	for {
		// It takes no connection while it replays, so an error here only means not yet.
		if replaying, err := on.query(bounded, dbName, "select pg_is_in_recovery();"); err == nil && replaying == "f" {
			return nil
		}
		if up, err := on.running(bounded); err != nil {
			return err
		} else if !up {
			return errStopped
		}
		select {
		case <-bounded.Done():
			return fmt.Errorf("the restored database did not get ready: %w", bounded.Err())
		case <-time.After(pause):
		}
	}
}

// putBack returns to the database from before. The restored copy goes: it is at the backup places, and nobody was told that anything written
// to it is kept. It is deleted last, when the other one is in its place. Run again after any interruption, it goes on where it stopped.
func (r *restorer) putBack(ctx context.Context) error {
	if !complete(r.aside()) {
		return fmt.Errorf("%w (%s)", ErrNothingAside, r.aside())
	}
	untouched := func(err error) error {
		return fmt.Errorf("the database from before the restore is untouched in %s, but not back in its place: %w", r.aside(), err)
	}
	up, err := r.on.running(ctx)
	if err == nil && up {
		stopErr := r.on.stop(ctx, true)
		if up, err = r.on.running(ctx); err == nil && up {
			err = errors.Join(errors.New("the restored database did not stop"), stopErr)
		}
	}
	if err != nil {
		return untouched(err)
	}
	if exists(r.live) {
		if err := r.on.remove(r.givenUp()); err != nil {
			return untouched(err)
		}
		if err := r.on.rename(r.live, r.givenUp()); err != nil && exists(r.live) {
			return untouched(err)
		}
	}
	if err := r.on.rename(r.aside(), r.live); err != nil && !complete(r.live) {
		return untouched(err)
	}
	// It is back. What is left must not keep it from starting.
	startErr := r.on.start(ctx)
	if startErr != nil {
		startErr = fmt.Errorf("the database from before the restore is back in its place, but does not start: %w", startErr)
	}
	return errors.Join(startErr, r.on.remove(filepath.Join(r.live, wasEmpty)), r.on.remove(r.givenUp()), r.on.remove(r.accepting()))
}

func (r *restorer) undo(ctx context.Context) error {
	unlock, err := r.claim()
	if err != nil {
		return err
	}
	defer unlock()
	if !exists(r.aside()) {
		return ErrNoUnfinishedRestore
	}
	if err := r.putBack(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	fmt.Fprintln(r.out, "The database from before the restore is back.")
	return nil
}

// accept goes on with the restored database. From the rename on there is no way back: once it archives, its timeline is at the backup
// places. Accept that stopped after that is run again and goes on.
func (r *restorer) accept(ctx context.Context) error {
	unlock, err := r.claim()
	if err != nil {
		return err
	}
	defer unlock()
	if exists(r.aside()) {
		if replaying, err := r.on.query(ctx, dbName, "select pg_is_in_recovery();"); err != nil || replaying != "f" {
			return errors.Join(errors.New("the restored database is not ready"), err)
		}
		if err := os.WriteFile(r.accepting(), nil, 0o600); err != nil {
			return err
		}
		if err := r.on.rename(r.aside(), r.live+".replaced-"+time.Now().UTC().Format(replacedStamp)); err != nil && exists(r.aside()) {
			return fmt.Errorf("keep the database from before: %w", err)
		}
	} else if !exists(r.accepting()) {
		return ErrNoUnfinishedRestore
	}
	if err := r.goOn(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("the restored database is in use now, but its backups do not run yet; try again: %w", err)
	}
	return nil
}

// goOn turns archiving on again. Every step may have been done before.
func (r *restorer) goOn(ctx context.Context) error {
	up, err := r.on.running(ctx)
	if err == nil && !up {
		err = r.on.start(ctx)
	}
	if err != nil {
		return err
	}
	if _, err := r.on.query(ctx, "postgres", "alter system set archive_mode = on;\nalter system reset hot_standby;"); err != nil {
		return err
	}
	if err := errors.Join(r.on.stop(ctx, false), r.on.start(ctx)); err != nil {
		return fmt.Errorf("restart the database: %w", err)
	}
	// Written while archiving was off, so PostgreSQL does not send it. Without it, no restore finds the way from an older backup to
	// this timeline.
	history, err := filepath.Glob(filepath.Join(r.live, "pg_wal", "*.history"))
	if err != nil {
		return err
	}
	if len(history) > 0 {
		if err := r.on.backRest(ctx, r.out, 5*time.Minute, "--no-archive-async", "archive-push", slices.Max(history)); err != nil {
			return fmt.Errorf("send the history of the database: %w", err)
		}
	}
	if err := r.on.backRest(ctx, r.out, 10*time.Minute, "check"); err != nil {
		return err
	}
	replaced, err := filepath.Glob(r.live + ".replaced-*")
	if err != nil {
		return err
	}
	for _, dir := range replaced {
		if exists(filepath.Join(dir, wasEmpty)) {
			if err := r.on.remove(dir); err != nil {
				return err
			}
		}
	}
	return r.on.remove(r.accepting())
}

// showLog copies the end of PostgreSQL's log, which says why it did not start or replay.
func (r *restorer) showLog() {
	if text := lastLines(r.log, 30); text != "" {
		fmt.Fprintln(r.out, text)
	}
}

func lastLines(path string, n int) string {
	data, err := readEnd(path, logWindow)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// thisMachine is the real one: the cluster of this package.
type thisMachine struct{ port int }

func (m thisMachine) cluster(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	_, err := run(ctx, command{}, "pg_ctlcluster", append([]string{pgVersion, pgCluster}, args...)...)
	return err
}

func (m thisMachine) running(ctx context.Context) (bool, error) { return serverRuns(ctx, dataDir) }

// serverRuns: a PostgreSQL server works on the data folder data.
func serverRuns(ctx context.Context, data string) (bool, error) {
	_, err := run(ctx, command{user: "postgres"}, pgBin+"/pg_ctl", "-D", data, "status")
	var status *commandError
	// 3: no server runs. 4: there is no data folder.
	if errors.As(err, &status) && (status.code == 3 || status.code == 4) {
		return false, nil
	}
	return err == nil, err
}

func (m thisMachine) start(ctx context.Context) error {
	return m.cluster(ctx, "start")
}

func (m thisMachine) stop(ctx context.Context, now bool) error {
	if now {
		return m.cluster(ctx, "stop", "-m", "immediate")
	}
	return m.cluster(ctx, "stop")
}

func (m thisMachine) query(ctx context.Context, database, sql string) (string, error) {
	return psql(ctx, m.port, database, sql)
}

func (m thisMachine) backRest(ctx context.Context, out io.Writer, limit time.Duration, args ...string) error {
	_, err := pgBackRest(ctx, out, limit, false, args...)
	return err
}

func (m thisMachine) makeData(path string) error {
	uid, gid, err := postgresIDs()
	if err != nil {
		return err
	}
	return ensureDir(path, 0o700, uid, gid)
}

// rename is on the disk when it returns: what is deleted after it must not come back without it after a power cut.
func (m thisMachine) rename(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(to))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (m thisMachine) remove(path string) error { return os.RemoveAll(path) }

func (m thisMachine) mountPoint(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	above, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		return false, err
	}
	at, ok := info.Sys().(*syscall.Stat_t)
	parent, ok2 := above.Sys().(*syscall.Stat_t)
	// A link would be moved without what it points to.
	return !info.IsDir() || !ok || !ok2 || at.Dev != parent.Dev, nil
}

func (m thisMachine) space(path string) (uint64, uint64, error) {
	used, err := diskUsage(path)
	if err != nil {
		return 0, 0, err
	}
	_, free, err := diskSize(path)
	return used, free, err
}

func gib(bytes uint64) string {
	return strconv.FormatFloat(float64(bytes)/(1<<30), 'f', 1, 64) + " GiB"
}
