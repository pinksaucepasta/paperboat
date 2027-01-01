package problems

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/links"
	"github.com/pinksaucepasta/paperboat/server/internal/ownstorage"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/nodemetrics"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

const (
	maxMachines  = 100
	probeTimeout = 5 * time.Second
)

// hostParts hurt the installation at once when their machine is gone.
var hostParts = []installation.Part{installation.Server, installation.Database, installation.Console, installation.Admin}

// stored is a row of installation_machines.
type stored struct {
	ID, Name, Version, Address string
	Parts                      []string
	Joined                     time.Time
	LastReport, Asked          *time.Time // Asked: it asked for work, which every machine does once a minute
	Report                     installation.Report
}

func (m stored) runs(part installation.Part) bool { return slices.Contains(m.Parts, string(part)) }

// seen is when the machine was last heard, or when it joined while there is no report. A machine that asks for work and has not
// reported for silentReport stopped reporting: then only the report counts.
func (m stored) seen() time.Time {
	if m.LastReport == nil {
		return m.Joined
	}
	if m.Asked != nil && m.Asked.After(*m.LastReport) && m.Asked.Sub(*m.LastReport) <= silentReport {
		return *m.Asked
	}
	return *m.LastReport
}

func (s *Service) machines(ctx context.Context) ([]stored, error) {
	rows, err := s.Store.Pool().Query(ctx, `SELECT m.machine_id,m.name,m.version,m.address,m.parts,m.joined_at,m.last_report_at,r.checked_at,m.report FROM paperboat.installation_machines m LEFT JOIN paperboat.installation_update_reports r USING (machine_id) ORDER BY m.joined_at,m.machine_id LIMIT $1`, maxMachines)
	if err != nil {
		return nil, fmt.Errorf("read the machines: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (stored, error) {
		var m stored
		var report []byte
		if err := row.Scan(&m.ID, &m.Name, &m.Version, &m.Address, &m.Parts, &m.Joined, &m.LastReport, &m.Asked, &report); err != nil {
			return m, err
		}
		return m, json.Unmarshal(report, &m.Report)
	})
	if err != nil {
		return nil, fmt.Errorf("read the machines: %w", err)
	}
	return out, nil
}

// percent rounds up, as pbh and df do.
func percent(part, whole uint64) int {
	if whole == 0 {
		return 0
	}
	return int(math.Ceil(100 * float64(min(part, whole)) / float64(whole)))
}

func nodeRefs(ids []string) []string {
	out := []string{}
	for _, id := range ids {
		out = append(out, "edge:"+id, "relay:"+id)
	}
	return out
}

// machine is what the rules see of one of the installation's machines.
func (m stored) machine() Machine {
	r := m.Report
	out := Machine{ID: m.ID, Name: m.Name, Answers: true, Database: m.runs(installation.Database), Seen: m.seen(), Nodes: nodeRefs(r.Nodes),
		Host: slices.ContainsFunc(hostParts, m.runs), Usage: Usage{CPU: r.CPU, Files: r.Files, Disks: map[string]int{}}}
	if r.MemoryBytes > 0 {
		memory := percent(r.MemoryUsedBytes, r.MemoryBytes)
		out.Usage.Memory = &memory
	}
	if r.Storage != nil {
		used := percent(r.Storage.UsedBytes, r.Storage.Bytes)
		out.Usage.Storage = &used
	}
	for _, d := range r.Disks {
		out.Usage.Disks[d.Path] = percent(d.UsedBytes, d.Bytes)
	}
	for _, c := range r.Certificates {
		out.Certificates = append(out.Certificates, Certificate{Name: c.Name, Issued: c.IssuedAt, Expires: c.ExpiresAt})
	}
	if r.Backup != nil && out.Database {
		out.Backup = &Backup{At: r.Backup.CheckedAt, Problems: r.Backup.Problems}
	}
	return out
}

// managedMachines are the machines Paperboat runs nodes on that are not among the installation's own: the usage their pbh
// sends with its update check.
func (s *Service) managedMachines(ctx context.Context, now time.Time, own map[string]bool) ([]Machine, error) {
	if s.Managed == nil {
		return nil, nil
	}
	list, err := s.Managed(ctx)
	if err != nil {
		return nil, err
	}
	var out []Machine
	for _, m := range list {
		if slices.ContainsFunc(m.Nodes, func(id string) bool { return own[id] }) {
			continue
		}
		var usage nodemetrics.HostUsage // a machine that never said holds {}: nothing is over a line
		if err = json.Unmarshal(m.Usage, &usage); err != nil {
			return nil, fmt.Errorf("read the usage of %s: %w", m.Name, err)
		}
		out = append(out, Machine{ID: m.ID, Name: m.Name, Answers: true, Nodes: nodeRefs(m.Nodes), Seen: now.Add(-time.Duration(m.AgeSeconds) * time.Second),
			Usage: Usage{CPU: usage.CPU, Memory: &usage.Memory, Files: &usage.Files, Disks: usage.Disks}})
	}
	return out, nil
}

