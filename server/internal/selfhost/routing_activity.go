package selfhost

import (
	"context"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// recordRouting writes that a person changed which servers carry a workspace's connections, when anything did.
func recordRouting(ctx context.Context, tx *db.Tx, actor, event string, scope Scope, changes ...audit.Change) error {
	if changes = audit.Changed(changes...); len(changes) == 0 {
		return nil
	}
	kind := "user"
	if scope.Kind == "team" {
		kind = "team"
	}
	return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: event, ResourceType: kind, ResourceID: scope.ID, Changes: changes})
}

// edgeKind is a stored edge mode in the words of the request.
func edgeKind(mode string) string {
	switch mode {
	case "":
		return ""
	case "self-hosted-only":
		return "self_hosted"
	}
	return "managed"
}

// serverNames lists installations by name.
func serverNames(ctx context.Context, tx *db.Tx, ids []string) (names string, err error) {
	err = tx.QueryRow(ctx, `SELECT coalesce(string_agg(name, ', ' ORDER BY name),'') FROM paperboat.selfhost_installations WHERE id=ANY($1::text[])`, ids).Scan(&names)
	return names, err
}
