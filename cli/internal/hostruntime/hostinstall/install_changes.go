// Package hostinstall installs and removes Paperboat's service on Linux, macOS and Windows.
package hostinstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// installChange is one thing an install changed and how to undo it.
type installChange struct {
	what string
	undo func(context.Context) error
}

// ErrStillAnswering means a Paperboat socket still answered after every process was told to stop.
var ErrStillAnswering = errors.New("a Paperboat process still answers on its socket")

// undoChanges undoes a failed install's changes in reverse order, under a fresh bound: a cancelled install still
// cleans up after itself. It stops at an undo that reports ErrStillAnswering: the service still runs, so pb, its
// unit and its state stay for `sudo pb uninstall`.
func undoChanges(ctx context.Context, changes []installChange, limit time.Duration) error {
	undoCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	var result error
	for i := len(changes) - 1; i >= 0; i-- {
		if err := changes[i].undo(undoCtx); err != nil {
			// Tagged: the step exits RollbackIncompleteExitCode, so pb says the restore did not finish.
			result = errors.Join(result, service.RollbackIncomplete(fmt.Errorf("undoing %s: %w", changes[i].what, err)))
			if errors.Is(err, ErrStillAnswering) {
				break
			}
		}
	}
	return result
}

// previousCopy is where an install keeps the file it replaces at path until the install has succeeded.
func previousCopy(path string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".pb-install-previous")
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
