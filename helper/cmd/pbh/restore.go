package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

// `pbh restore` brings a Paperboat back on a new machine, or takes the one on this machine back in time. The order on a new machine is
// the one of GitLab, Coolify and Home Assistant: the same version, the data, the keys, a check, and the names last.

type restoreOptions struct {
	to, from, keyFile, tls string
	yes, undo              bool
}

func restoreCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:   "restore",
		Short: "Bring Paperboat back from a backup, or take it back in time (--to)",
		Long: `On a new machine: bring a Paperboat back from the backups pbh made, or from a database that somebody else runs and
restored. It asks where they are and for the recovery key, installs the version that made the backup, starts the server and
checks it before the restore counts; only then this machine takes over. Switch the old machine off first. Without questions:
--from names a file with the PAPERBOAT_BACKUP_TO_ settings of the place, or with PAPERBOAT_DATABASE_DSN.
On a machine that runs Paperboat, --to takes its database back in time. The present one comes back when the server does not
work with the earlier one, and is kept for a week otherwise. Files are not part of either. Needs root (it re-runs itself with sudo).`,
		Example: `  pbh restore
  pbh restore --to '2026-12-22 14:30'`,
		Args: func(cmd *cobra.Command, args []string) error {
			from, _ := cmd.Flags().GetString("from")
			keyFile, _ := cmd.Flags().GetString("recovery-key-file")
			if len(args) != 0 || (from == "") != (keyFile == "") {
				return usage("use pbh restore, pbh restore --to TIME, or pbh restore --from FILE --recovery-key-file FILE")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			to, _ := cmd.Flags().GetString("to")
			from, _ := cmd.Flags().GetString("from")
			keyFile, _ := cmd.Flags().GetString("recovery-key-file")
			tls, _ := cmd.Flags().GetString("tls")
			yes, _ := cmd.Flags().GetBool("yes")
			undo, _ := cmd.Flags().GetBool("undo")
			return restoreCommand(cmd.Context(), restoreOptions{to: to, from: from, keyFile: keyFile, tls: tls, yes: yes, undo: undo}, cmd.OutOrStdout())
		},
	}
	command.Flags().String("to", "", "the moment to return to, in this machine's time, such as '2026-12-22 14:30'; latest is the newest state")
	command.Flags().String("from", "", "on a new machine, without questions: a file with the backup place's settings, or with "+databaseSetting)
	command.Flags().String("recovery-key-file", "", "with --from: the file with the recovery key")
	command.Flags().Bool("yes", false, "do not ask before the database is replaced")
	command.Flags().Bool("undo", false, "return to what was here before a restore that was cut off")
	command.Flags().String("tls", "", "as in pbh apply")
	return command
}

func restoreCommand(ctx context.Context, o restoreOptions, out io.Writer) error {
	at, err := parseMoment(o.to, time.Now())
	if err != nil {
		return usage(err.Error())
	}
	if os.Geteuid() != 0 {
		return elevatedHere(ctx, out)
	}
	if err := servicePackageReady(filepath.Join(defaultBinaries, "pbh")); err != nil {
		return err
	}
	if o.undo {
		return undoRestore(ctx, defaultState, out)
	}
	if err := database.Unfinished(); err != nil {
		return withMessage("a restore was cut off here: run pbh restore --undo first", err)
	}
	file, err := settings.Load(settingsPath)
	switch {
	case err == nil && (containers.ServerInstalled(defaultState) || databaseAlone(file)):
		if o.from != "" {
			return commandError("a Paperboat runs on this machine. --from is for a new one; to go back in time here, use --to")
		}
		if o.to == "" {
			return usage("a Paperboat runs on this machine. Say how far to go back: pbh restore --to '2026-12-22 14:30'")
		}
		return goBack(ctx, defaultState, file, at, o.yes, out)
	case !errors.Is(err, os.ErrNotExist):
		return commandError(settingsPath + " is there already. A restore needs a machine without a Paperboat: move that file away, or run pbh uninstall --remove-data")
	}
	r := restore{dir: defaultState, tls: o.tls, at: at, ask: terminalAsker(ctx, out), out: out}
	if o.from != "" {
		if r.given, err = settings.Load(o.from); err != nil {
			return commandError(err.Error())
		}
		text, err := settings.ReadBounded(o.keyFile)
		if err != nil {
			return commandError("the recovery key could not be read: " + err.Error())
		}
		if r.key, err = database.ParseRecoveryKey(string(text)); err != nil {
			return commandError(err.Error())
		}
		return r.run(ctx)
	}
	if !isTerminal(os.Stdin) {
		return usage("without a terminal use pbh restore --from FILE --recovery-key-file FILE")
	}
	r.interactive, r.pick = true, o.to == ""
	if r.given, err = settings.Parse(""); err != nil {
		return err
	}
	return stopped(r.run(ctx))
}

