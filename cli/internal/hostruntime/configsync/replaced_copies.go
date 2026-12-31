package configsync

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// reasonRepositoryWon marks a path whose version from this machine the repository's replaced ("on_conflict":
// "repository_wins"); its detail is where that version is kept.
const reasonRepositoryWon = "repository_won"

// maxStatusDetail is the server's bound of a path's detail.
const maxStatusDetail = 256

// keepReplaced keeps the machine's version of each file the repository just replaced, only the newest per file, and reports
// all of them. The copies are the ones preserveConflicts made, private to the user.
func (r *PlaintextWorkspaceReconciler) keepReplaced(won []PathSummary, local map[string]FileState) error {
	index := filepath.Join(r.stateRoot, "replaced.json")
	copies := map[string]string{} // path to the folder of its copy in conflicts
	if data, err := os.ReadFile(index); err == nil {
		if err := json.Unmarshal(data, &copies); err != nil {
			return errors.Join(ErrBaselineInvalid, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var stale []string
	changed := false
	for _, conflict := range won {
		if !hasState(local, conflict.Path) {
			continue // it was deleted here: nothing to keep
		}
		if old := copies[conflict.Path]; old != conflict.Revision {
			copies[conflict.Path], changed = conflict.Revision, true
			if safeConflictRevision(old) {
				stale = append(stale, old)
			}
		}
	}
	if changed {
		data, err := json.Marshal(copies)
		if err != nil {
			return err
		}
		if err := writePrivateAtomic(index, append(data, '\n')); err != nil {
			return err
		}
		for _, revision := range stale {
			_ = os.RemoveAll(filepath.Join(r.stateRoot, "conflicts", revision))
		}
	}
	for path, revision := range copies {
		folder := filepath.Join(r.stateRoot, "conflicts", revision)
		kept := filepath.Join(folder, filepath.FromSlash(path)+".local")
		if _, err := os.Lstat(kept); err != nil {
			continue // its owner took it away
		}
		if len(kept) > maxStatusDetail {
			kept = folder
		}
		r.diagnostics.Skipped = append(r.diagnostics.Skipped, PathSummary{Path: path, Reason: reasonRepositoryWon, Detail: kept})
	}
	r.diagnostics.Skipped = boundPathSummaries(r.diagnostics.Skipped, r.descriptor.Policy.SummaryLimit)
	return nil
}

// leftOut reports a path that did not sync, not one the repository replaced.
func leftOut(path PathSummary) bool { return path.Reason != reasonRepositoryWon }
