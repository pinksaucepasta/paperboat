// Package audit records who did what in the audit log. A Writer stores Events (actor, target, result
// and, for a denial, a stable reason code), either on its own or inside the caller's transaction;
// request context carries the client, API token or recipe an event is attributed to. Read selects events,
// from the recent rows and from the compressed chunks Pack moves older ones into.
package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
)

type ActorType string

const (
	ActorUser   ActorType = "user"
	ActorSystem ActorType = "system"
	ActorAdmin  ActorType = "admin"
	// ActorAgent is an AI agent acting for ActorUserID; ActorTokenID names its connection.
	ActorAgent ActorType = "agent"
	// ActorDirectory is the team's company directory (directory sync, PLAN F19-05/06).
	ActorDirectory ActorType = "directory"
)

// Result values. A denied event names its Reason (a stable code such as team_sso_required), a success the words that were
// sent to the customer, when there were any.
const (
	ResultSuccess = "success"
	ResultDenied  = "denied"
	ResultFailed  = "failed" // an operator's change the server broke off: it may have happened
)

// Event is one action, in the shape audit logs share: who, what, to what, the result, why, and before and after. When, from
// where and the request come from the context. An action writes one event, in its own transaction, whatever it touches.
type Event struct {
	ID          string
	ActorUserID string
	// ActorTokenID names the API token, the recipe or the AI agent's connection that acted for ActorUserID, when one did.
	ActorTokenID string
	Result       string
	Reason       string
	// Note is an operator's own words. No customer ever sees it.
	Note         string
	ActorType    ActorType
	EventType    string
	ResourceType string
	ResourceID   string
	// TargetName is what the resource is called, for the few no table names (a hostname, an IP range).
	TargetName string
	// Targets are what the event is also about; accounts and machines the Metadata names are added to them.
	Targets []Target
	// Changes are the settings that changed. Never a secret.
	Changes        []Change
	IdempotencyKey string
	Metadata       map[string]any
}

// Target is one more thing an event is about. A user has no name here: readers look the e-mail up (NameUsersTx), so it
// goes with the account.
type Target struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type Change struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// Changed leaves out the fields that stayed as they were.
func Changed(changes ...Change) []Change {
	return slices.DeleteFunc(changes, func(c Change) bool { return reflect.DeepEqual(c.Before, c.After) })
}

type apiTokenKey struct{}

// WithAPIToken attributes every audit event written under ctx to the API token that
// authenticated the request.
func WithAPIToken(ctx context.Context, tokenID string) context.Context {
	return context.WithValue(ctx, apiTokenKey{}, tokenID)
}

type agentKey struct{}

// WithAgent attributes what a user does under ctx to the AI agent that acts for them.
func WithAgent(ctx context.Context, connectionID string) context.Context {
	return context.WithValue(ctx, agentKey{}, connectionID)
}

type noteKey struct{}

// WithNote gives every event an operator causes under ctx the operator's own words for it.
func WithNote(ctx context.Context, note string) context.Context {
	return context.WithValue(ctx, noteKey{}, note)
}

type workspaceKey struct{}

const actingWorkspaceKey = "acting_workspace"

// WithWorkspace records the workspace the server already authorized for this request
// ("personal:<account>" or "team:<id>"). Machine events written for a user or agent
// under ctx go into that workspace; system events and events without one stay in the
// machine's home workspace.
func WithWorkspace(ctx context.Context, workspaceID string) context.Context {
	return context.WithValue(ctx, workspaceKey{}, workspaceID)
}

type recipeKey struct{}

// WithRecipe attributes every audit event written under ctx to the recipe whose session made
// the request.
func WithRecipe(ctx context.Context, recipeID string) context.Context {
	return context.WithValue(ctx, recipeKey{}, recipeID)
}

type setupLinkKey struct{}

// WithSetupLink attributes what happens under ctx to a team's setup link; the user is who made it.
func WithSetupLink(ctx context.Context, linkID string) context.Context {
	return context.WithValue(ctx, setupLinkKey{}, linkID)
}

// through is what acted for the user under ctx: an AI agent, an API token, a setup link or a recipe.
func through(ctx context.Context, actor ActorType) (ActorType, string) {
	if agent, _ := ctx.Value(agentKey{}).(string); agent != "" && actor == ActorUser {
		return ActorAgent, agent
	}
	if token, _ := ctx.Value(apiTokenKey{}).(string); token != "" {
		return actor, token
	}
	if link, _ := ctx.Value(setupLinkKey{}).(string); link != "" {
		return actor, link
	}
	recipe, _ := ctx.Value(recipeKey{}).(string)
	return actor, recipe
}

// WriteTunnelTx stores an event of the tunnel tables, which carry their own ids and times, with who and from where of ctx.
func WriteTunnelTx(ctx context.Context, q *dbsqlc.Queries, event dbsqlc.InsertTunnelAuditEventParams) error {
	actor, token := through(ctx, ActorType(event.ActorType))
	client := ClientFrom(ctx)
	event.ActorType, event.ActorTokenID = string(actor), token
	if testing.Testing() {
		if err := reachesALog(event.EventType, event.ResourceType, actor); err != nil {
			return err
		}
	}
	event.ClientIp, event.UserAgent = truncate(client.IP, 64), truncate(client.UserAgent, 256)
	_, err := q.InsertTunnelAuditEvent(ctx, event)
	return err
}

type Writer struct {
	db *db.DB
}

func NewWriter(store *db.DB) *Writer {
	return &Writer{db: store}
}

