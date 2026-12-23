// Package hosthealth keeps the latest host-capacity and canary report that the production canary runner pushed, for the admin
// panel. Operator-side reporters push through the
// operator API. Prior art:
// Teleport keeps each resource's health on the auth service for its UI (~/ref/teleport/lib/services/health_check_config.go).
package hosthealth

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

var ErrInvalid = errors.New("invalid host health report")

// maxPayload bounds one report: a few hosts with a handful of resources each, or one canary run.
const maxPayload = 32 << 10

// Report is one operator-side source's whole latest state: "hosts" (per host resource percentages and levels),
// "canary" or "deploy" (the gated deploy's last outcome). Operators push it through the operator API.
type Report struct {
	Source  string          `json:"source"`
	Payload json.RawMessage `json:"payload"`
}

type Entry struct {
	Source     string          `json:"source"`
	Payload    json.RawMessage `json:"payload"`
	ReportedAt time.Time       `json:"reported_at"`
}

type Service struct{ store *db.DB }

func NewService(store *db.DB) *Service { return &Service{store: store} }

func (s *Service) Ingest(ctx context.Context, r Report) error {
	var object map[string]json.RawMessage
	switch r.Source {
	case "hosts", "canary", "deploy":
	default:
		return ErrInvalid
	}
	if len(r.Payload) == 0 || len(r.Payload) > maxPayload || json.Unmarshal(r.Payload, &object) != nil || object == nil {
		return ErrInvalid
	}
	_, err := s.store.Pool().Exec(ctx, `INSERT INTO host_health_reports(source,payload,reported_at) VALUES($1,$2,now())
ON CONFLICT(source) DO UPDATE SET payload=EXCLUDED.payload,reported_at=EXCLUDED.reported_at`, r.Source, []byte(r.Payload))
	return err
}

// A pool of public port numbers warns at 70%, well before the hosts' own 80%: adding a region, or a second set of edges in one, takes days.
const portsWarnPercent, portsCriticalPercent = 70, 90

// PortPool is how full one region's public TCP and UDP port numbers are; a released number counts while it is held.
type PortPool struct {
	Percent float64 `json:"percent"`
	Level   string  `json:"level"`
}

func portPool(used int) PortPool {
	percent := math.Round(float64(used)*1000/(edgeports.PublicTCPMax-edgeports.PublicTCPMin+1)) / 10
	level := "normal"
	if percent >= portsCriticalPercent {
		level = "critical"
	} else if percent >= portsWarnPercent {
		level = "warning"
	}
	return PortPool{Percent: percent, Level: level}
}

// portPools reads every region of Paperboat's edges in use; the numbers on self-hosted edges are their owners' matter.
func (s *Service) portPools(ctx context.Context) (Entry, error) {
	rows, err := s.store.Pool().Query(ctx, `SELECT pool,count(*) FROM tunnel_public_ports
WHERE pool NOT LIKE '%:%' AND pool<>'-' AND (released_at IS NULL OR released_at>now()-paperboat.public_port_hold_v1()) GROUP BY pool`)
	if err != nil {
		return Entry{}, err
	}
	defer rows.Close()
	pools := map[string]PortPool{}
	for rows.Next() {
		var name string
		var used int
		if err := rows.Scan(&name, &used); err != nil {
			return Entry{}, err
		}
		pools[name] = portPool(used)
	}
	if err := rows.Err(); err != nil {
		return Entry{}, err
	}
	payload, err := json.Marshal(map[string]any{"pools": pools})
	return Entry{Source: "ports", Payload: payload, ReportedAt: time.Now().UTC()}, err
}

// Snapshot lists the operator reports, and last how full each region's public port numbers are.
func (s *Service) Snapshot(ctx context.Context) ([]Entry, error) {
	out := []Entry{}
	rows, err := s.store.Pool().Query(ctx, `SELECT source,payload,reported_at FROM host_health_reports ORDER BY source`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.Source, &e.Payload, &e.ReportedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ports, err := s.portPools(ctx)
	return append(out, ports), err
}