// nodes are the edges and relays for everyone: down after three minutes without a heartbeat.
func (s *Service) nodes(ctx context.Context, now time.Time) ([]Node, error) {
	rows, err := s.Store.Pool().Query(ctx, `SELECT DISTINCT n.id,role,r.id,r.display_name,n.last_heartbeat_at
 FROM paperboat.control_tunnel_nodes n
 JOIN paperboat.managed_node_authority m ON m.node_id=n.id AND m.retired_at IS NULL
 JOIN paperboat.operator_regions r ON r.id=m.region_id AND r.enabled
 CROSS JOIN LATERAL unnest(n.roles) AS role
 WHERE n.state IN ('ready','offline') AND n.drain_deadline IS NULL AND role IN ('edge','relay')
 ORDER BY r.id,n.id,role LIMIT 500`)
	if err != nil {
		return nil, fmt.Errorf("read the edges and relays: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Node, error) {
		var n Node
		var id string
		var heard *time.Time
		if err := row.Scan(&id, &n.Role, &n.Region, &n.RegionName, &heard); err != nil {
			return n, err
		}
		n.ID, n.Name = n.Role+":"+id, id
		if heard != nil {
			n.Since = *heard
		}
		n.Down = heard == nil || now.Sub(*heard) > SilentMachine
		return n, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the edges and relays: %w", err)
	}
	return out, nil
}

// updates are the updates of nodes for everyone that did not go through and were not tried again.
func (s *Service) updates(ctx context.Context) ([]Update, error) {
	rows, err := s.Store.Pool().Query(ctx, `SELECT u.node_id,coalesce(nullif(concat_ws(' · ',r.display_name,v.name),''),u.node_id),u.state='rolled_back',u.detail,u.updated_at
 FROM paperboat.selfhost_update_requests u
 JOIN paperboat.selfhost_installations i ON i.node_id=u.node_id AND i.scope_kind='global' AND i.state='active'
 JOIN paperboat.control_tunnel_nodes n ON n.id=u.node_id AND n.state<>'retired'
 LEFT JOIN paperboat.operator_regions r ON r.id=n.region LEFT JOIN paperboat.selfhost_servers v ON v.server_id=i.server_id
 WHERE u.state IN ('failed','rolled_back') ORDER BY u.node_id LIMIT $1`, maxMachines)
	if err != nil {
		return nil, fmt.Errorf("read the failed updates: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Update, error) {
		var u Update
		return u, row.Scan(&u.Node, &u.Name, &u.RolledBack, &u.Detail, &u.At)
	})
	if err != nil {
		return nil, fmt.Errorf("read the failed updates: %w", err)
	}
	return out, nil
}

// availableUpdate returns the newer release pbh last reported when automatic updates are off.
func (s *Service) availableUpdate(ctx context.Context) (*AvailableUpdate, error) {
	if s.Version == "" {
		return nil, nil
	}
	var automatic bool
	err := s.Store.Pool().QueryRow(ctx, `SELECT coalesce((value->>'automatic')::boolean,false) FROM paperboat.installation_settings WHERE name='updates'`).Scan(&automatic)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read update settings: %w", err)
	}
	if automatic {
		return nil, nil
	}
	var available string
	err = s.Store.Pool().QueryRow(ctx, `SELECT coalesce(r.server->>'available','') FROM paperboat.installation_machines m
 LEFT JOIN paperboat.installation_update_reports r USING (machine_id) WHERE 'server'=ANY(m.parts) ORDER BY m.joined_at,m.machine_id LIMIT 1`).Scan(&available)
	if errors.Is(err, pgx.ErrNoRows) || err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("read available update: %w", err)
	}
	if !releaseindex.Newer(available, s.Version) {
		return nil, nil
	}
	return &AvailableUpdate{Version: available}, nil
}

// answers reports whether anything at all replies at url: any HTTP answer counts, a 403 of a storage too.
func (s *Service) answers(ctx context.Context, url string) bool {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	client := s.HTTP
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	response, err := client.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	_ = response.Body.Close()
	return response.StatusCode < http.StatusInternalServerError
}

// Elsewhere is a database or file storage pbh does not run: only what the server sees itself.
type Elsewhere struct {
	Kind        string  `json:"kind"`
	Address     string  `json:"address"`
	Reachable   bool    `json:"reachable"`
	AnswerMS    float64 `json:"answer_ms,omitempty"`
	Version     string  `json:"version,omitempty"`
	SizeBytes   int64   `json:"size_bytes,omitempty"`
	Connections int     `json:"connections,omitempty"`
}