func (w *Writer) Write(ctx context.Context, event Event) error {
	if w == nil || w.db == nil {
		return nil
	}
	return write(ctx, w.db.Queries(), event)
}

func (w *Writer) WriteTx(ctx context.Context, tx *db.Tx, event Event) error {
	if w == nil || tx == nil {
		return nil
	}
	return write(ctx, tx.Queries(), event)
}

// WriteSQLTx is WriteTx for a database/sql transaction.
func WriteSQLTx(ctx context.Context, tx *sql.Tx, event Event) error {
	return write(ctx, dbsqlc.New(sqlTx{tx: tx}), event)
}

// sqlTx runs the one statement write needs.
type sqlTx struct {
	dbsqlc.DBTX
	tx *sql.Tx
}

func (t sqlTx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	_, err := t.tx.ExecContext(ctx, query, args...)
	return pgconn.CommandTag{}, err
}

func write(ctx context.Context, q *dbsqlc.Queries, event Event) error {
	// Every test that writes an event checks it against the catalog, so a new type cannot ship without its area.
	if testing.Testing() {
		if !Known(event.EventType) {
			return fmt.Errorf("audit event type %q is not in the catalog (server/internal/audit/catalog.go)", event.EventType)
		}
		if err := reachesALog(event.EventType, event.ResourceType, event.ActorType); err != nil {
			return err
		}
	}
	if event.ID == "" {
		event.ID = newID("event")
	}
	if event.ActorType == "" {
		event.ActorType = ActorSystem
	}
	event.Metadata = maps.Clone(event.Metadata)
	if event.Metadata == nil {
		event.Metadata = make(map[string]any)
	}
	delete(event.Metadata, actingWorkspaceKey)
	if event.ActorTokenID == "" {
		event.ActorType, event.ActorTokenID = through(ctx, event.ActorType)
	}
	if event.ActorType != ActorSystem && event.ActorType != ActorAdmin && event.ActorUserID != "" {
		if ws, _ := ctx.Value(workspaceKey{}).(string); ws != "" {
			event.Metadata[actingWorkspaceKey] = ws
		}
	}
	if note, _ := ctx.Value(noteKey{}).(string); event.Note == "" && event.ActorType == ActorAdmin && note != event.Reason {
		event.Note = note
	}
	if requestID := serverdiagnostics.NormalizeRequestID(serverdiagnostics.RequestID(ctx)); requestID != "" {
		event.Metadata["request_id"] = requestID
	}
	if event.Result == "" {
		event.Result = ResultSuccess
	}
	client := ClientFrom(ctx)
	metadata, err := json.Marshal(event.Metadata)
	if err != nil {
		return fmt.Errorf("marshal audit metadata: %w", err)
	}
	targets, err := list(event.targets())
	if err != nil {
		return fmt.Errorf("marshal audit targets: %w", err)
	}
	changes, err := list(event.Changes)
	if err != nil {
		return fmt.Errorf("marshal audit changes: %w", err)
	}
	err = q.InsertAuditEvent(ctx, dbsqlc.InsertAuditEventParams{ID: event.ID, ActorUserID: event.ActorUserID, ActorType: string(event.ActorType), EventType: event.EventType, ResourceType: event.ResourceType, ResourceID: event.ResourceID, IdempotencyKey: event.IdempotencyKey, Metadata: metadata, ActorTokenID: event.ActorTokenID, Result: event.Result, Reason: truncate(event.Reason, MaxText), Note: truncate(event.Note, MaxText), TargetName: truncate(event.TargetName, 256), Targets: targets, Changes: changes,
		ClientIp: truncate(client.IP, 64), UserAgent: truncate(client.UserAgent, 256)})
	if err != nil {
		return fmt.Errorf("insert audit event: %w", err)
	}
	return nil
}

// MaxText bounds a reason and a note.
const MaxText = 500

// list is v as JSON, or "" when it is empty.
func list[T any](v []T) (string, error) {
	if len(v) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(v)
	return string(raw), err
}

// targets are the event's Targets and the accounts and machines its metadata names.
func (e Event) targets() []Target {
	out := slices.Clone(e.Targets)
	for _, key := range []struct{ name, kind string }{
		{"target_account", "user"}, {"recipient_account", "user"}, {"sender_account", "user"},
		{"machine_id", "machine"}, {"source_machine_id", "machine"}, {"destination_machine_id", "machine"},
	} {
		id, _ := e.Metadata[key.name].(string)
		if id != "" && id != e.ResourceID && !slices.ContainsFunc(out, func(t Target) bool { return t.ID == id }) {
			out = append(out, Target{Type: key.kind, ID: id})
		}
	}
	return out
}

// Client describes the signed-in request an event came from. HTTP middleware stores it in the
// request context; events written outside a request have none.
type Client struct {
	IP, UserAgent string
}

type clientKey struct{}

func WithClient(ctx context.Context, client Client) context.Context {
	return context.WithValue(ctx, clientKey{}, client)
}

func ClientFrom(ctx context.Context) Client {
	client, _ := ctx.Value(clientKey{}).(Client)
	return client
}

// truncate keeps at most n bytes of valid UTF-8 and drops control characters.
func truncate(value string, n int) string {
	value = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, value)
	for len(value) > n {
		_, size := utf8.DecodeLastRuneInString(value)
		value = value[:len(value)-size]
	}
	return value
}

func newID(prefix string) string { return prefix + "_" + uuid.NewString() }
