package productusage

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/posthogcapture"
)

const (
	followStep = 100_000 // sequence numbers read at once
	// followAgain sequence numbers are read again: a slow transaction can store an entry below the place already
	// reached. It is counted with the next entry.
	followAgain  = 2000
	followBudget = 20 * time.Second
)

// Follow counts the audit log from where the last call stopped, in rows and in packed chunks; the first one starts with what is
// kept of the last keep. Several servers may do it at once: they write the same.
func Follow(ctx context.Context, store *db.DB, keep time.Duration) error {
	for start := time.Now(); time.Since(start) < followBudget; {
		if more, err := followOnce(ctx, store, keep); err != nil || !more {
			return err
		}
	}
	return nil
}

func followOnce(ctx context.Context, store *db.DB, keep time.Duration) (more bool, err error) {
	var after, end int64
	uses := map[use]time.Time{}
	err = store.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		clear(uses)
		// An entry of the last seconds can be stored before one with a lower sequence, which would then be missed.
		if err := tx.QueryRow(ctx, `SELECT done,greatest(done,(SELECT max(last_sequence) FROM audit_chunks),
 (SELECT max(cursor_sequence) FROM audit_events WHERE created_at<=now()-make_interval(secs=>$1)))
 FROM (SELECT coalesce((SELECT audit_sequence FROM product_usage_progress),0) AS done) p`,
			posthogcapture.TailLag.Seconds()).Scan(&after, &end); err != nil {
			return err
		}
		if more = end > after+followStep; more {
			end = after + followStep
		}
		if end == after {
			return nil
		}
		return counted(max(after-followAgain, 0), end, time.Now().Add(-keep)).EachTx(ctx, tx, func(r audit.Row) {
			if u, ok := useOf(r); ok && r.CreatedAt.After(uses[u]) {
				uses[u] = r.CreatedAt
			}
		})
	})
	if err != nil {
		return false, fmt.Errorf("count the audit log: %w", err)
	}
	if end == after {
		return false, nil
	}
	if err = write(ctx, store, uses); err != nil {
		return false, err
	}
	if _, err = store.Pool().Exec(ctx, `INSERT INTO paperboat.product_usage_progress AS p(audit_sequence) VALUES($1)
 ON CONFLICT (only_row) DO UPDATE SET audit_sequence=excluded.audit_sequence WHERE p.audit_sequence<excluded.audit_sequence`, end); err != nil {
		return false, fmt.Errorf("count the audit log: %w", err)
	}
	return more, nil
}

func counted(after, end int64, since time.Time) audit.Read {
	read := audit.Read{Above: after, Below: end + 1, Since: since}
	var types []string
	var terms []int32
	for t := range posthogcapture.AuditEvents {
		types = append(types, t)
		terms = append(terms, audit.Term(audit.TermType, t))
	}
	read.Filter(`event_type=ANY(?::text[])`, types, func(e *audit.Head) bool { return slices.Contains(types, e.EventType) }, terms...)
	read.Filter(`result=?`, audit.ResultSuccess, func(e *audit.Head) bool { return e.Result == audit.ResultSuccess })
	return read
}

// useOf is what an audit event says about the use of the product, for the person posthogcapture.Tail names.
func useOf(r audit.Row) (use, bool) {
	account, feature := r.ActorUserID, active
	e := posthogcapture.AuditEvents[r.EventType]
	switch e.Name {
	case "feature_used":
		feature = e.Props["feature"]
	case "machine_enrolled":
		feature = machine
	case "plan_changed":
		if account = strings.TrimPrefix(r.ResourceID, "personal:"); account == r.ResourceID && !strings.HasPrefix(account, "team:") {
			return use{}, false
		}
		if startsPaying(r) {
			feature = paid
		}
	}
	return useAt(account, feature, r.CreatedAt), account != ""
}

// startsPaying tells a new subscription from a changed one; a plan an operator gives is not paid for.
func startsPaying(r audit.Row) bool {
	var plan struct {
		State    string `json:"state"`
		First    bool   `json:"first_subscription"` // a plan an operator gave had none
		Previous string `json:"previous_state"`
	}
	subscribed := []string{"active", "trialing", "past_due", "unpaid", "paused"}
	return r.EventType == "plan.changed" && json.Unmarshal([]byte(r.Metadata), &plan) == nil &&
		(plan.State == "active" || plan.State == "trialing") && (plan.First || !slices.Contains(subscribed, plan.Previous))
}
