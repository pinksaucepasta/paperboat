package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/spf13/cobra"
)

// An update that changed something is unfinished until the new containers serve or the previous files are back. What it needs for
// either is on disk before the first change, so a crash or a power cut halfway ends the same way: the service starts update-settle.

// unfinishedUpdate is <state>/update/previous/update.json. The files it lists are beside it, by their place in the list.
type unfinishedUpdate struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Request (a node's own update) or Task (a step of the installation's) hears how it ended; an update by hand has neither.
	Request string        `json:"request,omitempty"`
	Task    string        `json:"task,omitempty"`
	Args    []string      `json:"args"`           // the command by which the new pbh takes over
	Limit   time.Duration `json:"limit"`          // how long that may take
	WayBack time.Duration `json:"way_back"`       // how long the server that asked may take it back
	Slot    string        `json:"slot"`           // where the server served; another slot means that the new one took over
	Back    bool          `json:"back,omitempty"` // it goes back; the new version is not tried again
	Files   []keptFile    `json:"files"`
}

type keptFile struct {
	Path   string      `json:"path"`
	Mode   os.FileMode `json:"mode"`
	Exists bool        `json:"exists"`
}

func previousDir(dir string) string { return filepath.Join(dir, "update", "previous") }

func (u unfinishedUpdate) write(dir string) error {
	data, err := json.Marshal(u)
	if err != nil {
		return err
	}
	return containers.WritePrivateFile(filepath.Join(previousDir(dir), "update.json"), data)
}

