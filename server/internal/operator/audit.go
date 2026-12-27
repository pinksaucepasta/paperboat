package operator

import (
	"context"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"io"
	"maps"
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
type AuditPage = paging.Page[activity.Event]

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
	return events, nameTargets(ctx, tx, events)
}

// nameTargets resolves the target and actor kinds the operator log shows: sessions to their
// person, deleted users, teams, machines, tunnels, nodes, regions, operators, and other named records.
func nameTargets(ctx context.Context, tx *db.Tx, events []activity.Event) error {
	sessions := map[string][]*activity.Target{}
	users := map[string][]*activity.Target{}
	byKind := map[string]map[string][]*activity.Target{}
	opTargets := map[string][]*activity.Target{}
	opActors := map[string][]*activity.Actor{}
	add := func(m map[string][]*activity.Target, id string, t *activity.Target) {
		if id != "" {
			m[id] = append(m[id], t)
		}
	}
	addKind := func(kind, id string, t *activity.Target) {
		if id == "" || t.Name != "" {
			return
		}
		if byKind[kind] == nil {
			byKind[kind] = map[string][]*activity.Target{}
		}
		byKind[kind][id] = append(byKind[kind][id], t)
	}
	for i := range events {
		e := &events[i]
		if e.Actor.Kind == "operator" && e.Actor.ID != "" {
			opActors[e.Actor.ID] = append(opActors[e.Actor.ID], &e.Actor)
		}
		about := []*activity.Target{&e.Target}
		for j := range e.Targets {
			about = append(about, &e.Targets[j])
		}
		for _, t := range about {
			switch t.Kind {
			case "client_session", "session":
				add(sessions, t.ID, t)
			case "user", "account", "member", "personal_bucket", "personal_inbox", "personal_recording":
				if t.Name == "" && t.DisplayName == "" {
					add(users, t.ID, t)
				}
			case "billing_workspace":
				if id, ok := strings.CutPrefix(t.ID, "personal:"); ok && t.Name == "" && t.DisplayName == "" {
					add(users, id, t)
				} else if id, ok := strings.CutPrefix(t.ID, "team:"); ok {
					addKind("team", id, t)
				}
			case "machine", "user_machine", "machine_access", "machine_ssh_target":
				t.Kind = "machine"
				addKind("machine", t.ID, t)
			case "node", "edge_node":
				addKind("node", t.ID, t)
			case "team", "region", "tunnel", "selfhost_installation", "main_server", "api_token", "recipe",
				"environment_vault", "config_repository", "announcement", "abuse_report", "terminal_session", "domain_binding":
				addKind(t.Kind, t.ID, t)
			case "operator", "operator_mfa":
				add(opTargets, t.ID, t)
			}
		}
	}
	if err := nameSessions(ctx, tx, sessions); err != nil {
		return err
	}
	if err := nameUsers(ctx, tx, users); err != nil {
		return err
	}
	if err := nameResources(ctx, tx, byKind); err != nil {
		return err
	}
	return nameOperators(ctx, tx, opActors, opTargets)
}

func nameSessions(ctx context.Context, tx *db.Tx, sessions map[string][]*activity.Target) error {
	if len(sessions) == 0 {
		return nil
	}
	ids := slices.Collect(maps.Keys(sessions))
	rows, err := tx.Query(ctx, `SELECT s.id,u.id,u.primary_email,u.display_name,u.status FROM cli_client_sessions s JOIN users u ON u.id=s.user_id WHERE s.id=ANY($1::text[])
 UNION ALL SELECT s.id,u.id,u.primary_email,u.display_name,u.status FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.id=ANY($1::text[])`, ids)
	if err != nil {
		return err
	}
	var sid, uid, email, name, status string
	_, err = pgx.ForEachRow(rows, []any{&sid, &uid, &email, &name, &status}, func() error {
		for _, t := range sessions[sid] {
			if status == "deleted" {
				t.Kind, t.ID, t.Name, t.DisplayName = "user", uid, "", "Deleted user"
			} else {
				t.Kind, t.ID, t.Name, t.DisplayName = "user", uid, email, name
			}
		}
		return nil
	})
	return err
}

