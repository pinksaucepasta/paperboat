package configsync

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/pinksaucepasta/paperboat/shared/configsync"
)

// "on_conflict": "repository_wins" settles a file that differs on both sides for the repository, from the first sync on, and
// keeps the machine's newest version where the status says. Left out, nothing changes until a person chooses.
func TestRepositoryWinsKeepsTheMachinesVersion(t *testing.T) {
	wins := wire.ConflictRepositoryWins
	for name, tc := range map[string]struct {
		rule *wire.ConflictRule
		mode AssignmentMode
		won  bool
	}{
		"asks when left out":    {nil, ModePullOnly, false},
		"pulls":                 {&wins, ModePullOnly, true},
		"goes both ways":        {&wins, ModeBidirectional, true},
		"never pulls on a push": {&wins, ModePushOnly, false},
	} {
		t.Run(name, func(t *testing.T) {
			home, state, repoRoot := resolvedTempDir(t), resolvedTempDir(t), resolvedTempDir(t)
			local := filepath.Join(home, "bashrc")
			machine := SourceConfig{Mode: modePointer(tc.mode), AutomaticUpdates: boolPointer(true), OnConflict: tc.rule, Paths: map[string]RuleConfig{"bashrc": completeRule(local, "file")}}
			effective, err := MergeSourceConfigs(SourceConfig{}, machine, "")
			if err != nil {
				t.Fatal(err)
			}
			descriptor := testRuntimeDescriptor()
			descriptor.Mode, descriptor.AutomaticUpdates, descriptor.PathRules, descriptor.ConfigurationRevision = effective.Mode, true, effective.PathRules, effective.Revision
			r, err := NewPlaintextWorkspaceReconciler(WorkspaceReconcilerConfig{HomeRoot: home, StateRoot: state, Descriptor: descriptor, MachineSource: machine})
			if err != nil {
				t.Fatal(err)
			}
			repository := initSourceTestRepository(t, repoRoot)
			sync := func(remote, mine string) ReconciliationDiagnostics {
				t.Helper()
				writeTestFile(t, filepath.Join(repoRoot, "bashrc"), remote)
				writeTestFile(t, local, mine)
				head := commitAll(t, repository, remote)
				prepared, err := r.Reconcile(context.Background(), repoRoot, RemoteSnapshot{Revision: head})
				if err != nil {
					t.Fatal(err)
				}
				if err := r.PublicationCommitted(context.Background(), prepared, prepared.CommitID); err != nil {
					t.Fatal(err)
				}
				return r.Diagnostics()
			}
			first := sync("from the repository", "the machine's own")
			got, _ := os.ReadFile(local)
			if !tc.won {
				if string(got) != "the machine's own" || len(first.Conflicts) != 1 || len(first.Skipped) != 0 {
					t.Fatalf("%q %+v", got, first)
				}
				return
			}
			kept := func(d ReconciliationDiagnostics, want string) string {
				t.Helper()
				if len(d.Conflicts) != 0 || len(d.Skipped) != 1 || d.Skipped[0].Path != "bashrc" || d.Skipped[0].Reason != "repository_won" {
					t.Fatalf("%+v", d)
				}
				path := d.Skipped[0].Detail
				if info, err := os.Stat(path); err == nil && info.IsDir() { // a long state folder: the status names the folder
					path = filepath.Join(path, "bashrc.local")
				}
				info, err := os.Lstat(path)
				data, readErr := os.ReadFile(path)
				if err != nil || readErr != nil || string(data) != want || !privateControlFile(path, info) {
					t.Fatalf("kept at %s: %q %v %v", path, data, err, readErr)
				}
				return path
			}
			old := kept(first, "the machine's own")
			if string(got) != "from the repository" {
				t.Fatalf("the file is %q", got)
			}
			second := sync("newer from the repository", "changed on the machine")
			if got, _ := os.ReadFile(local); string(got) != "newer from the repository" {
				t.Fatalf("the file is %q", got)
			}
			kept(second, "changed on the machine")
			if _, err := os.Lstat(old); !os.IsNotExist(err) {
				t.Fatalf("the older copy stayed: %v", err)
			}
		})
	}
}

// A kept copy is news, not trouble: the sync stays healthy.
func TestAKeptCopyIsNotLeftOut(t *testing.T) {
	if leftOut(PathSummary{Path: "bashrc", Reason: reasonRepositoryWon}) || !leftOut(PathSummary{Path: "bashrc", Reason: "unsupported_file_type"}) {
		t.Fatal("wrong state")
	}
}
