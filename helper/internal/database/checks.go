package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// The checks of deploy/backup_check.py, for a self-hosted database, with limits that follow its schedule.
//   backup_archiver  WAL archiving fails, or nothing was archived for an hour although WAL was written (any second only)
//   backup_wal       pg_wal takes too much of its disk: a dead archive fills it and stops PostgreSQL
//   backup_fresh     a place cannot be read, or its newest backup or newest full backup is older than the schedule allows

type limits struct {
	archiveStale time.Duration // 0: not checked
	failedGrowth int64
	walFraction  float64
	backupAge    time.Duration
	fullAge      time.Duration
}

func limitsFor(b Backups) limits {
	interval := 24 * time.Hour
	if c, err := parseCron(b.Schedule); err == nil {
		interval = c.interval()
	}
	l := limits{failedGrowth: 3, walFraction: 0.20, backupAge: interval + 6*time.Hour, fullAge: max(7*24*time.Hour, interval) + 24*time.Hour}
	if interval <= time.Hour {
		l.backupAge = 3 * time.Hour
	}
	if b.AnySecond {
		l.archiveStale = time.Hour
	}
	return l
}

type copyOf struct {
	full bool
	stop time.Time
}

type placeSample struct {
	code    int // pgBackRest's status of the repository; 0 is fine
	backups []copyOf
}

type sample struct {
	now                  time.Time
	archived, lastFailed float64 // epoch seconds, 0 for never
	failedCount          int64
	statsReset           float64
	walBytes, diskBytes  uint64
	position             string // current WAL insert position
	written              bool   // WAL was written since the last file was archived
	places               []placeSample
}

func (s sample) newest() time.Time {
	var newest time.Time
	for _, p := range s.places {
		for _, c := range p.backups {
			if c.stop.After(newest) {
				newest = c.stop
			}
		}
	}
	return newest
}

func epoch(seconds float64) time.Time { return time.Unix(int64(seconds), 0).UTC() }

func age(d time.Duration) string {
	if d >= time.Hour {
		return fmt.Sprintf("%.1f h", d.Hours())
	}
	return fmt.Sprintf("%.0f min", d.Minutes())
}

// problems is {check: what is wrong} for one sample; old holds the failed count of the check before.
func problems(s sample, old memory, l limits) map[string]string {
	out := map[string]string{}
	var wrong []string
	switch {
	case s.archived == 0:
		wrong = append(wrong, "no WAL has been archived yet")
	case l.archiveStale > 0 && s.written && s.now.Sub(epoch(s.archived)) > l.archiveStale:
		wrong = append(wrong, "last WAL archived "+age(s.now.Sub(epoch(s.archived)))+" ago")
	}
	if s.lastFailed != 0 && (s.archived == 0 || s.lastFailed > s.archived) {
		wrong = append(wrong, "sending changes to the backup fails since "+epoch(s.lastFailed).Format("2006-01-02 15:04:05Z"))
	}
	if old.StatsReset == s.statsReset && s.failedCount-old.FailedCount >= l.failedGrowth {
		wrong = append(wrong, fmt.Sprintf("failures grew from %d to %d", old.FailedCount, s.failedCount))
	}
	if len(wrong) > 0 {
		out["backup_archiver"] = strings.Join(wrong, "; ")
	}
	if s.diskBytes > 0 && float64(s.walBytes) > l.walFraction*float64(s.diskBytes) {
		out["backup_wal"] = fmt.Sprintf("pg_wal is %.1f GiB, %.0f%% of its disk", float64(s.walBytes)/(1<<30), 100*float64(s.walBytes)/float64(s.diskBytes))
	}
	var fresh []string
	for i, p := range s.places {
		name := ""
		if len(s.places) == 2 {
			name = []string{"first place: ", "second place: "}[i]
		}
		for _, text := range stale(p, s.now, l) {
			fresh = append(fresh, name+text)
		}
	}
	if len(fresh) > 0 {
		out["backup_fresh"] = strings.Join(fresh, "; ")
	}
	return out
}

