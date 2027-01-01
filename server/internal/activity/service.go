// Package activity is the workspace audit log (PLAN F19-07..09): what happened in a personal or
// team workspace, who did it, the result, and only documented details. Raw audit metadata and
// operational support events never cross this boundary.
package activity

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/logdays"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

var ErrInvalid = errors.New("invalid activity filters")

const MaxLimit = 200

// MaxActions bounds the comma-separated action filter.
const MaxActions = 20

// Query filters the audit log. Every filter is optional; Since/Until bound the time range. Area is one of
// audit.Areas; Action is a comma list of event types or their dotted prefixes.
type Query struct {
	Cursor, MachineID, Area, Search string
	Actor, Action, Target, Result   string
	// AccessSession is one connection's access session.
	AccessSession string
	Since, Until  time.Time
	Limit         int
}
type Actor struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Email    string `json:"email,omitempty"`
	TokenID  string `json:"token_id,omitempty"`
	RecipeID string `json:"recipe_id,omitempty"`
	// DisplayName is what the person is called now; empty when they gave no name.
	DisplayName string `json:"display_name,omitempty"`
}
type Target struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// DisplayName is what a person is called now, whose Name is the e-mail.
	DisplayName string `json:"display_name,omitempty"`
}
type Machine struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Event is the documented audit event shape (server/docs/roles-and-events.md), the same in the
// API, the export and the stream.
type Event struct {
	ID         string    `json:"id"`
	OccurredAt time.Time `json:"occurred_at"`
	Workspace  string    `json:"workspace"`
	Action     string    `json:"action"`
	Area       string    `json:"area"`
	Phrase     string    `json:"phrase"`
	Actor      Actor     `json:"actor"`
	Target     Target    `json:"target"`
	// Targets are what else it is about: the member whose role changed, the machine that was shared.
	Targets []Target `json:"targets,omitempty"`
	Machine *Machine `json:"machine,omitempty"`
	Result  string   `json:"result"`
	// Reason is the stable code of a refusal, or what the customer was told.
	Reason string `json:"reason,omitempty"`
	// Changes are the settings it changed, each before and after.
	Changes []audit.Change `json:"changes,omitempty"`
	// Note is an operator's own words. Only the operator's log has it.
	Note      string         `json:"note,omitempty"`
	IP        string         `json:"ip,omitempty"`
	UserAgent string         `json:"user_agent,omitempty"`
	RequestID string         `json:"request_id,omitempty"`
	Details   map[string]any `json:"details"`
	sequence  int64
}
type Page struct {
	paging.Page[Event]
	// RetentionDays is how long this workspace keeps its events on its plan.
	RetentionDays int `json:"retention_days"`
}
type Service struct {
	db  *db.DB
	cfg config.Business
}

func New(store *db.DB, cfg config.Business) *Service { return &Service{db: store, cfg: cfg} }

