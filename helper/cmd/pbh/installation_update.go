package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfupdate"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/pinksaucepasta/paperboat/shared/tufroot"
	"github.com/spf13/cobra"
)

// The update of a whole installation is led by its server (server/internal/updates). Every machine that joined asks what to do; a
// task runs in updateUnit, outside this service, which the update restarts. What the task says is in a file until the server took it,
// so an answer is not lost while the server itself is being replaced.

const (
	askEvery     = time.Minute
	askWhileBusy = 3 * time.Second
	lookEvery    = time.Hour // for a new release and its images
	roomEvery    = 5 * time.Minute
)

func taskFile(dir string) string { return filepath.Join(dir, "update", "task.json") }

func writeTask(dir string, report installation.TaskReport) error {
	report.Detail = installation.Line(report.Detail, 1000)
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(taskFile(dir)), 0o700); err != nil {
		return err
	}
	return containers.WritePrivateFile(taskFile(dir), data)
}

func readTask(dir string) (*installation.TaskReport, error) {
	data, err := os.ReadFile(taskFile(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var report installation.TaskReport
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, fmt.Errorf("read the update's last word: %w", err)
	}
	return &report, nil
}

// updateFollower is this machine's side of the installation's updates.
type updateFollower struct {
	dir     string
	out     io.Writer
	active  func(context.Context) bool // whether a task runs now
	start   func(context.Context, installation.UpdateTask) error
	server  installation.UpdateServer
	looked  time.Time
	checked time.Time
	said    checkFailures
	// trackerTried: see followTracker.
	trackerTried time.Time
}

func followInstallation(ctx context.Context, dir string, out io.Writer) {
	defer safego.Report()
	f := &updateFollower{dir: dir, out: out, start: startTask, active: func(ctx context.Context) bool {
		return exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", updateUnit).Run() == nil
	}}
	for ctx.Err() == nil {
		busy := false
		if interrupted(dir) && !f.active(ctx) {
			if err := runApart(ctx, "update-settle", "--state-dir", dir); err != nil {
				fmt.Fprintf(out, "an update stopped halfway and could not be settled; trying again in a minute: %s\n", err)
			}
		}
		m, err := containers.LoadMachine(dir)
		if err == nil {
			busy, err = f.ask(ctx, m)
		} else if errors.Is(err, os.ErrNotExist) {
			err = nil // it did not join yet
		}
		if err != nil && ctx.Err() == nil && f.said.due(err, time.Now()) {
			fmt.Fprintf(out, "asking the server for updates failed: %s\n", shown(err))
		}
		if busy {
			pause(ctx, askWhileBusy)
		} else {
			pause(ctx, askEvery)
		}
	}
}

// ask tells the server how this machine and its task are, and starts the task it gets.
func (f *updateFollower) ask(ctx context.Context, m containers.Machine) (busy bool, err error) {
	report := installation.UpdateReport{Version: installedVersion(f.dir)}
	if report.Task, err = readTask(f.dir); err != nil {
		return false, err
	}
	halfway, err := readUnfinished(f.dir)
	if err != nil {
		return false, err
	}
	running := f.active(ctx) || halfway != nil
	if t := report.Task; t != nil && t.State == installation.TaskRunning && !running {
		// It died without a last word: this machine restarted, or it was stopped.
		t.State, t.Detail, t.SupportReference = installation.TaskFailed, "the update stopped before it finished; pbh or the machine restarted", supportref.New()
		if err := writeTask(f.dir, *t); err != nil {
			return false, err
		}
	}
	if slices.Contains(m.Parts, installation.Server) {
		f.look(ctx, running || report.Task != nil)
		server := f.server
		report.Server = &server
		if t := report.Task; t != nil && t.State == installation.TaskRunning {
			if status, err := containers.ReadServerStatus(f.dir); err == nil && status.State == "upgrading" {
				t.Detail = installation.Line(status.Detail, 1000)
			}
		}
	}
	answer, err := m.AskUpdate(ctx, f.dir, report)
	if err != nil {
		return running || report.Task != nil, err // what the task said stays until the server has it
	}
	if t := report.Task; t != nil && t.State != installation.TaskRunning {
		if err := os.Remove(taskFile(f.dir)); err != nil {
			return true, err
		}
	}
	if !running && answer.Task == nil && report.Task == nil && slices.Contains(m.Parts, installation.Server) {
		if err := f.followTracker(ctx, answer.Tracker); err != nil {
			return false, fmt.Errorf("the error tracker's machine: %w", err)
		}
	}
	task := answer.Task
	if task == nil || running || report.Task != nil && report.Task.ID == task.ID {
		return running || task != nil, nil
	}
	// Written first: a task that never starts is then reported as one that died.
	if err := writeTask(f.dir, installation.TaskReport{ID: task.ID, State: installation.TaskRunning}); err != nil {
		return true, err
	}
	if err := f.start(ctx, *task); err != nil {
		return true, writeTask(f.dir, installation.TaskReport{ID: task.ID, State: installation.TaskFailed, Detail: "start the update: " + err.Error(), SupportReference: supportref.New()})
	}
	return true, nil
}

func startTask(ctx context.Context, task installation.UpdateTask) error {
	args := []string{"update-task", "--id", task.ID, "--kind", task.Kind, "--to", task.Version}
	if task.ShortStop {
		args = append(args, "--short-stop")
	}
	return runApart(ctx, args...)
}

// runApart runs a pbh command in updateUnit.
func runApart(ctx context.Context, args ...string) error {
	args = append([]string{"--unit=" + updateUnit, "--collect", "--quiet", filepath.Join(defaultBinaries, "pbh")}, args...)
	if output, err := exec.CommandContext(ctx, "systemd-run", args...).CombinedOutput(); err != nil {
		return errors.New(lastLine(string(output)))
	}
	return nil
}

// look refreshes what only this machine can tell the server: a new release and its images, and the room for a second server.
func (f *updateFollower) look(ctx context.Context, busy bool) {
	upgrade, err := upgradeFromSettings()
	if err != nil {
		upgrade = containers.DefaultUpgrade
	}
	f.server.HoldSeconds, f.server.TrafficSteps = int(upgrade.Hold/time.Second), len(upgrade.Steps)+1
	if f.server.Channel == "" {
		f.server.Channel = releaseindex.ChannelStable
	}
	if busy {
		return // it measures itself, and the machine has enough to do
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if time.Since(f.checked) >= roomEvery {
		f.checked = time.Now()
		if room, err := containers.ServerRoom(bounded, f.dir); err == nil {
			f.server.Room = room
		} else {
			fmt.Fprintf(f.out, "the room for an update could not be measured: %s\n", err)
		}
	}
	if time.Since(f.looked) < lookEvery {
		return
	}
	f.looked = time.Now()
	feed, err := defaultFeed()
	if err == nil {
		f.server.Channel = feed.channel
		f.server.Available, err = selfupdate.Latest(bounded, feed.url, tufroot.TrustedRoot, filepath.Join(f.dir, "update", "tuf"), runtime.GOARCH, feed.channel, feed.client)
	}
	if err != nil {
		f.looked = time.Now().Add(roomEvery - lookEvery) // sooner than in an hour
		f.server.ImagesProblem = "The newest release could not be read: " + installation.Line(err.Error(), 300)
		return
	}
	f.server.ImagesProblem = ""
	if selfupdate.Newer(f.server.Available, version) {
		if err := imagesOffered(bounded, feed, f.server.Available); err != nil {
			f.looked = time.Now().Add(roomEvery - lookEvery)
			f.server.ImagesProblem = "The new version cannot be fetched: " + installation.Line(err.Error(), 300)
		}
	}
}

// imagesOffered checks that the images of release target, as its signed package lists them, can be fetched by this machine.
func imagesOffered(ctx context.Context, feed releaseFeed, target string) error {
	scratch, err := os.MkdirTemp("", "paperboat-offered-") // its own: pbh update and the service may look at the same time
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	steps, err := updateStepsIn(feed, scratch, target)
	if err != nil {
		return err
	}
	bundle, err := steps.download(ctx)
	if err != nil {
		return err
	}
	if err := steps.verify(ctx, bundle); err != nil {
		return err
	}
	binary, err := steps.extract(bundle)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(binary), releaseindex.ImagesFile))
	if err != nil {
		return err
	}
	list, err := releaseindex.ParseImages(data, target)
	if err != nil {
		return err
	}
	file, err := loadSettings()
	if err != nil {
		return err
	}
	login, err := registryLogin(file)
	if err != nil {
		return err
	}
	server := list.Images["server"]
	if name := file.Get(installation.ServerImage); name != "" {
		for _, part := range []string{"server", "server-ee"} {
			if imageName(list.Images[part]) == name {
				server = list.Images[part]
			}
		}
	}
	images := []string{server, list.Images["caddy"]}
	here, err := partsHere(file)
	if err != nil {
		return err
	}
	for _, page := range []installation.Part{installation.Console, installation.Admin} {
		if slices.Contains(here, page) {
			images = append(images, list.Images[string(page)])
		}
	}
	for _, image := range images {
		use := login
		if use != nil && !containers.SameRegistry(image, server) {
			use = nil
		}
		if err := containers.ImageOffered(ctx, image, use); err != nil {
			return fmt.Errorf("%s: %w", imageName(image), err)
		}
	}
	return nil
}

func updateTaskCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:    "update-task",
		Short:  "Run one step of an installation update (started by the service)",
		Long:   `Run one task of the installation's update inside the update unit, reporting each step to the server. The service starts this for a backup before an update and for the update itself; run pbh update to update this machine by hand instead.`,
		Hidden: true,
		Args:   noArgsUsage("unexpected update-task arguments"),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			id, _ := cmd.Flags().GetString("id")
			kind, _ := cmd.Flags().GetString("kind")
			target, _ := cmd.Flags().GetString("to")
			shortStop, _ := cmd.Flags().GetBool("short-stop")
			return updateTask(cmd.Context(), updateTaskOptions{dir: dir, id: id, kind: kind, target: target, shortStop: shortStop}, cmd.OutOrStdout())
		},
	}
	command.Flags().String("state-dir", defaultState, "installation state directory")
	command.Flags().String("id", "", "the task's id")
	command.Flags().String("kind", "", "backup or update")
	command.Flags().String("to", "", "release version")
	command.Flags().Bool("short-stop", false, "stop the server before the new one starts")
	return command
}

type updateTaskOptions struct {
	dir, id, kind, target string
	shortStop             bool
}

// updateTask does one task of the installation's update (pbh update-task, inside updateUnit).
func updateTask(ctx context.Context, o updateTaskOptions, out io.Writer) error {
	dir, id, kind, target, shortStop := o.dir, o.id, o.kind, o.target, o.shortStop
	if dir == "" {
		dir = defaultState
	}
	if id == "" || kind != installation.TaskBackup && kind != installation.TaskUpdate {
		return usage("usage: pbh update-task --id ID --kind backup|update --to VERSION")
	}
	say := taskReport(dir, id, target, out)
	fail := func(err error) error { say(installation.TaskFailed, err.Error(), supportref.New()); return err }
	if kind == installation.TaskBackup {
		say(installation.TaskRunning, "Making a backup.", "")
		if err := database.RunScheduled(ctx, out, version, []string{"backup", "auto"}); err != nil {
			return fail(fmt.Errorf("the backup before the update did not work, so nothing was changed: %w", err))
		}
		say(installation.TaskSucceeded, "", "")
		return nil
	}
	unlock, err := beginUpdate(dir)
	if err != nil {
		return fail(err)
	}
	defer unlock()
	if version == target { // a try before this one got that far
		say(installation.TaskSucceeded, "", "")
		return nil
	}
	if err := serverMayAsk(dir, target, time.Now()); err != nil {
		return fail(err)
	}
	server := containers.ServerInstalled(dir)
	if server {
		if err := roomNow(ctx, dir, shortStop); err != nil {
			return fail(err)
		}
	}
	feed, err := defaultFeed()
	if err != nil {
		return fail(err)
	}
	u := unfinishedUpdate{To: target, Task: id, Args: installArgs(dir), Limit: installReleaseTimeout}
	if server {
		upgrade, err := upgradeFromSettings()
		if err != nil {
			return fail(err)
		}
		u.Limit += upgrade.Duration()
		if shortStop {
			u.Args = append(u.Args, "--short-stop")
		}
	}
	steps, err := updateStepsFor(feed, dir, u, say)
	if err != nil {
		return fail(err)
	}
	return runUpdate(ctx, steps)
}