func nameUsers(ctx context.Context, tx *db.Tx, users map[string][]*activity.Target) error {
	if len(users) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT id,primary_email,display_name,status FROM users WHERE id=ANY($1::text[])`, slices.Collect(maps.Keys(users)))
	if err != nil {
		return err
	}
	var id, email, name, status string
	_, err = pgx.ForEachRow(rows, []any{&id, &email, &name, &status}, func() error {
		for _, t := range users[id] {
			if status == "deleted" {
				t.Name, t.DisplayName = "", "Deleted user"
			} else {
				t.Name, t.DisplayName = email, name
			}
		}
		return nil
	})
	return err
}

var resourceNameQueries = []struct {
	kind  string
	query string
}{
	{"team", `SELECT team_id,display_name FROM teams WHERE team_id=ANY($1::text[]) AND display_name<>''`},
	{"machine", `SELECT id,alias FROM user_machines WHERE id=ANY($1::text[]) AND alias<>''`},
	{"region", `SELECT id,display_name FROM operator_regions WHERE id=ANY($1::text[]) AND display_name<>''`},
	{"tunnel", `SELECT id,coalesce(nullif(name,''),regexp_replace(stable_endpoint,'^https://','')) FROM tunnels WHERE id=ANY($1::text[])`},
	{"node", `SELECT id,endpoint_host FROM control_tunnel_nodes WHERE id=ANY($1::text[]) AND coalesce(endpoint_host,'')<>''`},
	{"node", `SELECT id,name FROM selfhost_installations WHERE id=ANY($1::text[]) AND name<>''`},
	{"selfhost_installation", `SELECT id,name FROM selfhost_installations WHERE id=ANY($1::text[]) AND name<>''`},
	{"main_server", `SELECT machine_id,name FROM installation_machines WHERE machine_id=ANY($1::text[]) AND name<>''`},
	{"api_token", `SELECT id,name FROM api_tokens WHERE id=ANY($1::text[]) AND name<>''`},
	{"recipe", `SELECT id,name FROM recipes WHERE id=ANY($1::text[]) AND name<>''`},
	{"environment_vault", `SELECT id,name FROM environment_named_vaults WHERE id=ANY($1::text[]) AND name<>''`},
	{"config_repository", `SELECT id,display_name FROM control_config_repositories WHERE id=ANY($1::text[]) AND display_name<>''`},
	{"announcement", `SELECT id,title FROM announcements WHERE id=ANY($1::text[]) AND title<>''`},
	{"abuse_report", `SELECT id,hostname FROM abuse_reports WHERE id=ANY($1::text[]) AND hostname<>''`},
	{"terminal_session", `SELECT id,name FROM user_machine_terminal_sessions WHERE id=ANY($1::text[]) AND name<>''`},
	{"domain_binding", `SELECT id,hostname FROM tunnel_domains WHERE id=ANY($1::text[]) AND hostname<>'' UNION ALL SELECT id,hostname FROM preview_domains WHERE id=ANY($1::text[]) AND hostname<>''`},
}

func nameResources(ctx context.Context, tx *db.Tx, byKind map[string]map[string][]*activity.Target) error {
	for _, spec := range resourceNameQueries {
		if err := fillNames(ctx, tx, byKind[spec.kind], spec.query); err != nil {
			return err
		}
	}
	return nil
}

func nameOperators(ctx context.Context, tx *db.Tx, opActors map[string][]*activity.Actor, opTargets map[string][]*activity.Target) error {
	if len(opActors) == 0 && len(opTargets) == 0 {
		return nil
	}
	ids := slices.AppendSeq(slices.Collect(maps.Keys(opActors)), maps.Keys(opTargets))
	rows, err := tx.Query(ctx, `SELECT id,email,display_name FROM operator_accounts WHERE id=ANY($1::text[])`, ids)
	if err != nil {
		return err
	}
	var id, email, name string
	_, err = pgx.ForEachRow(rows, []any{&id, &email, &name}, func() error {
		for _, a := range opActors[id] {
			if name != "" {
				a.DisplayName = name
			}
			if a.Email == "" {
				a.Email = email
			}
		}
		for _, t := range opTargets[id] {
			if name != "" {
				t.DisplayName = name
			}
			if t.Name == "" {
				t.Name = email
			}
		}
		return nil
	})
	return err
}

func fillNames(ctx context.Context, tx *db.Tx, targets map[string][]*activity.Target, query string) error {
	if len(targets) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, query, slices.Collect(maps.Keys(targets)))
	if err != nil {
		return err
	}
	var id, name string
	_, err = pgx.ForEachRow(rows, []any{&id, &name}, func() error {
		for _, t := range targets[id] {
			if t.Name == "" {
				t.Name = name
			}
		}
		return nil
	})
	return err
}

// readAudit is one page of the events the filters in target select. The cursor is the last event's sequence.
func readAudit(ctx context.Context, tx *db.Tx, target, after string, limit int) (AuditPage, error) {
	page := paging.New[activity.Event](nil)
	cursors := paging.List{Name: "admin-audit"}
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
	if key, keyErr := cursors.Key(after); keyErr != nil {
		return page, ErrInvalid
	} else if key != "" {
		if read.Below, err = strconv.ParseInt(key, 10, 64); err != nil || read.Below < 1 {
			return page, ErrInvalid
		}
	}
	events, err := auditPage(ctx, tx, read, limit+1)
	return paging.Cut(events, limit, func(e activity.Event) string { return cursors.Cursor(strconv.FormatInt(e.Sequence(), 10)) }), err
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