func (q Query) Validate() error {
	if q.Limit < 0 || q.Limit > MaxLimit || len(q.Cursor) > 512 || len(q.MachineID) > 256 || len(q.Search) > 200 || !utf8.ValidString(q.Search) {
		return ErrInvalid
	}
	if len(q.Actor) > 320 || len(q.Target) > 256 || len(q.AccessSession) > 256 || !utf8.ValidString(q.Actor+q.Action+q.Target+q.AccessSession) {
		return ErrInvalid
	}
	if q.Action != "" {
		actions := strings.Split(q.Action, ",")
		if len(actions) > MaxActions {
			return ErrInvalid
		}
		for _, action := range actions {
			if action == "" || len(action) > 128 {
				return ErrInvalid
			}
		}
	}
	if q.Area != "" && !slices.Contains(audit.Areas, q.Area) {
		return ErrInvalid
	}
	if q.Result != "" && q.Result != "success" && q.Result != "denied" {
		return ErrInvalid
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && q.Until.Before(q.Since) {
		return ErrInvalid
	}
	return nil
}
func list(scope string) paging.List { return paging.List{Name: "activity", Owner: scope} }
func cursor(scope string, sequence int64) string {
	return list(scope).Cursor(strconv.FormatInt(sequence, 10))
}
func parseCursor(scope, value string) (int64, error) {
	if value == "" {
		return 0, nil
	}
	key, err := list(scope).Key(value)
	n, numberErr := strconv.ParseInt(key, 10, 64)
	if err != nil || numberErr != nil || n <= 0 || cursor(scope, n) != value {
		return 0, ErrInvalid
	}
	return n, nil
}

// WorkspaceID is the stored workspace key of scope for account: team:<id> or personal:<account>.
func WorkspaceID(account string, scope workspace.Scope) string {
	if scope.TeamID != "" {
		return "team:" + scope.TeamID
	}
	return "personal:" + account
}

// Reader is what a person may read of a workspace's logs, audit and network flows alike.
type Reader struct {
	// Class is the workspace's retention class: free, pro or team.
	Class string
	// Own limits the reader; nil reads everything.
	Own *audit.Own
}

// AuthorizeReadTx says what account may read of this workspace's logs (audit and network flows). The owner of a
// personal workspace and a team member holding audit.read read everything; any other member reads what they did and
// what happened on machines they own.
func AuthorizeReadTx(ctx context.Context, tx *db.Tx, account string, scope workspace.Scope) (Reader, error) {
	var out Reader
	if err := workspace.ValidateTx(ctx, tx, account, scope); err != nil {
		return out, err
	}
	if scope.TeamID != "" {
		var everything bool
		err := tx.QueryRow(ctx, `SELECT team_role_allows(CASE WHEN t.owner_account=$2 THEN 'owner' ELSE m.role END,'audit.read')
 FROM teams t JOIN team_members m USING(team_id) WHERE t.team_id=$1 AND m.account_id=$2 AND m.active`, scope.TeamID, account).Scan(&everything)
		if errors.Is(err, pgx.ErrNoRows) {
			return out, workspace.ErrForbidden
		}
		if err != nil {
			return out, err
		}
		if !everything {
			if out.Own, err = ownTx(ctx, tx, account); err != nil {
				return out, err
			}
		}
	}
	err := tx.QueryRow(ctx, `SELECT audit_retention_class($1)`, WorkspaceID(account, scope)).Scan(&out.Class)
	return out, err
}

// ownTx is account with the machines that are its own. A machine moved to a team is the team's.
func ownTx(ctx context.Context, tx *db.Tx, account string) (*audit.Own, error) {
	own := &audit.Own{Account: account, Machines: []string{}, Since: []time.Time{}}
	rows, err := tx.Query(ctx, `SELECT id,coalesce(owned_since,'epoch') FROM user_machines WHERE user_id=$1 AND owner_team_id IS NULL`, account)
	if err != nil {
		return nil, err
	}
	var id string
	var since time.Time
	_, err = pgx.ForEachRow(rows, []any{&id, &since}, func() error {
		own.Machines, own.Since = append(own.Machines, id), append(own.Since, since)
		return nil
	})
	return own, err
}

// authorizeTx is AuthorizeReadTx returning the audit log's retention.
func (s *Service) authorizeTx(ctx context.Context, tx *db.Tx, account string, scope workspace.Scope) (time.Duration, *audit.Own, error) {
	reader, err := AuthorizeReadTx(ctx, tx, account, scope)
	if err != nil {
		return 0, nil, err
	}
	cfg, err := logdays.Current(ctx, tx, s.cfg)
	return retention(cfg, reader.Class), reader.Own, err
}

func retention(cfg config.Business, class string) time.Duration {
	switch class {
	case "team":
		return cfg.AuditRetentionTeam
	case "pro":
		return cfg.AuditRetentionPro
	}
	return cfg.AuditRetentionFree
}

// read selects q's events of one workspace, those before the cursor sequence and, for a limited reader, only own ones.
func (q Query) read(ws string, own *audit.Own, retention time.Duration, before int64) audit.Read {
	r := audit.Read{Below: before, Since: time.Now().Add(-retention), Until: q.Until}
	if q.Since.After(r.Since) {
		r.Since = q.Since
	}
	r.InWorkspace(ws)
	if own != nil {
		r.OnlyOwn(*own)
	}
	if q.MachineID != "" {
		r.Filter(`(activity_machine_id=? OR (actor_type<>'admin' AND targets @> jsonb_build_array(jsonb_build_object('type','machine','id',?::text))))`, q.MachineID,
			func(e *audit.Head) bool {
				return e.MachineID == q.MachineID || !e.Staff() && slices.ContainsFunc(e.ParseTargets(), func(t audit.Target) bool { return t.Type == "machine" && t.ID == q.MachineID })
			},
			audit.Term(audit.TermMachine, q.MachineID), audit.Term(audit.TermResource, q.MachineID))
	}
	if q.Area == "other" { // every type the catalog does not name
		types := audit.TypesIn(q.Area)
		r.Filter(`event_type<>ALL(?::text[])`, types, func(e *audit.Head) bool { return !slices.Contains(types, e.EventType) })
	} else if q.Area != "" {
		types := audit.TypesIn(q.Area)
		var terms []int32
		for _, t := range types {
			terms = append(terms, audit.Term(audit.TermType, t))
		}
		r.Filter(`event_type=ANY(?::text[])`, types, func(e *audit.Head) bool { return slices.Contains(types, e.EventType) }, terms...)
	}
	if q.Search != "" {
		word := strings.ToLower(q.Search)
		// One argument: the word, and after it the event types whose sentence has it.
		types := append([]string{word}, audit.TypesSaying(word)...)
		r.Filter(`(event_type=ANY(?::text[]) OR strpos(lower(event_type||' '||coalesce(activity_target_name,'')||' '||CASE WHEN actor_type='admin' THEN 'Paperboat' ELSE coalesce(actor_email,'') END),(?::text[])[1])>0)`, types, func(e *audit.Head) bool {
			if slices.Contains(types, e.EventType) {
				return true
			}
			who := e.ActorEmail
			if e.Staff() {
				who = "Paperboat"
			}
			return strings.Contains(strings.ToLower(e.EventType+" "+e.TargetName+" "+who), word)
		})
	}
	if q.Actor != "" {
		email := strings.ToLower(q.Actor)
		// Never by an operator: a match would tell who it was.
		r.Filter(`(actor_type<>'admin' AND (actor_user_id=? OR lower(actor_email)=lower(?) OR actor_token_id=?))`, q.Actor, func(e *audit.Head) bool {
			return !e.Staff() && (e.ActorUserID == q.Actor || strings.ToLower(e.ActorEmail) == email || e.ActorTokenID == q.Actor)
		}, audit.Term(audit.TermActor, q.Actor))
	}
	if q.Action != "" { // each an exact type or a dotted prefix
		var prefixes []string
		var terms []int32
		for a := range strings.SplitSeq(q.Action, ",") {
			prefixes = append(prefixes, a+".")
			terms = append(terms, audit.Term(audit.TermType, a))
		}
		r.Filter(`(event_type||'.') ^@ ANY(?::text[])`, prefixes, func(e *audit.Head) bool {
			return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(e.EventType+".", p) })
		}, terms...)
	}
	if q.Target != "" {
		// Never by what else an operator's event is about: the customer does not see it.
		r.Filter(`(resource_id=? OR activity_machine_id=? OR (actor_type<>'admin' AND targets @> jsonb_build_array(jsonb_build_object('id',?::text))))`, q.Target,
			func(e *audit.Head) bool {
				return e.MachineID == q.Target || e.ResourceID == q.Target || !e.Staff() && e.About(q.Target)
			},
			audit.Term(audit.TermResource, q.Target), audit.Term(audit.TermMachine, q.Target))
	}
	if q.AccessSession != "" {
		r.OfAccessSession(q.AccessSession)
	}
	if q.Result != "" {
		r.Filter(`result=?`, q.Result, func(e *audit.Head) bool { return e.Result == q.Result }, audit.Term(audit.TermResult, q.Result))
	}
	return r
}

