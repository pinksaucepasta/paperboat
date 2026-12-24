package database

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/steps"
)

// pgBackRest does the backups: a weekly full one, differential ones between, and all changes since the oldest one kept. This file is how
// it is configured and called; restorer.go is the way back, trial.go proves on a schedule that it works.

const backupLog = "/var/log/pgbackrest/paperboat-backup.log"

// issuerEpoch is run on every restored database before a server opens it.
//
//go:embed issuer_epoch.sql
var issuerEpoch string

// pgBackRest runs one command on the backups of our database and copies what it says to out.
func pgBackRest(ctx context.Context, out io.Writer, limit time.Duration, idle bool, args ...string) (string, error) {
	bounded, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return run(bounded, command{user: "postgres", idle: idle, log: out}, "pgbackrest", append([]string{"--stanza=paperboat"}, args...)...)
}

// listBackups is what the places hold, as JSON.
func listBackups(ctx context.Context) (string, error) {
	return pgBackRest(ctx, nil, 2*time.Minute, false, "--log-level-console=error", "info", "--output=json")
}

// backrestConfig is pgBackRest's configuration for b. It also writes the key files that it names.
func (b Backups) backrestConfig(keys MachineKeys) (string, error) {
	if len(b.Places) == 0 || len(b.Places) > 2 {
		return "", errors.New("there is no backup place")
	}
	port, err := clusterPort()
	if err != nil {
		return "", err
	}
	if port == 0 {
		return "", errors.New("the database of this machine is not installed")
	}
	queue, err := queueMax()
	if err != nil {
		return "", err
	}
	var out strings.Builder
	out.WriteString("[global]\n")
	for i, p := range b.Places {
		lines, err := p.options(i + 1)
		if err != nil {
			return "", err
		}
		out.WriteString(lines)
		// All changes since the oldest full backup kept: any second of the last KeepDays days.
		for _, line := range []string{"retention-full-type=time", "retention-full=" + strconv.Itoa(b.KeepDays),
			"cipher-type=aes-256-cbc", "cipher-pass=" + keys.BackupPassphrase} {
			fmt.Fprintf(&out, "repo%d-%s\n", i+1, line)
		}
	}
	fmt.Fprintf(&out, `archive-push-queue-max=%s
compress-type=zst
process-max=2
archive-async=y
spool-path=/var/spool/pgbackrest
log-level-console=info
log-level-file=info
start-fast=y

[paperboat]
pg1-path=%s
pg1-port=%d
`, queue, dataDir, port)
	return out.String(), nil
}

// configureBackRest puts config in place, which is enough to read a place before a restore.
func configureBackRest(config string) error {
	uid, gid, err := postgresIDs()
	if err != nil {
		return err
	}
	if err := ensureDir(pgbackrestDir, 0o750, 0, gid); err != nil {
		return err
	}
	for _, dir := range []string{"/var/spool/pgbackrest", "/var/log/pgbackrest", "/var/lib/pgbackrest"} {
		if err := ensureDir(dir, 0o750, uid, gid); err != nil {
			return err
		}
	}
	// The package's own file would be read instead of ours.
	if err := os.Rename("/etc/pgbackrest.conf", "/etc/pgbackrest.conf.pkgdefault"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err = writeFile(pgbrConf, []byte(config), 0o640, 0, gid)
	return err
}

// cronTable runs the schedule. Its times are in the machine's own time zone.
func cronTable(schedule string) string {
	table := "# Written by pbh.\nPATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n"
	for _, job := range [][2]string{{schedule, "backup auto"}, {"0 4 * * 3", "verify"}, {"0 5 1 * *", "restore-test"}, {"*/5 * * * *", "check"}} {
		table += job[0] + " root pbh database " + job[1] + " >> " + backupLog + " 2>&1\n"
	}
	return table
}

// applySetup configures the backups b, turns archiving on and writes the schedule. Running it again is safe.
func applySetup(ctx context.Context, out io.Writer, b Backups, keys MachineKeys) error {
	if err := refuseUnfinishedRestore(dataDir); err != nil {
		return err
	}
	if err := ensurePackages(ctx, out, "pgbackrest", "cron"); err != nil {
		return err
	}
	config, err := b.backrestConfig(keys)
	if err != nil {
		return err
	}
	if err := configureBackRest(config); err != nil {
		return fmt.Errorf("configure the backups: %w", err)
	}
	port, err := clusterPort()
	if err != nil {
		return err
	}
	timeout := 0
	if b.AnySecond {
		timeout = 60
	}
	if _, err := psql(ctx, port, "postgres", fmt.Sprintf("alter system set archive_mode = on;\nalter system set archive_timeout = %d;\n"+
		"alter system set archive_command = 'pgbackrest --stanza=paperboat archive-push %%p';\nselect pg_reload_conf();", timeout)); err != nil {
		return fmt.Errorf("turn archiving on: %w", err)
	}
	if !archiving(ctx, port) {
		steps.Say(out, "Restarting the database")
		if _, err := run(ctx, command{}, "pg_ctlcluster", pgVersion, pgCluster, "restart"); err != nil {
			return fmt.Errorf("restart the database: %w", err)
		}
	}
	// Refuses a place that holds another database's backups.
	if _, err := pgBackRest(ctx, out, 5*time.Minute, false, "stanza-create"); err != nil {
		return fmt.Errorf("prepare the backup place: %w", err)
	}
	if err := changesArrive(ctx, out); err != nil {
		return err
	}
	_, err = writeFile(cronFile, []byte(cronTable(b.Schedule)), 0o644, 0, 0)
	return err
}

// changesArrive proves that what the database holds now is at the places: it closes the current WAL file and waits for it.
func changesArrive(ctx context.Context, out io.Writer) error {
	if _, err := pgBackRest(ctx, out, 10*time.Minute, false, "check"); err != nil {
		return fmt.Errorf("the database's changes do not arrive at the backup place: %w", err)
	}
	return nil
}

var placePath = regexp.MustCompile(`(?m)^repo([12])-path=`)

// configuredPlaces are the numbers of the places pgBackRest is set up with now.
func configuredPlaces() ([]int, error) {
	config, err := os.ReadFile(pgbrConf)
	if err != nil {
		return nil, fmt.Errorf("backups are not set up on this machine: %w", err)
	}
	var places []int
	for _, match := range placePath.FindAllSubmatch(config, -1) {
		n, _ := strconv.Atoi(string(match[1]))
		places = append(places, n)
	}
	return places, nil
}

const (
	fullBackup = "full"
	autoBackup = "auto" // a full one when the newest is a week old, else what changed since
)

// backup makes one backup at every place, each on its own, so that one that is away does not stop the other. release is noted on it.
func backup(ctx context.Context, out io.Writer, release, kind string) error {
	if err := refuseUnfinishedRestore(dataDir); err != nil {
		return err
	}
	places, err := configuredPlaces()
	if err != nil {
		return err
	}
	var stored stanza
	if kind == autoBackup {
		stored, _ = repositories(ctx) // a place that cannot be listed gets a full one
	}
	notes := backupNotes(ctx, release)
	var failed []error
	for _, n := range places {
		how := kind
		if kind == autoBackup {
			how = nextBackup(stored.places(n)[n-1], time.Now())
		}
		args := append([]string{"--repo=" + strconv.Itoa(n), "--type=" + how}, notes...)
		if _, err := pgBackRest(ctx, out, 6*time.Hour, true, append(args, "backup")...); err != nil {
			failed = append(failed, fmt.Errorf("the backup to place %d failed: %w", n, err))
		}
	}
	if len(failed) > 0 {
		return errors.Join(failed...)
	}
	return removeExpired(dataDir, time.Now())
}

// nextBackup compares days, not hours, so that a daily schedule makes the full one on the same weekday.
func nextBackup(p placeSample, now time.Time) string {
	weekAgo := now.AddDate(0, 0, -7).Format(time.DateOnly)
	if slices.ContainsFunc(p.backups, func(c copyOf) bool { return c.full && c.start.In(now.Location()).Format(time.DateOnly) > weekAgo }) {
		return "diff"
	}
	return fullBackup
}

var noteValue = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)

