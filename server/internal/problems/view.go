package problems

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

const (
	listed       = 200
	fixedFor     = 24 * time.Hour
	maxMuteHours = 720
)

// Entry is one problem as the admin panel shows it (InstallationProblem).
type Entry struct {
	ID         string     `json:"problem_id"`
	Key        string     `json:"key"` // the same when it comes back
	Title      string     `json:"title"`
	Detail     string     `json:"detail"`
	Link       string     `json:"link,omitempty"`
	Level      Level      `json:"level"`
	Since      time.Time  `json:"since"`
	Ended      *time.Time `json:"ended,omitempty"`
	MutedUntil *time.Time `json:"muted_until,omitempty"`
}

// List is the Problems page (InstallationProblems).
type List struct {
	CheckedAt time.Time `json:"checked_at"`
	Mail      bool      `json:"mail"`
	Open      []Entry   `json:"open"`
	Fixed     []Entry   `json:"fixed"`
}

// link is the admin panel's page where p is dealt with; "" when there is none.
func (p Problem) link() string {
	if issue, ok := strings.CutPrefix(p.Key, "error:"); ok {
		return "/errors/tracker/" + issue
	}
	switch p.Key {
	case newErrors:
		return "/errors?tab=tracker"
	case "update:available":
		return "/settings?tab=updates"
	case peopleWaiting:
		return "/users?state=waiting"
	case "links:privacy", "storage:none", "storage:key":
		return "/settings?tab=server"
	}
	return ""
}

func (p Problem) entry(now time.Time) Entry {
	out := Entry{ID: p.ID, Key: p.Key, Title: p.Title, Detail: p.Detail, Link: p.link(), Level: p.Level, Since: p.Since.UTC(), Ended: p.Ended}
	if p.muted(now) {
		out.MutedUntil = p.MutedUntil
	}
	return out
}

func (s *Service) entries(ctx context.Context, now time.Time, query string, args ...any) ([]Entry, error) {
	rows, err := s.Store.Pool().Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the problems: %w", err)
	}
	list, err := pgx.CollectRows(rows, scanProblem)
	if err != nil {
		return nil, fmt.Errorf("read the problems: %w", err)
	}
	out := []Entry{}
	for _, p := range list {
		out = append(out, p.entry(now))
	}
	return out, nil
}

// List is what is open, worst first, and what was fixed since yesterday.
func (s *Service) List(ctx context.Context) (List, error) {
	now := s.now()
	out := List{CheckedAt: now}
	err := s.Store.Pool().QueryRow(ctx, `SELECT checked_at FROM paperboat.installation_health`).Scan(&out.CheckedAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return out, fmt.Errorf("read the last check: %w", err)
	}
	out.CheckedAt = out.CheckedAt.UTC()
	mailOn, err := transactionalmail.On(ctx, s.Store.Pool())
	if err != nil {
		return out, err
	}
	if mailOn {
		to, err := s.recipients(ctx)
		if err != nil {
			return out, err
		}
		out.Mail = len(to) > 0
	}
	// An approval shows at once, not only after the next check.
	if out.Open, err = s.entries(ctx, now, `SELECT `+problemColumns+` FROM paperboat.installation_problems WHERE ended_at IS NULL AND shown
 AND (key<>'`+peopleWaiting+`' OR EXISTS(SELECT 1 FROM paperboat.users WHERE status='waiting')) ORDER BY array_position(ARRAY['now','today','later'],level),since,key LIMIT $1`, listed); err != nil {
		return out, err
	}
	out.Fixed, err = s.entries(ctx, now, `SELECT `+problemColumns+` FROM paperboat.installation_problems WHERE ended_at>=$1 AND shown ORDER BY ended_at DESC LIMIT $2`, now.Add(-fixedFor), listed)
	return out, err
}