// parseMoment reads a time as people write it; the zero time is the newest state.
func parseMoment(text string, now time.Time) (time.Time, error) {
	if text = strings.TrimSpace(text); text == "" || text == "latest" {
		return time.Time{}, nil
	}
	for _, layout := range []string{"2006-01-02 15:04", time.DateTime, time.RFC3339} {
		at, err := time.ParseInLocation(layout, text, now.Location())
		if err != nil {
			continue
		}
		if at.After(now) {
			return at, errors.New("this moment is still to come")
		}
		return at, nil
	}
	return time.Time{}, errors.New("write the moment such as 2026-12-22 14:30")
}

func shownMoment(at time.Time) string {
	if at.IsZero() {
		return "the newest state"
	}
	return at.Local().Format("2006-01-02 15:04:05 MST")
}

// restore is one run on a new machine.
type restore struct {
	dir, tls    string
	given       *settings.File // where the backups are, or the database that somebody else brought back
	key         database.RecoveryKey
	at          time.Time
	interactive bool
	pick        bool // the moment is chosen from the list
	ask         asker
	out         io.Writer
}

func (r *restore) run(ctx context.Context) error {
	fmt.Fprintln(r.out, "Turn the old machine off first. Both must never run at once.")
	elsewhere := r.given.Get(databaseSetting)+r.given.Get(databaseSetting+"_FILE") != ""
	if r.interactive {
		if shellProxy != "" {
			if err := setProxy(r.given, shellProxy); err != nil {
				return err
			}
			fmt.Fprintln(r.out, "Internet proxy, found in your shell:", shownProxy(r.given))
		}
		where, err := r.ask.choose("What do you want to restore from?", "", "backups", []selector.Item{{ID: "backups", Title: "Backups made by pbh"},
			{ID: "database", Title: "A database I already have"}})
		if err != nil {
			return err
		}
		if elsewhere = where == "database"; elsewhere {
			if err := r.askDatabase(ctx); err != nil {
				return err
			}
		}
		for wrong := ""; ; {
			text, err := r.ask.secret("What is your recovery key?", "It starts with pbrk-. You got it when you turned on backups.", wrong)
			if err != nil {
				return err
			}
			if r.key, err = database.ParseRecoveryKey(text); err == nil {
				break
			}
			wrong = err.Error()
		}
	}
	if elsewhere {
		return r.fromDatabase(ctx)
	}
	return r.fromBackups(ctx)
}