// view is the documented form of a stored event of workspace ws, as its people see it. Of what an operator did they see
// that Paperboat did it and what they were told, never who, from where, what else it touched, or the operator's note.
func view(e audit.Row, ws string) Event {
	event := OperatorView(e)
	event.Workspace, event.Note = ws, ""
	if event.Actor.Kind == "operator" {
		event.Actor, event.IP, event.UserAgent, event.RequestID = Actor{Kind: "operator"}, "", "", ""
		event.Targets, event.Changes, event.Details = nil, nil, map[string]any{}
	}
	event.Details = teams.ProjectActivityMetadata(event.Details)
	return event
}

// OperatorView is the documented form of a stored event with everything in it, for Paperboat's own staff.
func OperatorView(e audit.Row) Event {
	kind := audit.Describe(e.EventType)
	event := Event{ID: e.ID, OccurredAt: e.CreatedAt, Workspace: e.Workspace, Action: e.EventType, Area: kind.Area, Phrase: kind.Phrase,
		Actor:  Actor{Kind: actorKind(e.ActorType, e.ActorTokenID), ID: e.ActorUserID, Email: e.ActorEmail},
		Target: Target{Kind: e.ResourceType, ID: e.ResourceID, Name: e.TargetName},
		Result: e.Result, Reason: e.Reason, Note: e.Note, IP: e.IP, UserAgent: e.UserAgent, sequence: e.Sequence}
	// actor_token_id holds an API token id (apitok_…), a recipe id (recipe_…), a setup link's (setup_…) or an AI agent's connection.
	if strings.HasPrefix(e.ActorTokenID, "recipe_") {
		event.Actor.RecipeID = e.ActorTokenID
	} else {
		event.Actor.TokenID = e.ActorTokenID
	}
	switch event.Actor.Kind {
	case "machine": // a machine did it itself: the event names it, and nobody else
		if event.Actor = (Actor{Kind: "machine", ID: e.MachineID, DisplayName: e.MachineName}); e.MachineID == "" {
			event.Actor = Actor{Kind: "system"}
		}
	case "system":
		event.Actor = Actor{Kind: "system"}
	}
	switch event.Target.Kind {
	case "user_machine", "machine_access":
		event.Target.Kind = "machine"
	}
	for _, t := range e.ParseTargets() {
		event.Targets = append(event.Targets, Target{Kind: t.Type, ID: t.ID, Name: t.Name})
	}
	if e.Changes != "" {
		_ = json.Unmarshal([]byte(e.Changes), &event.Changes)
	}
	if e.MachineID != "" {
		event.Machine = &Machine{ID: e.MachineID, Name: e.MachineName}
	}
	event.Details = map[string]any{}
	if json.Unmarshal([]byte(e.Metadata), &event.Details) == nil {
		event.RequestID, _ = event.Details["request_id"].(string)
	}
	event.RequestID = cmp.Or(event.RequestID, e.RequestID)
	delete(event.Details, "request_id")
	return event
}