// taskReport keeps what a task says for the server.
func taskReport(dir, id, target string, out io.Writer) func(state, detail, reference string) {
	return func(state, detail, reference string) {
		if doing, step := taskDoing[state]; step {
			state, detail = installation.TaskRunning, doing
		}
		fmt.Fprintf(out, "update %s: %s %s %s\n", target, state, detail, reference)
		if err := writeTask(dir, installation.TaskReport{ID: id, State: state, Detail: detail, SupportReference: reference}); err != nil {
			fmt.Fprintf(out, "keeping what the update says failed: %s\n", err)
		}
	}
}

var taskDoing = map[string]string{"downloading": "Downloading the new version.", "verifying": "Checking its signature.", "swapping": "Installing it.", "checking": "Starting it."}

// roomNow looks at the room once more, right before anything changes.
func roomNow(ctx context.Context, dir string, shortStop bool) error {
	room, err := containers.ServerRoom(ctx, dir)
	if err != nil {
		return fmt.Errorf("the room for a second server could not be measured, so nothing was changed: %w", err)
	}
	const mb = 1_000_000
	if room.DiskNeeded > room.DiskFree {
		return fmt.Errorf("nothing was changed: %w; it needs %d MB, %d MB are free", installation.ErrNoDisk, room.DiskNeeded/mb, room.DiskFree/mb)
	}
	if !shortStop && room.MemoryNeeded > room.MemoryFree {
		return fmt.Errorf("a second server needs %d MB of memory, %d MB are free; nothing was changed. Free some, or update with a short stop", room.MemoryNeeded/mb, room.MemoryFree/mb)
	}
	return nil
}