// Mute says nothing about an open problem for hours; 0 ends that. The page still shows it.
func (s *Service) Mute(ctx context.Context, operator, id string, hours int) (Entry, error) {
	if hours < 0 || hours > maxMuteHours || id == "" || len(id) > 128 {
		return Entry{}, ErrInvalid
	}
	now := s.now()
	var until *time.Time
	event := "problem.unmuted"
	if hours > 0 {
		at := now.Add(time.Duration(hours) * time.Hour)
		until, event = &at, "problem.muted"
	}
	var out Entry
	err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE paperboat.installation_problems SET muted_until=$2 WHERE problem_id=$1 AND ended_at IS NULL AND shown RETURNING `+problemColumns, id, until)
		if err != nil {
			return err
		}
		p, err := pgx.CollectExactlyOneRow(rows, scanProblem)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = p.entry(now)
		return s.Audit.WriteTx(ctx, tx, audit.Event{ActorUserID: operator, ActorType: audit.ActorAdmin, EventType: event, ResourceType: "problem", ResourceID: id, TargetName: p.Title})
	})
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Entry{}, fmt.Errorf("mute the problem: %w", err)
	}
	return out, err
}

type mainDisk struct {
	Path      string `json:"path"`
	UsedBytes uint64 `json:"used_bytes"`
	Bytes     uint64 `json:"bytes"`
}

type mainCertificate struct {
	Name      string    `json:"name"`
	ExpiresAt time.Time `json:"expires_at"`
}

type mainBackup struct {
	LastGoodAt *time.Time `json:"last_good_at,omitempty"`
	FailedAt   *time.Time `json:"failed_at,omitempty"`
	Message    string     `json:"message,omitempty"`
}

// MainServer is one machine of the installation as the panel shows it.
type MainServer struct {
	ID           string            `json:"machine_id"`
	Name         string            `json:"name"`
	Parts        []string          `json:"parts"`
	Version      string            `json:"version"`
	Address      string            `json:"address"`
	LastReportAt *time.Time        `json:"last_report_at,omitempty"`
	Silent       bool              `json:"silent"`
	CPU          *int              `json:"cpu_percent,omitempty"`
	MemoryUsed   uint64            `json:"memory_used_bytes,omitempty"`
	Memory       uint64            `json:"memory_bytes,omitempty"`
	Disks        []mainDisk        `json:"disks"`
	Certificates []mainCertificate `json:"certificates"`
	Backup       *mainBackup       `json:"backup,omitempty"`
	Folder       string            `json:"storage_folder,omitempty"`
	Problems     int               `json:"problems"`
	OpenProblems []Entry           `json:"open_problems"`
}

// MainServers is the Servers page.
type MainServers struct {
	Machines  []MainServer `json:"machines"`
	Elsewhere []Elsewhere  `json:"elsewhere"`
}

// MainServers is every machine that runs a part of the installation, and what pbh does not run.
func (s *Service) MainServers(ctx context.Context) (MainServers, error) {
	out := MainServers{Machines: []MainServer{}, Elsewhere: []Elsewhere{}}
	machines, err := s.machines(ctx)
	if err != nil {
		return out, err
	}
	rows, err := s.Store.Pool().Query(ctx, `SELECT `+problemColumns+` FROM paperboat.installation_problems WHERE ended_at IS NULL AND shown AND source LIKE 'machine:%' ORDER BY array_position(ARRAY['now','today','later'],level),since,key`)
	if err != nil {
		return out, fmt.Errorf("read the problems: %w", err)
	}
	list, err := pgx.CollectRows(rows, scanProblem)
	if err != nil {
		return out, fmt.Errorf("read the problems: %w", err)
	}
	counts, open := map[string]int{}, map[string][]Entry{}
	now := s.now()
	for _, p := range list {
		counts[p.Source]++
		if len(open[p.Source]) < listed {
			open[p.Source] = append(open[p.Source], p.entry(now))
		}
	}
	for _, m := range machines {
		r := m.Report
		machineProblems := open["machine:"+m.ID]
		if machineProblems == nil {
			machineProblems = []Entry{}
		}
		view := MainServer{ID: m.ID, Name: m.Name, Parts: m.Parts, Version: m.Version, Address: m.Address, LastReportAt: m.LastReport, Silent: now.Sub(m.seen()) > SilentMachine,
			CPU: r.CPU, Folder: r.StorageFolder, MemoryUsed: r.MemoryUsedBytes, Memory: r.MemoryBytes, Disks: []mainDisk{}, Certificates: []mainCertificate{}, Problems: counts["machine:"+m.ID], OpenProblems: machineProblems}
		for _, d := range r.Disks {
			view.Disks = append(view.Disks, mainDisk(d))
		}
		for _, c := range r.Certificates {
			view.Certificates = append(view.Certificates, mainCertificate{Name: c.Name, ExpiresAt: c.ExpiresAt})
		}
		if b := r.Backup; b != nil {
			view.Backup = &mainBackup{LastGoodAt: b.LastGoodAt, FailedAt: b.FailedAt, Message: b.Message}
		}
		out.Machines = append(out.Machines, view)
	}
	var elsewhere []byte
	err = s.Store.Pool().QueryRow(ctx, `SELECT elsewhere FROM paperboat.installation_health`).Scan(&elsewhere)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("read the last check: %w", err)
	}
	if err = json.Unmarshal(elsewhere, &out.Elsewhere); err != nil {
		return out, fmt.Errorf("read the last check: %w", err)
	}
	return out, nil
}