func stale(p placeSample, now time.Time, l limits) []string {
	switch {
	// 1 to 3: nothing stored yet (missing path, no valid backups, missing data).
	case p.code >= 1 && p.code <= 3, p.code == 0 && len(p.backups) == 0:
		return []string{"there is no backup yet"}
	case p.code != 0:
		return []string{"the backup place cannot be reached or read"}
	}
	var newest, full time.Time
	for _, c := range p.backups {
		if c.stop.After(newest) {
			newest = c.stop
		}
		if c.full && c.stop.After(full) {
			full = c.stop
		}
	}
	var out []string
	if now.Sub(newest) > l.backupAge {
		out = append(out, "the newest backup is "+age(now.Sub(newest))+" old")
	}
	if full.IsZero() {
		out = append(out, "there is no full backup")
	} else if now.Sub(full) > l.fullAge {
		out = append(out, "the newest full backup is "+age(now.Sub(full))+" old")
	}
	return out
}

// stanza is what `pgbackrest info --output=json` says about one stanza.
type stanza struct {
	Name   string `json:"name"`
	Status struct {
		Code int `json:"code"`
	} `json:"status"`
	Repo []struct {
		Key    int `json:"key"`
		Status struct {
			Code int `json:"code"`
		} `json:"status"`
	} `json:"repo"`
	Backup []struct {
		Type      string `json:"type"`
		Timestamp struct {
			Stop int64 `json:"stop"`
		} `json:"timestamp"`
		Database struct {
			RepoKey int `json:"repo-key"`
		} `json:"database"`
	} `json:"backup"`
}

// places sorts what one stanza holds by repository; a repository it says nothing about cannot be read.
func (s stanza) places(n int) []placeSample {
	out := make([]placeSample, n)
	for i := range out {
		out[i].code = 99
		if s.Status.Code != 0 {
			out[i].code = s.Status.Code
		}
		for _, r := range s.Repo {
			if r.Key == i+1 {
				out[i].code = r.Status.Code
			}
		}
		for _, b := range s.Backup {
			if b.Database.RepoKey == i+1 {
				out[i].backups = append(out[i].backups, copyOf{full: b.Type == "full", stop: time.Unix(b.Timestamp.Stop, 0).UTC()})
			}
		}
	}
	return out
}

func parseInfo(output string) (stanza, error) {
	var all []stanza
	if err := json.Unmarshal([]byte(output), &all); err != nil {
		return stanza{}, errors.New("pgBackRest did not list the backups")
	}
	for _, s := range all {
		if s.Name == "paperboat" {
			return s, nil
		}
	}
	return stanza{}, errors.New("pgBackRest does not know the database")
}

func repositories(ctx context.Context, out io.Writer, release string) (stanza, error) {
	bounded, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	output, err := runScript(bounded, out, "", release, "info")
	if err != nil {
		return stanza{}, err
	}
	return parseInfo(output)
}

const archiverQuery = `select json_build_object('failed_count', failed_count,
 'last_failed', coalesce(extract(epoch from last_failed_time), 0), 'last_archived', coalesce(extract(epoch from last_archived_time), 0),
 'stats_reset', coalesce(extract(epoch from stats_reset), 0), 'data_dir', current_setting('data_directory'),
 'wal_bytes', (select coalesce(sum(size), 0) from pg_ls_waldir()), 'position', pg_current_wal_insert_lsn()::text) from pg_stat_archiver;`

// takeSample reads the numbers from the database and the places. An error means the database does not answer; places
// that cannot be listed are part of the sample.
func takeSample(ctx context.Context, out io.Writer, release string, places int) (sample, error) {
	port, err := clusterPort()
	if err != nil {
		return sample{}, err
	}
	answer, err := psql(ctx, port, "postgres", archiverQuery)
	if err != nil {
		return sample{}, err
	}
	var row struct {
		FailedCount  int64   `json:"failed_count"`
		LastFailed   float64 `json:"last_failed"`
		LastArchived float64 `json:"last_archived"`
		StatsReset   float64 `json:"stats_reset"`
		DataDir      string  `json:"data_dir"`
		WalBytes     uint64  `json:"wal_bytes"`
		Position     string  `json:"position"`
	}
	if err := json.Unmarshal([]byte(answer), &row); err != nil {
		return sample{}, errors.New("the database gave an unexpected answer")
	}
	total, _, err := diskSize(row.DataDir)
	if err != nil {
		total = 0 // unknown size: pg_wal has nothing to be compared with
	}
	info, err := repositories(ctx, out, release)
	if err != nil {
		info = stanza{}
	}
	return sample{now: time.Now(), archived: row.LastArchived, lastFailed: row.LastFailed, failedCount: row.FailedCount,
		statsReset: row.StatsReset, walBytes: row.WalBytes, diskBytes: total, position: row.Position, places: info.places(places)}, nil
}
