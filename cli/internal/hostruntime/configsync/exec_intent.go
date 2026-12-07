package configsync

import (
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/filemode"
)

// keepExecutableIntent stages a file as executable when HEAD has it executable. A working tree without POSIX bits (Windows)
// cannot express the mode, so staging would turn every executable file into a 100644 change: a mode flip nobody made that
// conflicts with the peer and drops the executable intent when the file is edited there (X-04).
func keepExecutableIntent(repository *git.Repository) error {
	head, err := repository.Head()
	if err != nil {
		return err
	}
	commit, err := repository.CommitObject(head.Hash())
	if err != nil {
		return err
	}
	tree, err := commit.Tree()
	if err != nil {
		return err
	}
	index, err := repository.Storer.Index()
	if err != nil {
		return err
	}
	changed := false
	for _, entry := range index.Entries {
		if entry.Mode != filemode.Regular {
			continue
		}
		if file, err := tree.File(entry.Name); err == nil && file.Mode == filemode.Executable {
			entry.Mode, changed = filemode.Executable, true
		}
	}
	if !changed {
		return nil
	}
	return repository.Storer.SetIndex(index)
}

// repositoryClean reports that nothing is staged. The reconciler stages everything (AddOptions{All: true}) first, so a
// working-tree-only difference is never a change to publish: where files carry no POSIX bits every executable file shows
// as modified for its mode alone, and anywhere go-git's racy-entry check can report a just-checked-out file (a committed
// symlink included) as modified. Either would push an empty commit, or refuse the repository over an entry nothing changed.
func repositoryClean(status git.Status) bool { return stagedClean(status) }

func stagedClean(status git.Status) bool {
	for _, file := range status {
		if file.Staging != git.Unmodified {
			return false
		}
	}
	return true
}
