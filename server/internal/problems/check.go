package problems

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

const (
	keepEnded = 7 * 24 * time.Hour
	keepDays  = 8
	mailLines = 50
)

const problemColumns = `problem_id,key,source,title,detail,level,since,ended_at,muted_until,shown,mailed`

func scanProblem(row pgx.CollectableRow) (Problem, error) {
	var p Problem
	return p, row.Scan(&p.ID, &p.Key, &p.Source, &p.Title, &p.Detail, &p.Level, &p.Since, &p.Ended, &p.MutedUntil, &p.Shown, &p.Mailed)
}

// marks is what one check leaves for the next.
type marks struct {
	mailedNow time.Time
	morning   string
	disks     map[string]map[string]int
}

func readMarks(ctx context.Context, tx *db.Tx) (marks, error) {
	m := marks{disks: map[string]map[string]int{}}
	var mailed, morning *time.Time
	var disks []byte
	err := tx.QueryRow(ctx, `SELECT mailed_now_at,mailed_morning,disks FROM paperboat.installation_health`).Scan(&mailed, &morning, &disks)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, nil
	}
	if err != nil {
		return m, fmt.Errorf("read the last check: %w", err)
	}
	if mailed != nil {
		m.mailedNow = *mailed
	}
	if morning != nil {
		m.morning = morning.Format(time.DateOnly)
	}
	if err = json.Unmarshal(disks, &m.disks); err != nil {
		return m, fmt.Errorf("read the last check: %w", err)
	}
	return m, nil
}

// keepDisk keeps one percentage a day for every disk that is heard of, for eight days.
func keepDisk(disks map[string]map[string]int, w World) {
	today := w.Now.Format(time.DateOnly)
	for _, m := range w.Machines {
		if w.Now.Sub(m.Seen) > SilentMachine {
			continue
		}
		for mount, percent := range m.Usage.Disks {
			key := m.ID + ":" + mount
			if disks[key] == nil {
				disks[key] = map[string]int{}
			}
			if _, seen := disks[key][today]; seen {
				continue
			}
			disks[key][today] = percent
			days := slices.Sorted(maps.Keys(disks[key]))
			for _, day := range days[:max(0, len(days)-keepDays)] {
				delete(disks[key], day)
			}
		}
	}
	oldest := w.Now.Add(-keepDays * 24 * time.Hour).Format(time.DateOnly)
	maps.DeleteFunc(disks, func(_ string, days map[string]int) bool { return slices.Max(slices.Collect(maps.Keys(days))) < oldest })
}

// Check looks once: what changed is written, and what is due is put into the mail, in one transaction, so a problem is
// marked as told only when its mail is queued.
func (s *Service) Check(ctx context.Context) error {
	now := s.now()
	w, elsewhere, err := s.world(ctx, now)
	if err != nil {
		return fmt.Errorf("check the installation: %w", err)
	}
	var to []string
	mailOn, err := transactionalmail.On(ctx, s.Store.Pool())
	if err != nil {
		return fmt.Errorf("check the installation: %w", err)
	}
	if mailOn {
		if to, err = s.recipients(ctx); err != nil {
			return fmt.Errorf("check the installation: %w", err)
		}
	}
	seen, err := json.Marshal(elsewhere)
	if err != nil {
		return err
	}
	tracker := ErrorLook{}
	if w.Errors != nil {
		tracker = *w.Errors
	}
	said, err := json.Marshal(tracker)
	if err != nil {
		return err
	}
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		last, err := readMarks(ctx, tx)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+problemColumns+` FROM paperboat.installation_problems WHERE ended_at IS NULL ORDER BY since,key`)
		if err != nil {
			return err
		}
		open, err := pgx.CollectRows(rows, scanProblem)
		if err != nil {
			return err
		}
		look := w // a retried transaction starts from the same world
		look.Disks, look.Open = last.disks, map[string]Level{}
		keepDisk(look.Disks, look)
		for _, p := range open {
			look.Open[p.Key] = p.Level
		}
		open, err = apply(ctx, tx, open, Advance(open, Findings(look), look), now)
		if err != nil {
			return err
		}
		if len(to) > 0 {
			if err = s.mail(ctx, tx, open, &last, to, now); err != nil {
				return err
			}
		}
		disks, err := json.Marshal(look.Disks)
		if err != nil {
			return err
		}
		var mailed, morning any
		if !last.mailedNow.IsZero() {
			mailed = last.mailedNow
		}
		if last.morning != "" {
			morning = last.morning
		}
		_, err = tx.Exec(ctx, `INSERT INTO paperboat.installation_health(singleton,checked_at,mailed_now_at,mailed_morning,disks,elsewhere,errors) VALUES(true,$1,$2,$3::date,$4,$5,$6)
 ON CONFLICT (singleton) DO UPDATE SET checked_at=excluded.checked_at,mailed_now_at=excluded.mailed_now_at,mailed_morning=excluded.mailed_morning,disks=excluded.disks,elsewhere=excluded.elsewhere,errors=excluded.errors`,
			now, mailed, morning, disks, seen, said)
		return err
	})
	if err != nil {
		return fmt.Errorf("record the problems: %w", err)
	}
	return nil
}

