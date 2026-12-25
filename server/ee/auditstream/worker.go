package auditstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

// settle leaves the newest events for the next tick, so a late-committing event with a lower
// sequence is never passed by the cursor.
const settle = 30 * time.Second

// claimLease holds a due destination for one worker: longer than a tick's 2-minute bound, so
// another server process never sends the same batch at the same time.
const claimLease = 3 * time.Minute

// Deliver is one worker tick: every destination that is due gets the events after its cursor, in
// order, in batches of at most business.audit_stream_batch_bytes, then (include_flows) the final
// flow rows after its flow cursor. Each successful send moves its own cursor;
// failure retries with exponential backoff up to business.audit_stream_max_backoff and, after
// business.audit_stream_alert_after of failures, emails the team's owners and admins once.
// A team that is unpaid, suspended or deleted gets nothing; its cursors stay, so what it missed is sent once it is
// paid or active again.
func (s *Service) Deliver(ctx context.Context) error {
	rows, err := s.db.SQL().QueryContext(ctx, `UPDATE paperboat.audit_stream_destinations d SET next_attempt_at=now()+make_interval(secs=>$1)
 FROM (SELECT team_id,kind FROM paperboat.audit_stream_destinations WHERE next_attempt_at<=now() AND paperboat.team_paid_entitled(team_id) ORDER BY next_attempt_at LIMIT 20 FOR UPDATE SKIP LOCKED) due
 WHERE d.team_id=due.team_id AND d.kind=due.kind RETURNING d.team_id,d.kind`, claimLease.Seconds())
	if err != nil {
		return err
	}
	type due struct{ team, kind string }
	var list []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.team, &d.kind); err == nil {
			list = append(list, d)
		}
	}
	rows.Close()
	var errs []error
	for _, d := range list {
		if err := s.deliverOne(ctx, d.team, d.kind); err != nil {
			errs = append(errs, fmt.Errorf("stream %s/%s: %w", d.team, d.kind, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) deliverOne(ctx context.Context, team, kind string) error {
	var d Destination
	var sec Secrets
	if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		d, sec, err = s.loadTx(ctx, tx, team, kind)
		return err
	}); err != nil {
		return err
	}
	ws := "team:" + team
	// Each log is read on its own: one that cannot be read never holds back the other, and its failure counts as a
	// failed send (backoff and alert), never as an idle tick.
	var audit, flows []batchLine
	events, fetchErr := s.log.Since(ctx, ws, d.cursor, 1000, settle)
	for _, e := range events {
		line, err := json.Marshal(e)
		if err != nil {
			return err
		}
		audit = append(audit, batchLine{auditLine(line), e.Sequence()})
	}
	if d.IncludeFlows {
		rows, err := s.flowsSince(ctx, ws, d.flowCursor, 1000, settle)
		fetchErr = errors.Join(fetchErr, err)
		for _, f := range rows {
			line, err := json.Marshal(f)
			if err != nil {
				return err
			}
			flows = append(flows, batchLine{line, f.sequence})
		}
	}
	if fetchErr == nil && len(audit) == 0 && len(flows) == 0 {
		// Nothing to send and both logs read: release the claim so new events go out on the next tick. A failure
		// counted earlier with nothing left behind it (a log that could not be read) is over.
		_, release := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.audit_stream_destinations SET next_attempt_at=now(),attempts=0,last_error=NULL,failing_since=NULL,alerted_at=NULL WHERE team_id=$1 AND kind=$2`, team, kind)
		return release
	}
	now := s.now()
	// Each log is its own batch and cursor; one failed send fails the tick (shared backoff and alert).
	var auditErr, flowErr error
	auditBody, auditFirst, auditLast := s.batch(audit)
	if auditBody != nil {
		auditErr = s.send(ctx, d, sec, auditBody, logAudit, auditFirst, auditLast, now)
	}
	flowBody, flowFirst, flowLast := s.batch(flows)
	if flowBody != nil {
		flowErr = s.send(ctx, d, sec, flowBody, logFlow, flowFirst, flowLast, now)
	}
	sendErr := auditErr
	if sendErr == nil {
		sendErr = flowErr
	}
	if sendErr == nil && fetchErr != nil {
		sendErr = errLogUnreadable
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A cursor moves only from the value this tick read, so a concurrent Configure that
		// re-seeds it is never overwritten.
		if auditBody != nil && auditErr == nil {
			if _, err := tx.Exec(ctx, `UPDATE audit_stream_destinations SET cursor_sequence=$3,last_delivered_at=now() WHERE team_id=$1 AND kind=$2 AND cursor_sequence=$4`,
				team, kind, auditLast, d.cursor); err != nil {
				return err
			}
		}
		if flowBody != nil && flowErr == nil {
			if _, err := tx.Exec(ctx, `UPDATE audit_stream_destinations SET flow_cursor=$3,last_delivered_at=now() WHERE team_id=$1 AND kind=$2 AND flow_cursor=$4`,
				team, kind, flowLast, d.flowCursor); err != nil {
				return err
			}
		}
		if sendErr == nil {
			_, err := tx.Exec(ctx, `UPDATE audit_stream_destinations SET attempts=0,last_error=NULL,failing_since=NULL,alerted_at=NULL,next_attempt_at=now() WHERE team_id=$1 AND kind=$2`, team, kind)
			return err
		}
		backoff := 10 * time.Second << min(d.attempts, 16)
		if backoff > s.cfg.AuditStreamMaxBackoff || backoff <= 0 {
			backoff = s.cfg.AuditStreamMaxBackoff
		}
		message := sendErr.Error()
		var delivery *DeliveryError
		if !errors.As(sendErr, &delivery) && sendErr != errLogUnreadable {
			message = "delivery failed"
		}
		var failingSince time.Time
		var alerted bool
		if err := tx.QueryRow(ctx, `UPDATE audit_stream_destinations SET attempts=attempts+1,last_error=$3,failing_since=coalesce(failing_since,now()),next_attempt_at=now()+make_interval(secs=>$4)
 WHERE team_id=$1 AND kind=$2 RETURNING failing_since,alerted_at IS NOT NULL`, team, kind, message, backoff.Seconds()).Scan(&failingSince, &alerted); err != nil {
			return err
		}
		if alerted || now.Sub(failingSince) < s.cfg.AuditStreamAlertAfter {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE audit_stream_destinations SET alerted_at=now() WHERE team_id=$1 AND kind=$2`, team, kind); err != nil {
			return err
		}
		if err := record(ctx, tx, team, "audit_stream.failing", map[string]any{"resource_kind": kind, "reason": message}); err != nil {
			return err
		}
		return s.alertTx(ctx, tx, team, kind, message, failingSince)
	})
}

