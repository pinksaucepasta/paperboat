package rootupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/candidateoutput"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// PRODUCT BUG: restores main 15fc66e584 TestRollbackRecordsCandidateHostdOutput
// (hostinstall/baseline_hostd_unix_test.go:136), whose behaviour is: a rollback keeps the failed
// candidate's last output for the failure record. The tip does not: rootupdate's rollback records
// only its generic reason ("the host process did not become ready within ...") in last.json
// (rootupdate.go:894), and candidateoutput.Record (candidateoutput/candidateoutput.go:52) has no
// caller anywhere in cli/ -- its only reader is the dead hostruntime/updated package
// (updated/control_unix.go:317). The wiring was recordCandidateHostdOutput
// (hostinstall/carrier_state_unix.go:501 on main), deleted with the multi-generation hostd
// machinery by l9/p5 7e7743aea6, while the candidateoutput package and its stated purpose
// (candidateoutput.go:16: a candidate died and nothing recorded why) stayed. The candidate here is
// the new paperboatd, whose output lands in root/paperboatd.log (launchd, paperboatd_unix.go:439);
// the fix records its tail beside the update state or in last.json, as this test accepts either.
//
// This test FAILS on the tip: the seeded candidate line is in neither place after the rollback.
func TestRollbackRecordsCandidateHostdOutput(t *testing.T) {
	h := setup(t, oldVersion)
	logPath := filepath.Join(statedir.RootDir(), "paperboatd.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("starting\nfatal: listener handover refused\n"), 0o600); err != nil {
		t.Fatal(err)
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
	last, _ := readLast()
	recorded := candidateoutput.Read(statedir.UpdateDir())
	lastError := ""
	if last != nil {
		lastError = last.Error
	}
	if !strings.Contains(recorded+"\n"+lastError, "fatal: listener handover refused") {
		t.Fatalf("rollback recorded neither the candidate output (%q) nor it in last.json (%q)", recorded, lastError)
	}
}
