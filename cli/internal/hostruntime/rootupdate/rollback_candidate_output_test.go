package rootupdate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Restores main 15fc66e584 TestRollbackRecordsCandidateHostdOutput (hostinstall/baseline_hostd_unix_test.go:136): a
// rollback keeps the failed version's last output for the failure record (last.json, read by `pb update status`).
func TestRollbackRecordsCandidateHostdOutput(t *testing.T) {
	h := setup(t, oldVersion)
	original := candidateOutput
	t.Cleanup(func() { candidateOutput = original })
	candidateOutput = func(context.Context) ([]byte, error) {
		return []byte("starting\nfatal: listener handover refused\n"), nil
	}
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	if err := New(next).ConfirmOrRollback(context.Background(), func(context.Context) bool { return false }); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("err = %v, want the never-ready candidate rolled back", err)
	}
	h.waitExit()
	last, err := readLast()
	if err != nil || last == nil || last.Result != "rolled_back" || last.Output != "starting\nfatal: listener handover refused" {
		t.Fatalf("last = %+v, err = %v", last, err)
	}
}

// An output that cannot be read is named in the record; the rollback still happens.
func TestRollbackNamesUnreadableCandidateOutput(t *testing.T) {
	original := candidateOutput
	t.Cleanup(func() { candidateOutput = original })
	candidateOutput = func(context.Context) ([]byte, error) { return nil, errors.New("journal not found") }
	if got := failedVersionOutput(context.Background()); !strings.HasPrefix(got, "(its output could not be read: ") {
		t.Fatalf("output = %q", got)
	}
}

// The record is bounded (lines and bytes, newest kept) and redacted: every local account reads last.json.
func TestCandidateTailIsBoundedAndRedacted(t *testing.T) {
	var raw strings.Builder
	for i := range 5000 {
		// Two sentences of kept words: about 160 bytes a line after redaction, so the byte bound cuts before the line one.
		sentence := "starting listener failed because the handover was refused by the service again"
		fmt.Fprintf(&raw, "%d %s; %s\x1b\n", i, sentence, sentence)
	}
	raw.WriteString("fatal: token=ghp_0123456789abcdefABCDEF0123456789abcd refused for /home/alice/.config/paperboat\n")
	got := candidateTail([]byte(raw.String()))
	lines := strings.Split(got, "\n")
	if len(got) > maxCandidateOutput || len(lines) >= maxCandidateLines || len(lines) < 10 {
		t.Fatalf("%d bytes, %d lines", len(got), len(lines))
	}
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, "fatal:") || !strings.Contains(last, "refused") {
		t.Fatalf("newest line lost: %q", last)
	}
	for _, leaked := range []string{"ghp_", "0123456789abcdef", "alice", "\x1b"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("output keeps %q: %q", leaked, got)
		}
	}
}
