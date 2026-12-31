package audit

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Read selects events from the whole audit log: the recent rows of audit_events and the older events in audit_chunks.
// Both are read in one transaction, whose snapshot has every event in exactly one of them; callers use InTx or a read-only
// snapshot. The zero value selects everything.
type Read struct {
	// Above and Below bound the sequence, both exclusive; 0 is open.
	Above, Below int64
	// Since (inclusive) and Until (exclusive) bound created_at; zero is open.
	Since, Until time.Time
	// OldestFirst orders by ascending sequence instead of newest first.
	OldestFirst bool

	workspace *string
	where     []string // for the rows, with the args
	args      []any
	match     []func(*Head) bool // the same conditions for the unpacked events
	whole     []func(*Row) bool  // conditions on what a chunk's head does not hold
	terms     [][]int32          // a chunk holding a match has one of each group
}

// InWorkspace limits r to what the people of one workspace key (team:<id>, personal:<account>) may see: its events,
// without those of what only Paperboat's own staff do.
func (r *Read) InWorkspace(key string) {
	r.workspace = &key
	r.where = append(r.where, `activity_workspace_id=`+r.arg(key))
	staff := TypesIn(Operators)
	r.Filter(`event_type<>ALL(?::text[])`, staff, func(e *Head) bool { return !slices.Contains(staff, e.EventType) })
}

// Own limits a read to what one person did, and to what happened on machines of theirs since each is theirs.
type Own struct {
	Account  string
	Machines []string
	Since    []time.Time // of the machine at the same place
}

// OnlyOwn limits r to own. SQL and match say the same, as in Filter.
func (r *Read) OnlyOwn(own Own) {
	machines := r.arg(own.Machines)
	r.where = append(r.where, `(actor_user_id=`+r.arg(own.Account)+` OR activity_machine_id=ANY(`+machines+`::text[]) AND created_at>=(`+
		r.arg(own.Since)+`::timestamptz[])[array_position(`+machines+`::text[],activity_machine_id)])`)
	terms := []int32{Term(TermActor, own.Account)}
	for _, machine := range own.Machines {
		terms = append(terms, Term(TermMachine, machine))
	}
	r.terms = append(r.terms, terms)
	r.match = append(r.match, func(e *Head) bool {
		at := slices.Index(own.Machines, e.MachineID)
		return e.ActorUserID == own.Account || at >= 0 && !e.CreatedAt.Before(own.Since[at])
	})
}

// Filter adds a condition, once in SQL for the rows (each ? is arg) and once in Go for unpacked events: they must agree.
// When a matching event always has one of terms, naming them lets the read skip chunks.
func (r *Read) Filter(sql string, arg any, match func(*Head) bool, terms ...int32) {
	r.where = append(r.where, strings.ReplaceAll(sql, "?", r.arg(arg)))
	r.match = append(r.match, match)
	if len(terms) > 0 {
		r.terms = append(r.terms, terms)
	}
}

// OfRequest limits r to the events one request wrote.
// shortcut: the id is not in a chunk's head, so every chunk in range is opened; name it in terms if the search gets slow.
func (r *Read) OfRequest(id string) {
	r.whole = append(r.whole, func(e *Row) bool { return requestOf(e) == id })
	r.where = append(r.where, `coalesce(metadata->>'request_id',request_id)=`+r.arg(id))
}

// OfAccessSession limits r to the events of one connection's access session.
// shortcut: as OfRequest; a reader narrows the machine and the time too.
func (r *Read) OfAccessSession(id string) {
	r.whole = append(r.whole, func(e *Row) bool {
		var meta struct {
			ID string `json:"access_session_id"`
		}
		return json.Unmarshal([]byte(e.Metadata), &meta) == nil && meta.ID == id
	})
	r.where = append(r.where, `metadata->>'access_session_id'=`+r.arg(id))
}

// background are the connections and what runs by itself, and the second record of an action that has a row already.
// Lists leave them out unless they are asked for; they stay recorded, exported and filterable (area Automatic). A
// refused one stays in the list.
var background = []string{
	"agent.tool_called", "cli.approved", "device_sign_in.completed",
	"config.lease_acquired", "config.lease_busy", "config.lease_lost", "config.lease_released", "config.lease_renewed",
	"machine.access_ended", "machine.access_started", "machine.installation_prepared", "machine.installation_resumed",
	"machine.installation_retried", "machine.setup_resumed",
	"network_certificate.registered", "network_certificate.renewed", "network_certificate.revoked",
	"network_identity.renewed", "network_identity.requested", "network_keys.registered", "network_keys.rotated",
	"private_access.granted", "private_access.used", "sdk.authorized", "sdk.operation_ended",
	"ssh.host_keys_seen", "ssh.registered", "ssh.registered_again", "ssh.user_key_rotated",
	"terminal.deleted", "terminal.ended", "terminal.join_authorized", "terminal.started",
}