func (s *Service) database(ctx context.Context) (Elsewhere, error) {
	cfg, err := pgx.ParseConfig(s.DatabaseDSN)
	if err != nil {
		return Elsewhere{}, fmt.Errorf("read the database's address") // the DSN holds a password: its parse error is not repeated
	}
	out := Elsewhere{Kind: "database", Address: net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port))), Reachable: true}
	started := time.Now()
	if _, err = s.Store.Pool().Exec(ctx, `SELECT 1`); err != nil {
		return out, fmt.Errorf("reach the database: %w", err)
	}
	out.AnswerMS = float64(time.Since(started).Microseconds()) / 1000
	err = s.Store.Pool().QueryRow(ctx, `SELECT left(current_setting('server_version'),64),pg_database_size(current_database()),(SELECT count(*) FROM pg_stat_activity WHERE datname=current_database())`).
		Scan(&out.Version, &out.SizeBytes, &out.Connections)
	if err != nil {
		return out, fmt.Errorf("read the database's size: %w", err)
	}
	return out, nil
}

// world is what is so right now, and what pbh does not run. Open and Disks are filled in by the check.
func (s *Service) world(ctx context.Context, now time.Time) (World, []Elsewhere, error) {
	w := World{Now: now}
	machines, err := s.machines(ctx)
	if err != nil {
		return w, nil, err
	}
	own, runs := map[string]bool{}, map[installation.Part]bool{}
	for _, m := range machines {
		for _, id := range m.Report.Nodes {
			own[id] = true
		}
		for _, part := range m.Parts {
			runs[installation.Part(part)] = true
		}
		machine := m.machine()
		// Only the console has an address the server knows to look at; what else a silent machine runs still answers here.
		silentConsole := now.Sub(machine.Seen) > SilentMachine && m.runs(installation.Console) && !m.runs(installation.Server)
		if silentConsole && s.ConsoleOrigin != "" {
			machine.Answers = s.answers(ctx, s.ConsoleOrigin)
		}
		w.Machines = append(w.Machines, machine)
	}
	managed, err := s.managedMachines(ctx, now, own)
	if err != nil {
		return w, nil, err
	}
	w.Machines = append(w.Machines, managed...)
	if w.Nodes, err = s.nodes(ctx, now); err != nil {
		return w, nil, err
	}
	if w.Updates, err = s.updates(ctx); err != nil {
		return w, nil, err
	}
	if w.AvailableUpdate, err = s.availableUpdate(ctx); err != nil {
		return w, nil, err
	}
	if s.Plans {
		to, err := links.Read(ctx, s.Store.Pool())
		if err != nil {
			return w, nil, err
		}
		w.NoPrivacy = to.PrivacyURL == ""
	}
	if s.Counts != nil {
		if w.Counts, err = s.Counts(ctx); err != nil {
			return w, nil, err
		}
	}
	var newest *time.Time
	if err = s.Store.Pool().QueryRow(ctx, `SELECT count(*),max(created_at) FROM paperboat.users WHERE status='waiting'`).Scan(&w.Waiting.Count, &newest); err != nil {
		return w, nil, fmt.Errorf("count who waits for approval: %w", err)
	}
	if newest != nil {
		w.Waiting.Newest = *newest
	}
	elsewhere := []Elsewhere{}
	if !runs[installation.Database] {
		database, err := s.database(ctx)
		if err != nil {
			return w, nil, err
		}
		elsewhere = append(elsewhere, database)
	}
	files, err := s.Files.Current(ctx, s.Store.Pool())
	w.Plans = s.Plans
	w.StorageKeyLost = errors.Is(err, ownstorage.ErrKeyLost)
	if err != nil && !w.StorageKeyLost {
		return w, nil, err
	}
	w.NoStorage = files == nil && !w.StorageKeyLost
	if files != nil {
		started := time.Now()
		reachable := s.answers(ctx, files.Endpoint)
		w.Storage = &reachable
		if files.InternalAddress == "" {
			e := Elsewhere{Kind: "storage", Address: clip(files.Endpoint, 255), Reachable: reachable}
			if reachable {
				e.AnswerMS = float64(time.Since(started).Microseconds()) / 1000
			}
			elsewhere = append(elsewhere, e)
		}
	}
	if s.Tracker != nil {
		look, err := s.lookAtErrors(ctx, now)
		if err != nil {
			return w, nil, err
		}
		w.Errors = &look
	}
	return w, elsewhere, nil
}