// readUnfinished returns nil when no update is halfway.
func readUnfinished(dir string) (*unfinishedUpdate, error) {
	data, err := os.ReadFile(filepath.Join(previousDir(dir), "update.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var u unfinishedUpdate
	if err == nil {
		err = json.Unmarshal(data, &u)
	}
	if err != nil {
		return nil, fmt.Errorf("read what the unfinished update kept: %w", err)
	}
	return &u, nil
}

// installedVersion is what this installation runs as far as anybody may count on it: during an update, still the version before.
func installedVersion(dir string) string {
	if u, err := readUnfinished(dir); err == nil && u != nil {
		return u.From
	}
	return version
}

var errUpdateRuns = commandError("another update of this machine runs; wait for it to finish")

// lockUpdate lets one update at a time change this machine. The system releases it when the process dies.
func lockUpdate(dir string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Join(dir, "update"), 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "update", "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, errUpdateRuns
	}
	return func() { lock.Close() }, nil
}

// beginUpdate is lockUpdate for a new update: one that stopped halfway is settled first.
func beginUpdate(dir string) (unlock func(), err error) {
	unlock, err = lockUpdate(dir)
	if err != nil {
		return nil, err
	}
	u, err := readUnfinished(dir)
	if err == nil && u != nil {
		err = commandError("the update to " + u.To + " stopped halfway; pbh finishes it or goes back to " + u.From + " by itself within a few minutes (sudo journalctl -u paperboat-selfhost-update shows it). Try again after that")
	}
	if err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

// interrupted reports an update that stopped halfway and that nothing works on.
func interrupted(dir string) bool {
	if u, err := readUnfinished(dir); err != nil || u == nil {
		return false
	}
	unlock, err := lockUpdate(dir)
	if err != nil {
		return false
	}
	unlock()
	return true
}

// keepInstallation keeps the current version's files on disk, then the word that u is under way.
func keepInstallation(dir string, u unfinishedUpdate, files []string) error {
	if err := forgetUpdate(dir); err != nil {
		return err
	}
	u.From, u.Slot, u.Back, u.Files = version, containers.ServingSlot(dir), false, nil
	for i, path := range files {
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			u.Files = append(u.Files, keptFile{Path: path})
			continue
		}
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := containers.WritePrivateFile(filepath.Join(previousDir(dir), strconv.Itoa(i)), data); err != nil {
			return errors.Join(err, forgetUpdate(dir))
		}
		u.Files = append(u.Files, keptFile{Path: path, Mode: info.Mode().Perm(), Exists: true})
	}
	if err := u.write(dir); err != nil {
		return errors.Join(err, forgetUpdate(dir))
	}
	return nil
}

// forgetUpdate drops the way back, the word that there is one first.
func forgetUpdate(dir string) error {
	if err := os.Remove(filepath.Join(previousDir(dir), "update.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.RemoveAll(previousDir(dir))
}

// restorePrevious puts the kept files back and restarts the service with them. Until that worked, the way back stays.
func restorePrevious(dir string) error {
	u, err := readUnfinished(dir)
	if err != nil {
		return err
	}
	if u == nil {
		return errors.New("the previous version's files are gone")
	}
	noRoom := func(err error) error {
		return fmt.Errorf("write the previous files; the service was left as it is, free disk space and pbh goes back to %s by itself: %w", u.From, err)
	}
	if !u.Back {
		u.Back = true
		if err := u.write(dir); err != nil {
			return noRoom(err)
		}
	}
	var back []stagedFile
	for i, file := range u.Files {
		if !file.Exists {
			continue
		}
		data, err := os.ReadFile(filepath.Join(previousDir(dir), strconv.Itoa(i)))
		if err != nil {
			return err
		}
		back = append(back, stagedFile{file.Path, data, file.Mode})
	}
	swap, err := stageFiles(back)
	if err != nil {
		return noRoom(err)
	}
	recovery, cancel := context.WithTimeout(context.Background(), 2*serviceCommandTimeout) // stop (drains the edge), then restart
	defer cancel()
	_ = exec.CommandContext(recovery, "systemctl", "stop", "paperboat-selfhost.service").Run()
	err = swap()
	for _, file := range u.Files {
		if file.Exists {
			continue
		}
		if removeErr := os.Remove(file.Path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}
	err = errors.Join(err, exec.CommandContext(recovery, "systemctl", "daemon-reload").Run())
	if _, missing := os.Stat(serviceUnitFile); !errors.Is(missing, os.ErrNotExist) { // a database alone has no service
		err = errors.Join(err, exec.CommandContext(recovery, "systemctl", "restart", "paperboat-selfhost.service").Run())
	}
	if err != nil {
		return err
	}
	return forgetUpdate(dir)
}

func updateSettleCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:    "update-settle",
		Short:  "Finish or roll back an update that stopped halfway (started by the service)",
		Long:   `End an update that stopped halfway, inside the update unit: finish what the interrupted update left, or report it failed and keep the serving version. The service starts this after a crash or power cut during an update; run pbh status to see the result afterwards.`,
		Hidden: true,
		Args:   noArgsUsage("usage: pbh update-settle"),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			return updateSettle(cmd.Context(), dir, cmd.OutOrStdout())
		},
	}
	command.Flags().String("state-dir", defaultState, "installation state directory")
	return command
}

// updateSettle ends an update that stopped halfway (pbh update-settle, inside updateUnit).
func updateSettle(ctx context.Context, dir string, out io.Writer) error {
	if dir == "" {
		dir = defaultState
	}
	unlock, err := lockUpdate(dir)
	if err != nil {
		return err
	}
	defer unlock()
	u, err := readUnfinished(dir)
	if err != nil || u == nil {
		return err
	}
	report := func(state, detail, reference string) {
		fmt.Fprintf(out, "update %s: %s %s %s\n", u.To, state, detail, reference)
	}
	switch {
	case u.Task != "":
		report = taskReport(dir, u.Task, u.To, out)
	case u.Request != "":
		node, err := containers.OpenUpdateNode(dir)
		if err != nil {
			return err
		}
		report = requestReport(node, u.Request, u.To, out)
	}
	return settleUpdate(ctx, dir, *u, report, func(ctx context.Context) error { return takeOver(ctx, u.Args, u.Limit) })
}

// settleUpdate goes on with u when the new pbh is in place: takeOver compares what the containers run with what they should run, so
// it finds out whether the new version serves, and finishes the rest. Otherwise, or when that fails, it goes back.
func settleUpdate(ctx context.Context, dir string, u unfinishedUpdate, report func(state, detail, reference string), takeOver func(context.Context) error) error {
	why := errors.New("the update stopped before it finished; pbh or the machine restarted")
	list, err := os.ReadFile(releaseImagesFile)
	if err == nil {
		_, err = releaseindex.ParseImages(list, u.To)
	}
	if !u.Back && version == u.To && err == nil {
		report("checking", "", "")
		serves := containers.ServerInstalled(dir) && containers.ServingSlot(dir) != u.Slot
		err := takeOver(ctx)
		if err == nil {
			if err := u.succeeded(dir); err != nil {
				return err
			}
			report(installation.TaskSucceeded, "", "")
			return nil
		}
		if serves || errors.Is(err, errServed) {
			reference := supportref.New()
			report(installation.TaskFailed, fmt.Sprintf("%s: %v", servesUnfinished, err), reference)
			return errors.Join(err, forgetUpdate(dir))
		}
		why = err
	}
	reference := supportref.New()
	if err := restorePrevious(dir); err != nil {
		report(installation.TaskFailed, fmt.Sprintf("the new version failed and restoring the previous one failed too: %v", errors.Join(why, err)), reference)
		return errors.Join(why, err)
	}
	report(installation.TaskRolledBack, "the previous version runs again: "+why.Error(), reference)
	return why
}

// succeeded is the end of an update whose new version runs.
func (u unfinishedUpdate) succeeded(dir string) error {
	if u.Request != "" {
		if err := keepWayBack(dir, u.From, u.To, time.Now().Add(u.WayBack)); err != nil {
			return err
		}
	}
	return forgetUpdate(dir)
}