// LeaveOutBackground limits r to the other events, the refused ones and those of shown.
func (r *Read) LeaveOutBackground(shown []string) {
	left := slices.DeleteFunc(slices.Clone(background), func(t string) bool { return slices.Contains(shown, t) })
	r.Filter(`(event_type<>ALL(?::text[]) OR result='denied')`, left, func(e *Head) bool {
		return e.Result == ResultDenied || !slices.Contains(left, e.EventType)
	})
}

// requestOf is the request that wrote the event, as the log shows it.
func requestOf(r *Row) string {
	var meta struct {
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal([]byte(r.Metadata), &meta)
	return cmp.Or(meta.RequestID, r.RequestID)
}

func (r *Read) arg(v any) string {
	r.args = append(r.args, v)
	return "$" + strconv.Itoa(len(r.args))
}

func (r *Read) whereClause() string {
	if len(r.where) == 0 {
		return ""
	}
	return ` WHERE ` + strings.Join(r.where, ` AND `)
}

// rows is r as the FROM clause of audit_events with its arguments.
func (r Read) rows() (string, []any) {
	r.where, r.args = slices.Clone(r.where), slices.Clone(r.args)
	if r.Above > 0 {
		r.where = append(r.where, `cursor_sequence>`+r.arg(r.Above))
	}
	if r.Below > 0 {
		r.where = append(r.where, `cursor_sequence<`+r.arg(r.Below))
	}
	if !r.Since.IsZero() {
		r.where = append(r.where, `created_at>=`+r.arg(r.Since.Truncate(time.Microsecond)))
	}
	if !r.Until.IsZero() {
		r.where = append(r.where, `created_at<`+r.arg(r.Until.Truncate(time.Microsecond)))
	}
	return ` FROM audit_events` + r.whereClause(), r.args
}

func (r *Read) selects(e *Head) bool {
	if r.Above > 0 && e.Sequence <= r.Above || r.Below > 0 && e.Sequence >= r.Below ||
		!r.Since.IsZero() && e.CreatedAt.Before(r.Since.Truncate(time.Microsecond)) ||
		!r.Until.IsZero() && !e.CreatedAt.Before(r.Until.Truncate(time.Microsecond)) {
		return false
	}
	for _, match := range r.match {
		if !match(e) {
			return false
		}
	}
	return true
}

// chunk is one audit_chunks row. A count leaves events out of a chunk whose events are all selected (whole).
type chunk struct {
	id, first, last, events int64
	whole                   bool
	data                    []byte
	deleted                 []string // accounts whose DeletedActorJob is queued
}

// chunks visits, in r's order, the chunks that can hold a selected event, until visit returns false. Chunks of one
// workspace hardly overlap, those of different workspaces do.
func (r Read) chunks(ctx context.Context, tx *db.Tx, counting bool, visit func(chunk) (bool, error)) error {
	whole := []string{strconv.FormatBool(counting && len(r.match) == 0 && len(r.whole) == 0)}
	r.where, r.args = nil, nil // of the rows; from here on of the chunks
	if r.workspace != nil {
		r.where = append(r.where, `workspace_id=`+r.arg(*r.workspace))
	}
	bound := func(open bool, value any, some, all string) {
		if !open {
			n := r.arg(value)
			r.where, whole = append(r.where, some+n), append(whole, all+n)
		}
	}
	bound(r.Above == 0, r.Above, `last_sequence>`, `first_sequence>`)
	bound(r.Below == 0, r.Below, `first_sequence<`, `last_sequence<`)
	bound(r.Since.IsZero(), r.Since.Truncate(time.Microsecond), `last_at>=`, `first_at>=`)
	bound(r.Until.IsZero(), r.Until.Truncate(time.Microsecond), `first_at<`, `last_at<`)
	for _, group := range r.terms {
		r.where = append(r.where, `terms && `+r.arg(group)+`::int[]`)
	}
	edge, order, after := "last_sequence", "DESC", "<"
	if r.OldestFirst {
		edge, order, after = "first_sequence", "ASC", ">"
	}
	all := strings.Join(whole, ` AND `)
	var last chunk
	for limit := 2; ; limit = min(limit*4, 64) {
		page := r
		page.where, page.args = slices.Clone(r.where), slices.Clone(r.args)
		if last.id != 0 {
			at := last.last
			if r.OldestFirst {
				at = last.first
			}
			page.where = append(page.where, `(`+edge+`,id)`+after+`(`+page.arg(at)+`,`+page.arg(last.id)+`)`)
		}
		deleting := page.arg(DeletedActorJob)
		rows, err := tx.Query(ctx, `SELECT id,first_sequence,last_sequence,event_count,`+all+`,CASE WHEN `+all+` THEN '' ELSE events END,
 ARRAY(SELECT user_id FROM account_deletion_jobs WHERE state='queued' AND kind=`+deleting+`) FROM audit_chunks`+page.whereClause()+
			` ORDER BY `+edge+` `+order+`,id `+order+` LIMIT `+strconv.Itoa(limit), page.args...)
		if err != nil {
			return err
		}
		found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (c chunk, err error) {
			return c, row.Scan(&c.id, &c.first, &c.last, &c.events, &c.whole, &c.data, &c.deleted)
		})
		if err != nil {
			return err
		}
		for _, c := range found {
			if more, err := visit(c); err != nil || !more {
				return err
			}
		}
		if len(found) < limit {
			return nil
		}
		last = found[len(found)-1]
	}
}