// errLogUnreadable is a tick whose audit or flow log could not be read; it fails the tick like a failed send.
var errLogUnreadable = errors.New("the log could not be read")

// batchLine is one NDJSON line and its position in its log.
type batchLine struct {
	line     []byte
	sequence int64
}

// batch joins lines, in order, up to business.audit_stream_batch_bytes (always at least one line).
func (s *Service) batch(lines []batchLine) (body []byte, first, last int64) {
	for _, l := range lines {
		if len(body) > 0 && len(body)+len(l.line)+1 > s.cfg.AuditStreamBatchBytes {
			break
		}
		if body == nil {
			first = l.sequence
		}
		body = append(append(body, l.line...), '\n')
		last = l.sequence
	}
	return body, first, last
}

// auditLine tags a marshalled audit event (a JSON object) with "log":"audit".
func auditLine(event []byte) []byte {
	return append([]byte(`{"log":"audit",`), event[1:]...)
}

// alertTx emails the team's owners and admins once per failure episode.
func (s *Service) alertTx(ctx context.Context, tx *db.Tx, team, kind, message string, since time.Time) error {
	if !s.mailEnabled {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT u.id,u.primary_email,coalesce(t.display_name,t.team_id) FROM teams t JOIN team_members m ON m.team_id=t.team_id AND m.active
 JOIN users u ON u.id=m.account_id WHERE t.team_id=$1 AND team_role_allows(CASE WHEN t.owner_account=m.account_id THEN 'owner' ELSE m.role END,'audit.stream')
 AND u.status='active' AND u.email_verified AND u.primary_email<>'' ORDER BY u.id LIMIT 64`, team)
	if err != nil {
		return err
	}
	type recipient struct{ id, address, name string }
	var list []recipient
	for rows.Next() {
		var r recipient
		if err := rows.Scan(&r.id, &r.address, &r.name); err != nil {
			rows.Close()
			return err
		}
		list = append(list, r)
	}
	rows.Close()
	link := strings.TrimRight(s.mail.ConsoleOrigin, "/") + "/team?team=" + team + "&tab=activity"
	label := map[string]string{"https": "HTTPS endpoint", "s3": "S3 storage"}[kind]
	for _, r := range list {
		msg := failingMessage(s.mail, r.address, r.name, label, message, link, since)
		if _, err := transactionalmail.EnqueueOnceTx(ctx, tx, "audit-stream-failing:"+team+":"+kind+":"+since.UTC().Format(time.RFC3339)+":"+r.id, msg); err != nil {
			return err
		}
	}
	return nil
}

func failingMessage(policy config.TransactionalMail, address, team, label, message, link string, since time.Time) transactionalmail.Message {
	return transactionalmail.Compose(policy, address, "Paperboat: audit log streaming is failing", transactionalmail.Content{
		Heading: "Audit log streaming is failing",
		Paragraphs: []string{
			fmt.Sprintf("Paperboat has not been able to deliver the audit log of %s to its %s since %s: %s.", team, label, transactionalmail.Time(since), message),
			"Events are kept and delivered in order once the destination accepts them again.",
		},
		Button: &transactionalmail.Button{Label: "Check the destination", URL: link},
		Why:    "You got this because you administer this team.",
	})
}
