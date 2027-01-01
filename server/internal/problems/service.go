package problems

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorreporting"
	"github.com/pinksaucepasta/paperboat/server/internal/ownstorage"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

var (
	// ErrNotFound is a problem that is not open.
	ErrNotFound = errors.New("no such open problem")
	// ErrInvalid is a request outside the documented bounds.
	ErrInvalid = errors.New("invalid request")
	// ErrStale is a report signed no later than the one already stored.
	ErrStale = errors.New("a newer report of this machine is already stored")
)

// Service is what the problems need. Counts, Managed and Tracker may be nil.
type Service struct {
	Store *db.DB
	Audit *audit.Writer
	// Mail is the look and the links of the mails about problems.
	Mail config.TransactionalMail
	// Counts is the server's stuck work (operator.Service.StatusCounts).
	Counts func(context.Context) (map[string]int64, error)
	// Managed are the machines Paperboat runs nodes on (controlplane ListStatusMachines).
	Managed func(context.Context) ([]controlplane.StatusMachine, error)
	// Tracker lists the error tracker's issues that match a search (operatorreporting.Service.Latest).
	Tracker func(context.Context, string) ([]operatorreporting.Issue, error)
	// ConsoleOrigin is looked at from outside when the console's machine goes silent.
	ConsoleOrigin string
	// AdminOrigin is where the mail about people who wait leads.
	AdminOrigin string
	Files       *ownstorage.Storage
	// DatabaseDSN is only read for the database's address, never shown.
	DatabaseDSN string
	// Plans: this server sells plans, so it must have a privacy policy.
	Plans bool
	// Version is the release this server runs, compared with pbh's latest available release when automatic updates are off.
	Version string
	HTTP    *http.Client
	Now     func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Report checks and stores what a machine's pbh sent, and answers what that machine needs.
func (s *Service) Report(ctx context.Context, req *http.Request, body []byte) (installation.ReportAnswer, error) {
	var answer installation.ReportAnswer
	id, err := installation.MachineID(req)
	if err != nil {
		return answer, err
	}
	if !utf8.ValidString(id) { // the database would refuse it as a fault of its own
		return answer, installation.ErrSignature
	}
	var key []byte
	var parts []string
	err = s.Store.Pool().QueryRow(ctx, `SELECT public_key,parts FROM paperboat.installation_machines WHERE machine_id=$1`, id).Scan(&key, &parts)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return answer, fmt.Errorf("read the machine that reports: %w", err)
	}
	// An unknown machine has no key and gets the same answer as a wrong signature.
	now := s.now()
	if err = installation.Verify(req, body, ed25519.PublicKey(key), now); err != nil {
		return answer, err
	}
	seconds, err := strconv.ParseInt(req.Header.Get(installation.TimeHeader), 10, 64)
	if err != nil {
		return answer, installation.ErrSignature
	}
	var report installation.Report
	if err = json.Unmarshal(body, &report); err != nil {
		return answer, fmt.Errorf("%w: the report is not one", ErrInvalid)
	}
	if err = report.Validate(); err != nil {
		return answer, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	stored, err := json.Marshal(report)
	if err != nil {
		return answer, fmt.Errorf("store the report: %w", err)
	}
	// The address of a machine with a node is where the server reaches that node: a report never moves it.
	tag, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.installation_machines SET report=$2,version=$3,address=CASE WHEN node_public_key IS NULL THEN coalesce(nullif($4,''),address) ELSE address END,last_report_at=$5,report_signed_at=$6
 WHERE machine_id=$1 AND (report_signed_at IS NULL OR report_signed_at<$6)`, id, stored, report.Version, report.Address, now, time.Unix(seconds, 0).UTC())
	if err != nil {
		return answer, fmt.Errorf("store the report: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return answer, ErrStale
	}
	if slices.Contains(parts, string(installation.Watcher)) {
		answer.Watch = &installation.Watch{} // empty says there is no mail server, and the watcher says so
		server, err := transactionalmail.ReadServer(ctx, s.Store)
		if err != nil && !errors.Is(err, transactionalmail.ErrPasswordLost) { // lost: nothing the watcher could send with
			return answer, fmt.Errorf("read the mail server: %w", err)
		}
		if server != nil {
			to, err := s.recipients(ctx)
			if err != nil {
				return answer, err
			}
			answer.Watch = &installation.Watch{To: to, Mail: installation.WatchMail{Host: server.Host, Port: server.Port, Username: server.Username,
				Password: server.Password, IdempotencyHeader: s.Mail.SMTPIdempotencyHeader, From: server.Sender}}
		}
	}
	return answer, nil
}

// recipients are the operators who look after the machines.
func (s *Service) recipients(ctx context.Context) ([]string, error) {
	return s.operators(ctx, "admin", "operations")
}

func (s *Service) operators(ctx context.Context, roles ...string) ([]string, error) {
	rows, err := s.Store.Pool().Query(ctx, `SELECT email FROM paperboat.operator_accounts WHERE status='active' AND role=ANY($1) ORDER BY created_at,id LIMIT 20`, roles)
	if err != nil {
		return nil, fmt.Errorf("read who to tell: %w", err)
	}
	to, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read who to tell: %w", err)
	}
	return to, nil
}