// apply writes one step and returns the problems that are open after it.
func apply(ctx context.Context, tx *db.Tx, open []Problem, step Step, now time.Time) ([]Problem, error) {
	byID := map[string]Problem{}
	for _, p := range open {
		byID[p.ID] = p
	}
	for _, p := range step.Insert {
		p.ID = "prb_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		if _, err := tx.Exec(ctx, `INSERT INTO paperboat.installation_problems(problem_id,key,source,title,detail,level,since,shown) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`,
			p.ID, p.Key, p.Source, p.Title, p.Detail, p.Level, p.Since, p.Shown); err != nil {
			return nil, err
		}
		byID[p.ID] = p
	}
	for _, p := range step.Update {
		if _, err := tx.Exec(ctx, `UPDATE paperboat.installation_problems SET source=$2,title=$3,detail=$4,level=$5,shown=$6 WHERE problem_id=$1`,
			p.ID, p.Source, p.Title, p.Detail, p.Level, p.Shown); err != nil {
			return nil, err
		}
		byID[p.ID] = p
	}
	for _, p := range step.End {
		if _, err := tx.Exec(ctx, `UPDATE paperboat.installation_problems SET ended_at=$2 WHERE problem_id=$1`, p.ID, now); err != nil {
			return nil, err
		}
		delete(byID, p.ID)
	}
	for _, p := range step.Drop {
		if _, err := tx.Exec(ctx, `DELETE FROM paperboat.installation_problems WHERE problem_id=$1`, p.ID); err != nil {
			return nil, err
		}
		delete(byID, p.ID)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM paperboat.installation_problems WHERE ended_at<$1`, now.Add(-keepEnded)); err != nil {
		return nil, err
	}
	return slices.SortedFunc(maps.Values(byID), func(a, b Problem) int {
		if c := a.Since.Compare(b.Since); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	}), nil
}

// mail queues what is due: what is wrong now, then once a day the morning list.
func (s *Service) mail(ctx context.Context, tx *db.Tx, open []Problem, last *marks, to []string, now time.Time) error {
	if urgent := dueNow(open, last.mailedNow, now); len(urgent) > 0 {
		subject := "Paperboat: " + urgent[0].Title
		if len(urgent) > 1 {
			subject += fmt.Sprintf(" (and %d more)", len(urgent)-1)
		}
		if err := s.send(ctx, tx, to, subject, "now", urgent, mailedNow); err != nil {
			return err
		}
		for i := range open {
			if slices.ContainsFunc(urgent, func(p Problem) bool { return p.ID == open[i].ID }) {
				open[i].Mailed = mailedNow
			}
		}
		last.mailedNow = now
	}
	morning := morningOf(now)
	if last.morning == morning {
		return nil
	}
	last.morning = morning
	list := dueMorning(open, now)
	if len(list) == 0 {
		return nil
	}
	// Only what is for the morning counts as told: an urgent one keeps its own mail.
	return s.send(ctx, tx, to, fmt.Sprintf("Paperboat this morning: %d open", len(list)), "morning-"+morning, list, mailedMorning)
}

// send queues one mail about list for every recipient and marks the problems with level: all of them for a mail about now,
// only the ones for the morning otherwise.
func (s *Service) send(ctx context.Context, tx *db.Tx, to []string, subject, kind string, list []Problem, level int) error {
	content := transactionalmail.Content{Heading: subject, Why: "You get this because you look after this Paperboat server."}
	ids := []string{}
	for _, p := range list {
		if level == mailedNow || p.Level == Today {
			ids = append(ids, p.ID)
		}
	}
	for _, p := range list[:min(len(list), mailLines)] {
		// A time, not an age: a repeated mail must be the same mail.
		content.Paragraphs = append(content.Paragraphs, fmt.Sprintf("%s. %s Since %s UTC.", p.Title, p.Detail, p.Since.UTC().Format("2 Jan 15:04")))
	}
	if len(list) > mailLines {
		content.Paragraphs = append(content.Paragraphs, fmt.Sprintf("And %d more, on the Problems page of the admin panel.", len(list)-mailLines))
	}
	for _, address := range to {
		sum := sha256.Sum256([]byte(kind + "\n" + address + "\n" + strings.Join(ids, ",")))
		if _, err := transactionalmail.EnqueueOnceTx(ctx, tx, "installation-problems:"+hex.EncodeToString(sum[:]), transactionalmail.Compose(s.Mail, address, clip(subject, 200), content)); err != nil {
			return fmt.Errorf("queue the problem mail: %w", err)
		}
	}
	_, err := tx.Exec(ctx, `UPDATE paperboat.installation_problems SET mailed=greatest(mailed,$2) WHERE problem_id=ANY($1)`, ids, level)
	return err
}
