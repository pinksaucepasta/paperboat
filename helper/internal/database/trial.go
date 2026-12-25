package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// The restore test: a copy of the database is brought back beside the one in use, started where nobody can reach it, looked at and deleted.
// Nothing leaves the machine, and the database in use is not touched.

const trialPort = 5499

// contents is how much a database holds.
type contents struct {
	Tables    int64 `json:"tables"`
	Migration int64 `json:"migration"`
	Users     int64 `json:"users"`
}

func (c contents) String() string {
	return fmt.Sprintf("%d tables, migration %d, %d users", c.Tables, c.Migration, c.Users)
}

func readContents(ctx context.Context, query func(context.Context, string, string) (string, error)) (contents, error) {
	var c contents
	answer, err := query(ctx, dbName, `select json_build_object('tables', (select count(*) from information_schema.tables where table_schema = 'paperboat'),
 'migration', (select max(version_id) from paperboat.goose_db_version where is_applied), 'users', (select count(*) from paperboat.users));`)
	if err == nil {
		err = json.Unmarshal([]byte(answer), &c)
	}
	if err != nil {
		return c, fmt.Errorf("read what the database holds: %w", err)
	}
	return c, nil
}

// matches: users who came or went between the two looks may differ. A lost chain of backups differs by far more.
func (c contents) matches(live contents) error {
	difference := max(c.Users-live.Users, live.Users-c.Users)
	if c.Tables != live.Tables || c.Migration != live.Migration || live.Users == 0 || difference > live.Users/100+10 {
		return fmt.Errorf("the restored copy has %s, the database %s", c, live)
	}
	return nil
}

// trialCopy is the server on the trial. It listens on a socket in its own folder only.
type trialCopy struct{ dir string }

func (c trialCopy) running(ctx context.Context) (bool, error) { return serverRuns(ctx, c.dir) }

func (c trialCopy) query(ctx context.Context, database, sql string) (string, error) {
	return psqlAt(ctx, c.dir, trialPort, database, sql)
}

// clear also takes away what a test that was cut off left behind, server and all.
func (c trialCopy) clear(ctx context.Context) error {
	if exists(filepath.Join(c.dir, "postmaster.pid")) {
		if up, err := c.running(ctx); err != nil {
			return err
		} else if up {
			if _, err := run(ctx, command{user: "postgres"}, pgBin+"/pg_ctl", "-D", c.dir, "stop", "-m", "immediate"); err != nil {
				return fmt.Errorf("stop the copy: %w", err)
			}
		}
	}
	return os.RemoveAll(c.dir)
}

// testRestore restores to at and returns what the copy holds. With zero it restores to now, and the copy must match the database.
func testRestore(ctx context.Context, out io.Writer, at time.Time) (got contents, err error) {
	if err := refuseUnfinishedRestore(dataDir); err != nil {
		return got, err
	}
	unlock, err := lockFile("/var/lib/postgresql/restoretest.lock", false)
	if err != nil {
		return got, fmt.Errorf("another restore test is running: %w", err)
	}
	defer unlock()
	port, err := clusterPort()
	if err != nil {
		return got, err
	}
	live := thisMachine{port}
	trial := trialCopy{"/var/lib/postgresql/restoretest"}
	if err := trial.clear(ctx); err != nil {
		return got, err
	}
	defer func() {
		if text := lastLines(filepath.Join(trial.dir, "server.log"), 30); err != nil && text != "" {
			fmt.Fprintln(out, text)
		}
		err = errors.Join(err, trial.clear(context.WithoutCancel(ctx)))
	}()
	if err := roomForTrial(dataDir); err != nil {
		return got, err
	}
	compare := at.IsZero()
	var expected contents
	if compare {
		if expected, err = readContents(ctx, live.query); err != nil {
			return got, err
		}
		if at, err = databaseTime(ctx, live); err != nil {
			return got, err
		}
	}
	if err := commitNow(ctx, live.query); err != nil {
		return got, err
	}
	if err := changesArrive(ctx, out); err != nil {
		return got, err
	}
	if err := trial.fill(ctx, out, at); err != nil {
		return got, err
	}
	if got, err = readContents(ctx, trial.query); err != nil {
		return got, err
	}
	fmt.Fprintf(out, "Restore test: %s UTC holds %s.\n", at.UTC().Format(time.DateTime), got)
	if _, err := trial.query(ctx, dbName, issuerEpoch); err != nil { // the step a real restore runs fits this schema
		return got, fmt.Errorf("raise the counters that computers compare: %w", err)
	}
	if compare {
		if err := got.matches(expected); err != nil {
			return got, err
		}
		fmt.Fprintln(out, "Restore test passed.")
	}
	return got, nil
}

func databaseTime(ctx context.Context, live thisMachine) (time.Time, error) {
	answer, err := live.query(ctx, dbName, "select to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD HH24:MI:SS.US');")
	if err != nil {
		return time.Time{}, fmt.Errorf("ask the database for the time: %w", err)
	}
	return time.Parse("2006-01-02 15:04:05.000000", answer)
}

// fill brings the state at at into the copy's folder and starts a server on it.
func (c trialCopy) fill(ctx context.Context, out io.Writer, at time.Time) error {
	uid, gid, err := postgresIDs()
	if err != nil {
		return err
	}
	if err := ensureDir(c.dir, 0o700, uid, gid); err != nil {
		return err
	}
	args := append([]string{"--pg1-path=" + c.dir}, targetTime(at)...)
	if _, err := pgBackRest(ctx, out, 4*time.Hour, true, append(args, "--archive-mode=off", "restore")...); err != nil {
		return err
	}
	// Debian keeps the configuration in /etc, so the copy has none. The last word is postgresql.auto.conf's.
	if _, err := writeFile(filepath.Join(c.dir, "postgresql.conf"), nil, 0o600, uid, gid); err != nil {
		return err
	}
	if err := appendLine(filepath.Join(c.dir, "postgresql.auto.conf"), fmt.Sprintf(`port = %d
listen_addresses = ''
unix_socket_directories = '%s'
archive_mode = 'off'
hot_standby = 'off'
hba_file = '%s/pg_hba.conf'
ident_file = '%s/pg_ident.conf'`, trialPort, c.dir, etcDir, etcDir)); err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, 4*time.Hour)
	defer cancel()
	if _, err := run(bounded, command{user: "postgres", idle: true}, pgBin+"/pg_ctl", "-D", c.dir, "-l", filepath.Join(c.dir, "server.log"),
		"-w", "-t", "14000", "start"); err != nil {
		return fmt.Errorf("start the restored copy: %w", err)
	}
	return ready(ctx, time.Second, c)
}

// roomForTrial: the database in use keeps room to grow, so the copy may take only what is free above 15 % of the disk, or 4 GiB.
func roomForTrial(data string) error {
	used, err := diskUsage(data)
	if err != nil {
		return fmt.Errorf("measure the database: %w", err)
	}
	total, free, err := diskSize(data)
	if err != nil {
		return err
	}
	if need := used + max(total*15/100, 4<<30); free <= need {
		return fmt.Errorf("not enough disk for a restore test: %s free, needs %s", gib(free), gib(need))
	}
	return nil
}

// diskUsage is the space the files below path take. Files that go meanwhile do not count.
func diskUsage(path string) (uint64, error) {
	var used uint64
	err := filepath.WalkDir(path, func(at string, entry fs.DirEntry, err error) error {
		if err != nil {
			if at != path && errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			used += uint64(st.Blocks) * 512
		}
		return nil
	})
	return used, err
}