// NameUsersTx gives the people events are by and about their e-mail and what they are called. An account's e-mail as a
// target and every name are not stored with the event, so that they go when the account is deleted.
func NameUsersTx(ctx context.Context, tx *db.Tx, events []Event) error {
	targets := map[string][]*Target{}
	actors := map[string][]*Actor{}
	for i := range events {
		e := &events[i]
		if e.Actor.ID != "" && e.Actor.Kind != "operator" {
			actors[e.Actor.ID] = append(actors[e.Actor.ID], &e.Actor)
		}
		about := []*Target{&e.Target}
		for j := range e.Targets {
			about = append(about, &e.Targets[j])
		}
		for _, t := range about {
			id, personal := strings.CutPrefix(t.ID, "personal:")
			if t.Name == "" && (t.Kind == "user" || t.Kind == "account" || t.Kind == "billing_workspace" && personal) {
				targets[id] = append(targets[id], t)
			}
		}
	}
	ids := slices.AppendSeq(slices.Collect(maps.Keys(targets)), maps.Keys(actors))
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT id,primary_email,display_name FROM users WHERE id=ANY($1::text[]) AND status<>'deleted'`, ids)
	if err != nil {
		return err
	}
	var id, email, name string
	_, err = pgx.ForEachRow(rows, []any{&id, &email, &name}, func() error {
		for _, t := range targets[id] {
			t.Name, t.DisplayName = email, name
		}
		for _, a := range actors[id] {
			a.DisplayName = name
		}
		return nil
	})
	return err
}

// actorKind maps the stored actor type to the documented one.
func actorKind(actorType, tokenID string) string {
	switch {
	case actorType == "user" && strings.HasPrefix(tokenID, "recipe_"):
		return "recipe"
	case actorType == "user" && strings.HasPrefix(tokenID, "setup_"):
		return "setup_link"
	case actorType == "user" && tokenID != "":
		return "api_token"
	case actorType == "user", actorType == "directory", actorType == "agent":
		return actorType
	case actorType == "host":
		return "machine"
	case actorType == "admin":
		return "operator"
	case actorType == "deleted_user":
		// Account deletion anonymizes the actor of the account's events (F2-09).
		return "deleted_user"
	}
	return "system"
}

func (s *Service) List(ctx context.Context, account string, scope workspace.Scope, q Query) (Page, error) {
	out := Page{Page: paging.New[Event](nil)}
	if err := q.Validate(); err != nil {
		return out, err
	}
	ws := WorkspaceID(account, scope)
	before, err := parseCursor(ws, q.Cursor)
	if err != nil {
		return out, err
	}
	limit := q.Limit
	if limit == 0 {
		limit = 50
	}
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		out = Page{Page: paging.New[Event](nil)}
		retention, own, err := s.authorizeTx(ctx, tx, account, scope)
		if err != nil {
			return err
		}
		out.RetentionDays = int(retention / (24 * time.Hour))
		read := q.read(ws, own, retention, before)
		if q.Action == "" && q.AccessSession == "" && q.Area != audit.Automatic { // each one already says what is asked for
			shown := audit.TypesSaying(q.Search)
			if q.Area == "agents" {
				shown = append(shown, "agent.tool_called")
			}
			read.LeaveOutBackground(shown)
		}
		events, err := read.PageTx(ctx, tx, limit+1)
		if len(events) > limit {
			events = events[:limit]
			out.NextCursor = cursor(ws, events[limit-1].Sequence)
		}
		if err != nil {
			return err
		}
		for _, e := range events {
			out.Items = append(out.Items, view(e, ws))
		}
		return NameUsersTx(ctx, tx, out.Items)
	})
	return out, err
}