// unpack returns the events of c that r selects, in ascending sequence.
func (r *Read) unpack(c chunk) ([]Row, error) {
	forget := func(e *Row) {
		if e.ActorUserID != "" && slices.Contains(c.deleted, e.ActorUserID) {
			e.forgetActor()
		}
	}
	keep := r.selects
	if len(c.deleted) > 0 {
		keep = func(h *Head) bool {
			e := Row{Head: *h}
			forget(&e)
			return r.selects(&e.Head)
		}
	}
	events, err := decodeChunk(c.data, keep)
	if err != nil {
		return nil, fmt.Errorf("audit chunk %d: %w", c.id, err)
	}
	for i := range events {
		forget(&events[i])
	}
	for _, match := range r.whole {
		events = slices.DeleteFunc(events, func(e Row) bool { return !match(&e) })
	}
	return events, nil
}

// PageTx returns the first limit selected events in r's order.
func (r Read) PageTx(ctx context.Context, tx *db.Tx, limit int) ([]Row, error) {
	order, compare := " DESC", func(a, b int64) int { return cmp.Compare(b, a) }
	if r.OldestFirst {
		order, compare = " ASC", cmp.Compare[int64]
	}
	from, args := r.rows()
	end, ofWorkspace := int64(0), ""
	if r.workspace != nil {
		args = append(args, *r.workspace)
		ofWorkspace = ` WHERE workspace_id=$` + strconv.Itoa(len(args))
	}
	rows, err := tx.Query(ctx, `SELECT `+rowColumns+`,(SELECT coalesce(max(last_sequence),0) FROM audit_chunks`+ofWorkspace+`)`+from+` ORDER BY cursor_sequence`+order+` LIMIT `+strconv.Itoa(limit), args...)
	if err != nil {
		return nil, err
	}
	page, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Row, error) { return scanRow(row, &end) })
	if err != nil {
		return nil, err
	}
	// Rows that are never packed lie between packed events, so a full page of rows still asks for the chunks inside it,
	// by their range alone, unless every chunk ends before it (the usual first page).
	if len(page) == limit {
		if !r.OldestFirst && page[limit-1].Sequence > end {
			return page, nil
		}
		r.terms = nil
		if r.OldestFirst {
			r.Below = page[limit-1].Sequence
		} else {
			r.Above = page[limit-1].Sequence
		}
	}
	err = r.chunks(ctx, tx, false, func(c chunk) (bool, error) {
		if len(page) == limit && compare(page[limit-1].Sequence, c.first) < 0 && compare(page[limit-1].Sequence, c.last) < 0 {
			return false, nil // this chunk and those after it lie past the page
		}
		events, err := r.unpack(c)
		if err != nil {
			return false, err
		}
		page = append(page, events...)
		slices.SortFunc(page, func(a, b Row) int { return compare(a.Sequence, b.Sequence) })
		page = page[:min(len(page), limit)]
		return true, nil
	})
	return page, err
}

// CountTx counts the selected events, at most limit.
func (r Read) CountTx(ctx context.Context, tx *db.Tx, limit int64) (int64, error) {
	from, args := r.rows()
	var n int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1`+from+` LIMIT `+strconv.FormatInt(limit, 10)+`) c`, args...).Scan(&n); err != nil {
		return 0, err
	}
	err := r.chunks(ctx, tx, true, func(c chunk) (bool, error) {
		if n >= limit {
			return false, nil
		}
		if c.whole {
			n += c.events
			return true, nil
		}
		events, err := r.unpack(c)
		n += int64(len(events))
		return true, err
	})
	return min(n, limit), err
}

// PackedTx visits the selected events that sit in chunks, for a reader with its own query over the rows.
func (r Read) PackedTx(ctx context.Context, tx *db.Tx, visit func(Row)) error {
	return r.chunks(ctx, tx, false, func(c chunk) (bool, error) {
		events, err := r.unpack(c)
		for _, e := range events {
			visit(e)
		}
		return true, err
	})
}

// EachTx visits every selected event, in no order.
func (r Read) EachTx(ctx context.Context, tx *db.Tx, visit func(Row)) error {
	from, args := r.rows()
	rows, err := tx.Query(ctx, `SELECT `+rowColumns+from, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		event, err := scanRow(rows)
		if err != nil {
			return err
		}
		visit(event)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return r.PackedTx(ctx, tx, visit)
}