// startInstallationUpdate is `pbh update` on the server's machine: the server leads the update of every machine, and this follows it.
// reached is false when the server does not answer; then only this machine can be updated.
func startInstallationUpdate(ctx context.Context, dir, target string, shortStop bool, out io.Writer) (reached bool, err error) {
	m, err := containers.LoadMachine(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	feed, err := defaultFeed()
	if err != nil {
		return true, err
	}
	offered, cancel := context.WithTimeout(ctx, 5*time.Minute)
	err = imagesOffered(offered, feed, target) // the server only knows about the newest version's
	cancel()
	if err != nil {
		return true, withMessage("release "+target+" cannot be fetched, so nothing was changed: "+err.Error(), err)
	}
	random := make([]byte, 16)
	_, _ = rand.Read(random) // never fails
	start := installation.UpdateStart{RunID: "upd_" + hex.EncodeToString(random), Version: target, ShortStop: shortStop}
	run, err := m.StartUpdate(ctx, dir, start)
	var refused containers.UpdateRefused
	var answered containers.ResponseError
	switch {
	case errors.As(err, &refused) && refused.Code == "needs_short_stop":
		return true, commandError(refused.Message + " Run pbh update --short-stop for that.")
	case errors.As(err, &refused):
		return true, commandError(refused.Message)
	case errors.As(err, &answered) && answered.Status < 500:
		return true, err
	case err != nil:
		return false, nil
	}
	fmt.Fprintln(out, "The server updates every machine by itself. You can close this; the admin panel shows it too, under Settings, Updates.")
	said := map[int]string{}
	for {
		for i, step := range run.Steps {
			line := strings.TrimSpace(step.Name + ": " + step.State + " " + step.Message)
			if step.State != "waiting" && said[i] != line {
				said[i] = line
				fmt.Fprintln(out, line)
			}
		}
		switch run.State {
		case "running":
		case "done":
			fmt.Fprintf(out, "Every machine runs %s.\n", target)
			return true, nil
		default:
			return true, commandError("the update stopped. In the admin panel, open Settings, Updates to see where, and choose Retry")
		}
		if pause(ctx, askWhileBusy); ctx.Err() != nil {
			fmt.Fprintln(out, "The update goes on without this command. The admin panel shows it under Settings, Updates.")
			return true, nil
		}
		if next, err := m.StartUpdate(ctx, dir, start); err == nil { // the server may be changing over right now
			run = next
		}
	}
}
