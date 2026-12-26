package operator

import (
	"context"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/activity"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// AuditPage is one page of the whole audit log, newest first, in the shape the customers' logs have.
type AuditPage struct {
	Events    []activity.Event `json:"events"`
	NextAfter string           `json:"next_after,omitempty"`
}

// recordOpened is the one read that is an event. It is left out unless it is asked for: it would drown the actions.
const recordOpened = "customer_record.opened"

var auditFilters = []string{"by", "actor", "action", "about", "result", "since", "until"}

// auditRead selects events of every workspace. by=staff keeps what operators did; actor is an account, operator, token or
// e-mail; action is a comma list of event types or the word before their dot; about is a request id, an exact event
// type, or an account, team, machine or anything else an event names, by its id, address, e-mail or name, and what an
// account did itself.
func auditRead(ctx context.Context, tx *db.Tx, target string) (read audit.Read, err error) {
	f, err := parseFilter(target, auditFilters...)
	if err != nil || !oneOf(f["by"], "staff") || !oneOf(f["result"], audit.ResultSuccess, audit.ResultDenied, audit.ResultFailed) {
		return read, ErrInvalid
	}
	for key, at := range map[string]*time.Time{"since": &read.Since, "until": &read.Until} {
		if f[key] == "" {
			continue
		}
		if *at, err = time.Parse(time.RFC3339, f[key]); err != nil {
			return read, ErrInvalid
		}
	}
	if f["by"] == "staff" {
		read.Filter(`actor_type=?`, string(audit.ActorAdmin), (*audit.Head).Staff, audit.TermStaff)
	}
	if actor := f["actor"]; actor != "" {
		if strings.Contains(actor, "@") {
			if err = tx.QueryRow(ctx, `SELECT coalesce((SELECT id FROM operator_accounts WHERE lower(email)=lower($1) LIMIT 1),(SELECT id FROM users WHERE lower(primary_email)=lower($1) LIMIT 1),$1)`, actor).Scan(&actor); err != nil {
				return read, err
			}
		}
		read.Filter(`(actor_user_id=? OR actor_token_id=?)`, actor, func(e *audit.Head) bool { return e.ActorUserID == actor || e.ActorTokenID == actor }, audit.Term(audit.TermActor, actor))
	}
	// The search box takes a request's id, an event's exact name, what the events are about, or a word of what happened.
	switch about := f["about"]; {
	case about == "":
	case strings.HasPrefix(about, "request_"):
		read.OfRequest(about)
	case slices.Contains(audit.TypesUnder(about), about):
		read.Filter(`event_type=?`, about, func(e *audit.Head) bool { return e.EventType == about }, audit.Term(audit.TermType, about))
	default:
		ids, err := auditSubjects(ctx, tx, about)
		if err != nil {
			return read, err
		}
		var terms []int32
		for _, id := range ids {
			terms = append(terms, audit.Term(audit.TermActor, id), audit.Term(audit.TermResource, id))
		}
		// What happened, in the words the log shows; an event type is never anybody's id, so one argument holds both.
		for _, t := range audit.TypesSaying(about) {
			ids, terms = append(ids, t), append(terms, audit.Term(audit.TermType, t))
		}
		read.Filter(`(event_type=ANY(?::text[]) OR actor_user_id=ANY(?::text[]) OR resource_id=ANY(?::text[]) OR targets @> ANY(ARRAY(SELECT jsonb_build_array(jsonb_build_object('id',i)) FROM unnest(?::text[]) i)))`, ids,
			func(e *audit.Head) bool {
				return slices.Contains(ids, e.EventType) || slices.Contains(ids, e.ActorUserID) || slices.ContainsFunc(ids, e.About)
			}, terms...)
	}
	if f["action"] != "" {
		var types []string
		var terms []int32
		for a := range strings.SplitSeq(f["action"], ",") {
			under := audit.TypesUnder(a)
			if len(under) == 0 {
				return read, ErrInvalid
			}
			types, terms = append(types, under...), append(terms, audit.Term(audit.TermType, a))
		}
		read.Filter(`event_type=ANY(?::text[])`, types, func(e *audit.Head) bool { return slices.Contains(types, e.EventType) }, terms...)
	} else if f["about"] != recordOpened {
		read.Filter(`event_type<>?`, recordOpened, func(e *audit.Head) bool { return e.EventType != recordOpened })
	}
	if f["result"] != "" {
		read.Filter(`result=?`, f["result"], func(e *audit.Head) bool { return e.Result == f["result"] }, audit.Term(audit.TermResult, f["result"]))
	}
	return read, nil
}

// auditSubjects is what a word typed into the log may mean: the id, address or IP range itself, the person with that
// e-mail or name, the operator with either, and the teams and machines with that name. A plan's events name its owner as personal:<id> or team:<id>.
func auditSubjects(ctx context.Context, tx *db.Tx, word string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT i FROM (SELECT $1::text AS i UNION SELECT 'personal:'||$1 UNION SELECT 'team:'||$1
 UNION SELECT id FROM operator_accounts WHERE lower(email)=lower($1) OR lower(display_name)=lower($1)
 UNION (SELECT unnest(ARRAY[id,'personal:'||id]) FROM users WHERE primary_email ILIKE $2 ESCAPE '\' OR display_name ILIKE $2 ESCAPE '\' LIMIT 10)
 UNION (SELECT unnest(ARRAY[team_id,'team:'||team_id]) FROM teams WHERE display_name ILIKE $2 ESCAPE '\' LIMIT 10)
 UNION (SELECT id FROM user_machines WHERE alias ILIKE $2 ESCAPE '\' LIMIT 10)) x`, word, literal(word))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func auditPage(ctx context.Context, tx *db.Tx, read audit.Read, limit int) ([]activity.Event, error) {
	rows, err := read.PageTx(ctx, tx, limit)
	if err != nil {
		return nil, err
	}
	events := make([]activity.Event, len(rows))
	for i, row := range rows {
		events[i] = activity.OperatorView(row)
	}
	if err = activity.NameUsersTx(ctx, tx, events); err != nil {
		return nil, err
	}
	return events, nameOperators(ctx, tx, events)
}

// nameOperators adds what operators are called, which only this log shows.
func nameOperators(ctx context.Context, tx *db.Tx, events []activity.Event) error {
	rows, err := tx.Query(ctx, `SELECT id,display_name FROM operator_accounts WHERE display_name<>''`)
	if err != nil {
		return err
	}
	names := map[string]string{}
	var id, name string
	if _, err = pgx.ForEachRow(rows, []any{&id, &name}, func() error { names[id] = name; return nil }); err != nil {
		return err
	}
	for i := range events {
		e := &events[i]
		if e.Actor.Kind == "operator" {
			e.Actor.DisplayName = names[e.Actor.ID]
		}
		if e.Target.Kind == "operator" {
			e.Target.DisplayName = names[e.Target.ID]
		}
	}
	return nil
}

// readAudit is one page of the events the filters in target select. The cursor is the last event's sequence.
func readAudit(ctx context.Context, tx *db.Tx, target, after string, limit int) (AuditPage, error) {
	page := AuditPage{}
	read, err := auditRead(ctx, tx, target)
	if err != nil {
		return page, err
	}
	f, err := parseFilter(target, auditFilters...)
	if err != nil {
		return page, ErrInvalid
	}
	if f["action"] == "" { // the list only; an export has every event
		read.LeaveOutConnections(append(audit.TypesSaying(f["about"]), f["about"]))
	}
	if after != "" {
		if read.Below, err = strconv.ParseInt(after, 10, 64); err != nil || read.Below < 1 {
			return page, ErrInvalid
		}
	}
	page.Events, err = auditPage(ctx, tx, read, limit+1)
	if len(page.Events) > limit {
		page.Events = page.Events[:limit]
		page.NextAfter = strconv.FormatInt(page.Events[limit-1].Sequence(), 10)
	}
	return page, err
}

// ExportAudit writes the events the filters select, newest first and at most max, to w (activity.Formats). Each page is read
// in its own short transaction, which checks the operator again. The export is an event itself, written before the first byte.
func (s *Service) ExportAudit(ctx context.Context, actor auth.User, target, format string, max int, w io.Writer) error {
	if !slices.Contains(activity.Formats, format) {
		return ErrInvalid
	}
	var out *activity.Encoder
	var below int64
	for left := max; left > 0; {
		want := min(audit.ChunkEvents, left)
		var page []activity.Event
		if err := s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			var role, status string
			if err := tx.QueryRow(ctx, `SELECT role,status FROM operator_accounts WHERE id=$1`, actor.ID).Scan(&role, &status); err != nil {
				return operatorReadAuthorizationError(err)
			}
			if status != "active" || !allowed(auth.Role(role), "audit") {
				return ErrForbidden
			}
			read, err := auditRead(ctx, tx, target)
			if err != nil {
				return err
			}
			if out == nil {
				if err = s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: actor.ID, ActorType: audit.ActorAdmin, EventType: "audit_log.exported", ResourceType: "audit_log", ResourceID: "all",
					Metadata: map[string]any{"format": format, "filters": target}}); err != nil {
					return err
				}
			}
			read.Below = below
			page, err = auditPage(ctx, tx, read, want)
			return err
		}); err != nil {
			return err
		}
		if out == nil {
			out = activity.NewEncoder(format, w, true)
		}
		for _, e := range page {
			if err := out.Event(e); err != nil {
				return err
			}
			below = e.Sequence()
		}
		if left -= len(page); len(page) < want {
			break
		}
	}
	return out.Close()
}