// backupNotes are what a person sees in the list of backups before a restore. The processor is there because the files do not work on
// another kind, the release because the restore starts that one. What is not known is left out.
func backupNotes(ctx context.Context, release string) []string {
	count := func(what string) string {
		port, err := clusterPort()
		if err != nil {
			return ""
		}
		n, _ := psql(ctx, port, dbName, "select count(*) from "+what+";")
		return n
	}
	var args []string
	for _, note := range [][2]string{{"arch", runtime.GOARCH}, {"release", release}, {"users", count("paperboat.users")},
		{"computers", count("paperboat.user_machines where deleted_at is null and revoked_at is null")}} {
		if noteValue.MatchString(note[1]) {
			args = append(args, "--annotation="+note[0]+"="+note[1])
		}
	}
	return args
}

var errDamaged = errors.New("some files at the backup place are damaged or missing")

// verify reads back everything at every place.
func verify(ctx context.Context, out io.Writer) error {
	places, err := configuredPlaces()
	if err != nil {
		return err
	}
	var failed []error
	for _, n := range places {
		if err := verifyPlace(ctx, out, n); err != nil {
			failed = append(failed, fmt.Errorf("place %d: %w", n, err))
		}
	}
	return errors.Join(failed...)
}

func verifyPlace(ctx context.Context, out io.Writer, n int) error {
	result, err := pgBackRest(ctx, out, 6*time.Hour, true, "--repo="+strconv.Itoa(n), "verify")
	if err != nil {
		return err
	}
	return verifyResult(result)
}

// verifyResult: pgBackRest ends successfully when it finds damaged files and only says so.
func verifyResult(output string) error {
	if strings.Contains(output, "status: error") {
		return errDamaged
	}
	return nil
}

// The database that an accepted restore replaced stays for replacedKept; its name ends with when that was.
const (
	replacedKept  = 7 * 24 * time.Hour
	replacedStamp = "20060102T150405Z"
)

// removeExpired deletes the databases that accepted restores replaced long ago. It runs after a backup, so the one in use has a copy.
func removeExpired(live string, now time.Time) error {
	replaced, err := filepath.Glob(live + ".replaced-*")
	if err != nil {
		return err
	}
	for _, dir := range replaced {
		at, err := time.Parse(replacedStamp, strings.TrimPrefix(dir, live+".replaced-"))
		if err != nil || now.Sub(at) < replacedKept {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("delete the database a restore replaced: %w", err)
		}
	}
	return os.RemoveAll(live + ".given-up") // left by a return that was cut off after its last move
}
