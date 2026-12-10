package rootupdate

import (
	"context"
	"strings"
	"testing"
)

// When the confirmation of a pending update is refused, the outcome says which check failed instead of
// a generic failure: the pending record itself is incomplete (its source or the bytes it names), or it
// names a different version than the one running. A matching pending update is accepted.
func TestCommitRefusalsNameTheCheckThatFailed(t *testing.T) {
	t.Run("pending record incomplete", func(t *testing.T) {
		h := setup(t, oldVersion)
		pending := validPending(oldVersion, newVersion)
		pending.Source = "other" // not a release ("") or a supplied build: the source check names it incomplete
		if err := writeJSON(pendingName, pending); err != nil {
			t.Fatal(err)
		}
		called := false
		err := New(h.deps).ConfirmOrRollback(context.Background(), func(context.Context) bool { called = true; return true })
		if err == nil || !strings.Contains(err.Error(), "incomplete") {
			t.Fatalf("err = %v, want a refusal naming the incomplete record", err)
		}
		if called || exists(updatePath(pendingName)) {
			t.Fatalf("ready called %v; pending left %v", called, exists(updatePath(pendingName)))
		}
		if last, _ := readLast(); last == nil || last.Result != "failed" || !strings.Contains(last.Error, "unreadable") || !strings.Contains(last.Error, "incomplete") {
			t.Fatalf("last = %+v, want a failed outcome naming the unreadable record", last)
		}
	})
	t.Run("different version running", func(t *testing.T) {
		h := setup(t, oldVersion)
		if err := writeJSON(pendingName, validPending(oldVersion, newVersion)); err != nil {
			t.Fatal(err)
		}
		called := false
		if err := New(h.deps).ConfirmOrRollback(context.Background(), func(context.Context) bool { called = true; return true }); err != nil {
			t.Fatal(err)
		}
		if called || exists(updatePath(pendingName)) {
			t.Fatalf("ready called %v; pending left %v", called, exists(updatePath(pendingName)))
		}
		if last, _ := readLast(); last == nil || last.Result != "failed" || !strings.Contains(last.Error, newVersion+" did not start") || !strings.Contains(last.Error, oldVersion+" is running") {
			t.Fatalf("last = %+v, want a failed outcome naming the version check", last)
		}
	})
	t.Run("matching pending accepted", func(t *testing.T) {
		h := setup(t, newVersion)
		if err := writeJSON(pendingName, validPending(oldVersion, newVersion)); err != nil {
			t.Fatal(err)
		}
		if err := New(h.deps).ConfirmOrRollback(context.Background(), func(context.Context) bool { return true }); err != nil {
			t.Fatal(err)
		}
		if exists(updatePath(pendingName)) {
			t.Fatal("matching pending was not confirmed")
		}
		if last, _ := readLast(); last == nil || last.Result != "updated" || last.From != oldVersion || last.To != newVersion {
			t.Fatalf("last = %+v, want the matching pending confirmed", last)
		}
		if got := h.read(h.binary); got != "old binary" {
			t.Fatalf("confirming replaced the installed binary: %q", got)
		}
	})
}