func (r *restore) askDatabase(ctx context.Context) error {
	for wrong := ""; ; {
		value, err := r.ask.secret(databaseQuestion, databaseForm, wrong)
		if err != nil {
			return err
		}
		if err = r.ask.tryDatabase(ctx, value); err == nil {
			return r.given.Set(databaseSetting, value)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		wrong = err.Error()
	}
}

func (r *restore) fromBackups(ctx context.Context) error {
	fmt.Fprintln(r.out, "Preparing the database")
	if _, err := installDatabase(ctx, r.out); err != nil {
		return withMessage("the database could not be set up: "+err.Error(), err)
	}
	var points []database.Point
	var backups database.Backups
	look := func(ctx context.Context, b database.Backups) (err error) {
		backups = b
		points, err = database.Points(ctx, r.out, b, r.key)
		return err
	}
	if r.interactive {
		if err := r.ask.place(ctx, r.given, false, look); err != nil {
			return err
		}
	} else {
		b, err := database.ParseBackups(r.given.Value)
		if err != nil {
			return commandError(err.Error())
		}
		if len(b.Places) == 0 {
			return commandError("the file given with --from names no place of the backups (" + installation.BackupToPrefix + "TYPE) and no database (" + databaseSetting + ")")
		}
		if err := look(ctx, b); err != nil {
			return withMessage("the backups could not be read: "+err.Error(), err)
		}
	}
	if r.pick {
		if err := r.choosePoint(points); err != nil {
			return err
		}
	}
	fmt.Fprintf(r.out, "Restoring %s. Files are not included.\n", shownMoment(r.at))
	restored, err := database.Restore(ctx, r.out, backups, r.key, r.at)
	if err != nil {
		return withMessage("the database could not be restored: "+err.Error(), err)
	}
	if err := r.goOn(ctx, restored); err != nil {
		back := context.WithoutCancel(ctx)
		if unfinished := database.Unfinished(); unfinished == nil {
			return err // it was accepted: the restored Paperboat stays
		}
		return errors.Join(err, restored.Undo(back, r.out))
	}
	return nil
}

func (r *restore) choosePoint(points []database.Point) error {
	rows := []selector.Item{{ID: "latest", Title: "The newest"}}
	for i, p := range points {
		rows = append(rows, selector.Item{ID: strconv.Itoa(i), Title: shownMoment(p.Time), Description: describePoint(p)})
	}
	rows = append(rows, selector.Item{ID: "own", Title: "Another moment"})
	chosen, err := r.ask.choose("Which state do you want back?", "Newest backup: "+describePoint(points[0])+".", "latest", rows)
	switch {
	case err != nil:
		return err
	case chosen == "latest":
		return nil
	case chosen == "own":
		text, err := r.ask.text("Which moment do you want back?", "In this machine's time, such as 2026-12-22 14:30.", "", func(v string) error {
			_, err := parseMoment(v, time.Now())
			return err
		})
		if err != nil {
			return err
		}
		r.at, err = parseMoment(text, time.Now())
		return err
	}
	i, err := strconv.Atoi(chosen)
	if err == nil {
		r.at = points[i].Time
	}
	return err
}

func describePoint(p database.Point) string {
	var known []string
	for _, n := range []struct {
		count     int
		one, many string
	}{{p.People, "person", "people"}, {p.Computers, "computer", "computers"}} {
		switch {
		case n.count == 1:
			known = append(known, "1 "+n.one)
		case n.count >= 0:
			known = append(known, fmt.Sprintf("%d %s", n.count, n.many))
		}
	}
	return strings.Join(append(known, "version "+p.Release), ", ")
}

// goOn starts what the restored database belongs to, looks whether it works, and only then gives up the way back.
func (r *restore) goOn(ctx context.Context, restored *database.Restored) error {
	bundle := restored.Bundle
	file, err := settings.Parse(string(bundle.Files[settingsPath]))
	if err != nil {
		return err
	}
	here, err := partsHere(file)
	if err != nil {
		return withMessage("the backup has no settings of a server", err)
	}
	if !slices.Contains(here, installation.Database) {
		// The database had a machine of its own, and so its own settings, which are not in it.
		alone := databaseAlone(r.given)
		if r.interactive {
			answer, err := r.ask.choose("Is the server still running on another machine?", "", "", yesOrNo("Yes, restore only the database", "No, restore everything"))
			if err != nil {
				return err
			}
			alone = answer == "yes"
		}
		if alone {
			return r.databaseAlone(ctx, restored)
		}
		for _, s := range r.given.All() {
			if strings.HasPrefix(s.Name, backupPrefix) {
				if err := file.Set(s.Name, s.Value); err != nil {
					return err
				}
			}
		}
		here = append(here, installation.Database)
		slices.SortFunc(here, inOrder)
		if err := errors.Join(file.Set(databaseSetting, ""), file.Set(installation.PartsHere, partNames(here))); err != nil {
			return err
		}
	}
	if err := r.start(ctx, bundle, file); err != nil {
		return err
	}
	fmt.Fprintln(r.out, "The restored server works. From here on it is the one that counts.")
	if err := restored.Accept(ctx, r.out); err != nil {
		err = withMessage("the restored Paperboat could not be taken over: "+err.Error(), err)
		if database.Unfinished() != nil { // the database goes back, so what runs on it goes first
			err = errors.Join(err, r.takeBack(ctx, bundle))
		}
		return err
	}
	return r.finish(ctx)
}

func (r *restore) databaseAlone(ctx context.Context, restored *database.Restored) error {
	if err := r.given.Set(installation.PartsHere, string(installation.Database)); err != nil {
		return err
	}
	if r.interactive {
		if err := r.ask.address(ctx, r.given); err != nil {
			return err
		}
		if err := r.ask.clients(ctx, r.given); err != nil {
			return err
		}
	}
	if _, _, err := databaseClients(r.given); err != nil {
		return err
	}
	if err := errors.Join(keepNoTelemetry(r.given), r.given.Save(settingsPath)); err != nil {
		return err
	}
	if err := restored.Accept(ctx, r.out); err != nil {
		return withMessage("the restored database could not be taken over: "+err.Error(), err)
	}
	return runApply(ctx, r.out, r.flags()...)
}

// fromDatabase brings back a Paperboat whose database somebody else runs, and restored if it had to be.
func (r *restore) fromDatabase(ctx context.Context) error {
	value, err := r.given.Value(databaseSetting)
	if err != nil {
		return commandError(err.Error())
	}
	image := ""
	if err := releaseImages(map[string]*string{"server": &image}); err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "paperboat-restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	access := containers.DatabaseAccess{Image: image, DSNFile: filepath.Join(scratch, "dsn")}
	connection, err := reachDatabase(ctx, value, true, func(name string, data []byte) (string, error) {
		path := filepath.Join(scratch, name)
		access.Files = append(access.Files, path)
		return path, os.WriteFile(path, data, 0o600)
	})
	if err != nil {
		return err
	}
	if err := os.WriteFile(access.DSNFile, []byte(connection), 0o600); err != nil {
		return err
	}
	locked, err := containers.Recovery(ctx, access)
	if err != nil {
		return withMessage("the keys and settings could not be read from the database: "+err.Error(), err)
	}
	bundle, err := r.key.Open(locked)
	if err != nil {
		return withMessage(err.Error(), err)
	}
	file, err := settings.Parse(string(bundle.Files[settingsPath]))
	if err != nil {
		return err
	}
	keys, err := r.key.MachineKeys()
	if err != nil {
		return err
	}
	here, err := partsHere(file)
	if err != nil {
		return withMessage("the database has no settings of a server", err)
	}
	here = slices.DeleteFunc(here, func(p installation.Part) bool { return p == installation.Database })
	if err := errors.Join(dropBackups(file), file.Set(databaseSetting, value), file.Set(installation.PartsHere, partNames(here)), saveMachineKeys(keys)); err != nil {
		return err
	}
	if err := r.start(ctx, bundle, file); err != nil {
		return err
	}
	return r.finish(ctx)
}

// takeBack stops the server that start may have left running and removes the files start wrote, before the database under them goes.
func (r *restore) takeBack(ctx context.Context, bundle database.Bundle) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), serverRollbackTimeout)
	defer cancel()
	var errs []error
	if containers.ServerInstalled(r.dir) {
		errs = append(errs, takeServerAway(ctx, r.dir))
	}
	for path := range bundle.Files {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// start writes the files of the old machine, takes the version they belong to and starts its server. What it wrote goes again when
// the server does not work, so that the restore can be tried again.
func (r *restore) start(ctx context.Context, bundle database.Bundle, file *settings.File) (err error) {
	if err := r.newAddress(file); err != nil {
		return err
	}
	if err := keepNoTelemetry(file); err != nil {
		return err
	}
	bundle.Files[settingsPath] = []byte(file.Text())
	if err := bundle.Write(filepath.Dir(settingsPath), r.dir); err != nil {
		return withMessage(err.Error(), err)
	}
	// Only from here: a refusal to write means that the files there are somebody else's.
	defer func() {
		if err != nil {
			err = errors.Join(err, r.takeBack(ctx, bundle))
		}
	}()
	if err := r.waitForFiles(file); err != nil {
		return err
	}
	if err := takeRelease(ctx, r.dir, bundle.Release, r.out); err != nil {
		return withMessage("version "+bundle.Release+", which made this backup, could not be installed: "+err.Error(), err)
	}
	return runApply(ctx, r.out, append([]string{"--restoring"}, r.flags()...)...)
}

// waitForFiles gives the owner the chance to put the old storage folder back before anything uses the new one.
func (r *restore) waitForFiles(file *settings.File) error {
	if !storageIn(file) {
		return nil
	}
	folder := containers.StorageFolder(r.dir)
	if !r.interactive {
		fmt.Fprintf(r.out, "The files are not in the backup. If you kept the old machine's folder, stop Paperboat and put it at %s.\n", folder)
		return nil
	}
	_, err := r.ask.choose("Copy your files from the old machine", "Copy "+folder+" to the same place on this machine. Without it, recordings and files are missing.", "go",
		[]selector.Item{{ID: "go", Title: "Continue"}})
	return err
}

// newAddress: the old machine's address is wrong here.
func (r *restore) newAddress(file *settings.File) error {
	old, next := file.Get(installation.Address), r.given.Get(installation.Address)
	if old != "" && next == "" && r.interactive {
		var err error
		if next, err = r.ask.text("What is this machine's address?", "Leave it empty to find the public one automatically. The old one was "+old+".", "", func(v string) error {
			if v = strings.TrimSpace(v); v != "" && !installation.ValidAddress(v) {
				return errors.New("write an address or a name")
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return file.Set(installation.Address, strings.TrimSpace(next))
}

func (r *restore) flags() []string {
	if r.tls == "" {
		return nil
	}
	return []string{"--tls", r.tls}
}

// finish is a normal apply: this machine takes its place in the installation, its names move here, and the backups go on.
func (r *restore) finish(ctx context.Context) error {
	if err := runApply(ctx, r.out, append([]string{"--keep-websites"}, r.flags()...)...); err != nil {
		return withMessage("your Paperboat is restored and its server runs, but the last step did not finish. The reason stands above. Point its names at this machine and run pbh apply; the backups start with it", err)
	}
	fmt.Fprintln(r.out, "Your Paperboat is back. Computers and phones reconnect by themselves. To move on to the newest version run pbh update.")
	return nil
}

// runApply runs the installed pbh, which may be another version than this one. Replaced by tests.
var runApply = func(ctx context.Context, out io.Writer, flags ...string) error {
	cmd := exec.CommandContext(ctx, filepath.Join(defaultBinaries, "pbh"), append([]string{"apply"}, flags...)...)
	cmd.Stdout, cmd.Stderr = out, os.Stderr
	return cmd.Run()
}

// takeRelease puts pbh of the version target in place of this one, checked like an update. Replaced by tests.
var takeRelease = func(ctx context.Context, dir, target string, out io.Writer) error {
	if target == version {
		return nil
	}
	fmt.Fprintf(out, "Installing version %s, which made this backup.\n", target)
	feed, err := defaultFeed()
	if err != nil {
		return err
	}
	steps, err := updateStepsIn(feed, filepath.Join(dir, "update"), target)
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
	return placeRelease(binary)
}

// goBack returns the database of this machine to an earlier moment. The settings and keys stay as they are.
func goBack(ctx context.Context, dir string, file *settings.File, at time.Time, yes bool, out io.Writer) error {
	if !databaseIn(file) {
		return commandError("pbh does not run your database, so it cannot take it back in time: whoever runs it can")
	}
	if b, err := backupsIn(file); err != nil {
		return err
	} else if b.Schedule == "" {
		return commandError("there are no backups to go back to: " + installation.BackupToPrefix + "TYPE names no place")
	}
	if !yes {
		if !isTerminal(os.Stdin) {
			return usage("say --yes to replace the database without a question")
		}
		answer, err := terminalAsker(ctx, out).choose("Go back to "+shownMoment(at)+"?", "Everything that changed after it is taken back for everybody. Paperboat is away for a few minutes. The present database is kept for a week.", "no",
			yesOrNo("Yes, go back", "No"))
		if err != nil || answer != "yes" {
			return stopped(errors.Join(err, notWanted(answer)))
		}
	}
	server := containers.ServerInstalled(dir)
	stop := func(ctx context.Context) error {
		if !server {
			return nil
		}
		if _, err := stopServices(ctx, systemctlCommand, systemUnitDir); err != nil {
			return err
		}
		return containers.StopServer(ctx, dir)
	}
	start := func(ctx context.Context) error {
		trackerAgain(ctx, dir, file, out)
		return startAgain(ctx, dir, server, out)
	}
	return goBackWith(ctx, out, stop, start, func(ctx context.Context) (turned, error) { return database.GoBack(ctx, out, at) })
}

// remakeTracker is replaced by tests (it needs a PostgreSQL).
var remakeTracker = database.TrackerAgain

// trackerAgain makes the error tracker's database when the moment the database went back to had none. Without it Paperboat runs
// all the same.
func trackerAgain(ctx context.Context, dir string, file *settings.File, out io.Writer) {
	away, err := trackerAway(dir, file)
	if err == nil && away == nil && !trackerIn(file) {
		return
	}
	if err := errors.Join(err, remakeTracker(ctx)); err != nil {
		fmt.Fprintf(out, "The error tracker's database could not be made again: %v. Run pbh apply to try it once more.\n", err)
	} else if away != nil {
		fmt.Fprintf(out, "The error tracker runs on %s. If it was added after that moment, restart that machine once.\n", away.Address)
	}
}

func notWanted(answer string) error {
	if answer == "yes" {
		return nil
	}
	return commandError("Stopped. Nothing was changed.")
}

// turned is a database that went back and can still return.
type turned interface {
	Accept(context.Context, io.Writer) error
	Undo(context.Context, io.Writer) error
}

// goBackWith keeps the present state until the server works with the earlier one, and returns to it when it does not.
func goBackWith(ctx context.Context, out io.Writer, stop, start func(context.Context) error, turn func(context.Context) (turned, error)) error {
	later := context.WithoutCancel(ctx) // whatever happens, a server runs in the end
	if err := stop(ctx); err != nil {
		return errors.Join(withMessage("the server did not stop, so nothing was changed", err), start(later))
	}
	restored, err := turn(ctx)
	if err != nil {
		return errors.Join(withMessage("the database did not go back: "+err.Error()+". The present one is in use again", err), start(later))
	}
	if err := start(ctx); err != nil {
		err = withMessage("the server does not work with the database of that moment", err)
		return errors.Join(err, stop(later), restored.Undo(later, out), start(later))
	}
	if err := restored.Accept(later, out); err != nil {
		return withMessage("the database went back and the server runs, but: "+err.Error(), err)
	}
	fmt.Fprintln(out, "Done. The database from before is kept for a week.")
	return nil
}

// startAgain starts the server and waits until it is ready; without one here there is nothing to start.
func startAgain(ctx context.Context, dir string, server bool, out io.Writer) error {
	if !server {
		return nil
	}
	c, err := containers.LoadServerConfig(dir)
	if err != nil {
		return err
	}
	since := time.Now()
	if err := restartService(ctx, dir); err != nil {
		return err
	}
	_, err = waitServerReady(ctx, dir, c.Images.Server, since, serverInstallTimeout+containers.MigrateTimeout, out)
	return err
}

// undoRestore ends a restore that was cut off, by a restart of the machine for example.
func undoRestore(ctx context.Context, dir string, out io.Writer) error {
	if database.Unfinished() == nil {
		return commandError("there is no unfinished restore on this machine")
	}
	server, fresh := containers.ServerInstalled(dir), database.UnfinishedOnNew()
	if server {
		if _, err := stopServices(ctx, systemctlCommand, systemUnitDir); err != nil {
			return err
		}
		if err := containers.StopServer(ctx, dir); err != nil {
			return err
		}
	}
	if err := new(database.Restored).Undo(ctx, out); err != nil {
		return withMessage("the database could not be returned: "+err.Error(), err)
	}
	if fresh {
		fmt.Fprintln(out, "The restored database is gone from this machine; the backups are as they were. To try again run pbh uninstall --remove-data, then the install command, then pbh restore.")
		return nil
	}
	fmt.Fprintln(out, "The database from before the restore is back.")
	return startAgain(ctx, dir, server, out)
}
