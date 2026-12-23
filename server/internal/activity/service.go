// Package activity is the workspace audit log (PLAN F19-07..09): what happened in a personal or
// team workspace, who did it, the result, and only documented details. Raw audit metadata and
// operational support events never cross this boundary.
package activity

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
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
	Since, Until                    time.Time
	Limit                           int
}
type Actor struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Email    string `json:"email,omitempty"`
	TokenID  string `json:"token_id,omitempty"`
	RecipeID string `json:"recipe_id,omitempty"`
}
type Target struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}
type Machine struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Event is the documented audit event shape (server/docs/teams-business.md), the same in the
// API, the export and the stream.
type Event struct {
	ID         string         `json:"id"`
	OccurredAt time.Time      `json:"occurred_at"`
	Workspace  string         `json:"workspace"`
	Action     string         `json:"action"`
	Area       string         `json:"area"`
	Phrase     string         `json:"phrase"`
	Actor      Actor          `json:"actor"`
	Target     Target         `json:"target"`
	Machine    *Machine       `json:"machine,omitempty"`
	Result     string         `json:"result"`
	Reason     string         `json:"reason,omitempty"`
	IP         string         `json:"ip,omitempty"`
	UserAgent  string         `json:"user_agent,omitempty"`
	RequestID  string         `json:"request_id,omitempty"`
	Details    map[string]any `json:"details"`
	sequence   int64
}
type Page struct {
	Items      []Event `json:"items"`
	NextCursor string  `json:"next_cursor,omitempty"`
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
	if len(q.Actor) > 320 || len(q.Target) > 256 || !utf8.ValidString(q.Actor+q.Action+q.Target) {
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
func cursor(scope string, sequence int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(scope + ":" + strconv.FormatInt(sequence, 10)))
}
func parseCursor(scope, value string) (int64, error) {
	if value == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(value)
	prefix := scope + ":"
	if err != nil || !strings.HasPrefix(string(raw), prefix) {
		return 0, ErrInvalid
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(string(raw), prefix), 10, 64)
	if err != nil || n <= 0 || cursor(scope, n) != value {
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
	return s.retention(reader.Class), reader.Own, err
}

func (s *Service) retention(class string) time.Duration {
	switch class {
	case "team":
		return s.cfg.AuditRetentionTeam
	case "pro":
		return s.cfg.AuditRetentionPro
	}
	return s.cfg.AuditRetentionFree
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
		r.Filter(`activity_machine_id=?`, q.MachineID, func(e *audit.Head) bool { return e.MachineID == q.MachineID }, audit.Term(audit.TermMachine, q.MachineID))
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
		r.Filter(`strpos(lower(event_type||' '||coalesce(activity_target_name,'')||' '||coalesce(actor_email,'')),lower(?))>0`, q.Search, func(e *audit.Head) bool {
			return strings.Contains(strings.ToLower(e.EventType+" "+e.TargetName+" "+e.ActorEmail), word)
		})
	}
	if q.Actor != "" {
		email := strings.ToLower(q.Actor)
		r.Filter(`(actor_user_id=? OR lower(actor_email)=lower(?) OR actor_token_id=?)`, q.Actor, func(e *audit.Head) bool {
			return e.ActorUserID == q.Actor || strings.ToLower(e.ActorEmail) == email || e.ActorTokenID == q.Actor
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
		r.Filter(`(resource_id=? OR activity_machine_id=?)`, q.Target, func(e *audit.Head) bool { return e.ResourceID == q.Target || e.MachineID == q.Target },
			audit.Term(audit.TermResource, q.Target), audit.Term(audit.TermMachine, q.Target))
	}
	if q.Result != "" {
		r.Filter(`result=?`, q.Result, func(e *audit.Head) bool { return e.Result == q.Result }, audit.Term(audit.TermResult, q.Result))
	}
	return r
}

// view is the documented form of a stored event of workspace ws.
func view(e audit.Row, ws string) Event {
	kind := audit.Describe(e.EventType)
	event := Event{ID: e.ID, OccurredAt: e.CreatedAt, Workspace: ws, Action: e.EventType, Area: kind.Area, Phrase: kind.Phrase,
		Actor:  Actor{Kind: actorKind(e.ActorType, e.ActorTokenID), ID: e.ActorUserID, Email: e.ActorEmail},
		Target: Target{Kind: e.ResourceType, ID: e.ResourceID, Name: e.TargetName},
		Result: e.Result, Reason: e.Reason, IP: e.IP, UserAgent: e.UserAgent, sequence: e.Sequence}
	// actor_token_id holds an API token id (apitok_…) or a recipe id (recipe_…).
	if strings.HasPrefix(e.ActorTokenID, "recipe_") {
		event.Actor.RecipeID = e.ActorTokenID
	} else {
		event.Actor.TokenID = e.ActorTokenID
	}
	if event.Actor.Kind == "system" {
		event.Actor = Actor{Kind: "system"}
	}
	switch event.Target.Kind {
	case "user_machine", "machine_access":
		event.Target.Kind = "machine"
	case "preview_lease":
		event.Target.Kind = "preview"
	}
	if e.MachineID != "" {
		event.Machine = &Machine{ID: e.MachineID, Name: e.MachineName}
	}
	var raw map[string]any
	if json.Unmarshal([]byte(e.Metadata), &raw) == nil {
		event.RequestID, _ = raw["request_id"].(string)
	}
	event.Details = teams.ProjectActivityMetadata(raw)
	delete(event.Details, "request_id")
	return event
}

// actorKind maps the stored actor type to the documented one.
func actorKind(actorType, tokenID string) string {
	switch {
	case actorType == "user" && strings.HasPrefix(tokenID, "recipe_"):
		return "recipe"
	case actorType == "user" && tokenID != "":
		return "api_token"
	case actorType == "user", actorType == "directory":
		return actorType
	case actorType == "admin":
		return "operator"
	case actorType == "deleted_user":
		// Account deletion anonymizes the actor of the account's events (F2-09).
		return "deleted_user"
	}
	return "system"
}

func (s *Service) List(ctx context.Context, account string, scope workspace.Scope, q Query) (Page, error) {
	out := Page{Items: []Event{}}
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
		out = Page{Items: []Event{}}
		retention, own, err := s.authorizeTx(ctx, tx, account, scope)
		if err != nil {
			return err
		}
		out.RetentionDays = int(retention / (24 * time.Hour))
		events, err := q.read(ws, own, retention, before).PageTx(ctx, tx, limit+1)
		if len(events) > limit {
			events = events[:limit]
			out.NextCursor = cursor(ws, events[limit-1].Sequence)
		}
		for _, e := range events {
			out.Items = append(out.Items, view(e, ws))
		}
		return err
	})
	return out, err
}
