package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/selector"
)

func yesOrNo(yes, no string) []selector.Item {
	return []selector.Item{{ID: "yes", Title: yes}, {ID: "no", Title: no}}
}

// backups asks when the database is copied and where to. The place is tried before it is kept.
func (a asker) backups(ctx context.Context, file *settings.File) error {
	next, err := settings.Parse(file.Text()) // Esc in between changes nothing
	if err != nil {
		return err
	}
	if err := a.schedule(next); err != nil {
		return err
	}
	if next.Get(installation.BackupSchedule) != "none" {
		if err := a.place(ctx, next, a.testPlace); err != nil {
			return err
		}
	}
	*file = *next
	return nil
}

func (a asker) schedule(file *settings.File) error {
	selected := file.Get(installation.BackupSchedule)
	if selected == "" {
		selected = "daily"
	} else if !slices.Contains([]string{"none", "hourly", "daily", "weekly"}, selected) {
		selected = "own"
	}
	when, err := a.choose("How often should the database be backed up?", "Accounts, computers and settings. Files are not included.", selected, []selector.Item{
		{ID: "daily", Title: "Every day"}, {ID: "hourly", Title: "Every hour"}, {ID: "weekly", Title: "Every week"}, {ID: "own", Title: "Custom schedule"},
		{ID: "none", Title: "Never", Description: "If this disk dies, everything is lost"},
	})
	if err != nil {
		return err
	}
	if when == "none" {
		fmt.Fprintln(a.out, "No backups: if this disk dies, everything is lost.")
		return errors.Join(dropBackups(file), file.Set(installation.BackupSchedule, "none"))
	}
	if when == "own" {
		initial := file.Get(installation.BackupSchedule)
		if selected != "own" {
			initial = "0 */6 * * *"
		}
		if when, err = a.text("When should backups run?", "A cron schedule, such as 0 */6 * * * for every six hours.", initial, goodSchedule); err != nil {
			return err
		}
	}
	every := "no"
	if file.Get(installation.BackupAnySecond) == "true" {
		every = "yes"
	}
	if every, err = a.choose("Also save every change between backups?", "You can then go back to any second.", every,
		yesOrNo("Yes", "No")); err != nil {
		return err
	}
	days, second := file.Get(installation.BackupKeepDays), ""
	if every == "yes" {
		second = "true"
	}
	if days == "" {
		if days = "14"; second != "" {
			days = "28"
		}
	}
	if days, err = a.text("How many days should backups be kept?", "", days, func(v string) error {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err != nil || n < 1 || n > 3650 {
			return errors.New("write a number of days from 1 to 3650")
		}
		return nil
	}); err != nil {
		return err
	}
	return errors.Join(file.Set(installation.BackupSchedule, strings.TrimSpace(when)), file.Set(installation.BackupAnySecond, second),
		file.Set(installation.BackupKeepDays, strings.TrimSpace(days)))
}

func goodSchedule(v string) error {
	_, err := database.ParseBackups(func(name string) (string, error) {
		return map[string]string{installation.BackupSchedule: strings.TrimSpace(v), installation.BackupToPrefix + "TYPE": "disk", installation.BackupToPrefix + "DIR": "/mnt"}[name], nil
	})
	return err
}

// place asks where the backups are until try accepts it.
func (a asker) place(ctx context.Context, file *settings.File, try func(context.Context, database.Backups) error) error {
	about, kind := "", file.Get(installation.BackupToPrefix+"TYPE")
	for {
		var rows []selector.Item
		for _, t := range database.PlaceTypes {
			rows = append(rows, selector.Item{ID: t, Title: placeLabels[t], Description: placeAbout[t]})
		}
		next, err := a.choose("Where should backups be stored?", about, kind, rows)
		if err != nil {
			return err
		}
		if next != kind {
			if err := dropSettings(file, func(name string) bool { return strings.HasPrefix(name, installation.BackupToPrefix) }); err != nil {
				return err
			}
		}
		kind = next
		if err := file.Set(installation.BackupToPrefix+"TYPE", kind); err != nil {
			return err
		}
		for _, field := range fieldsOf(kind) {
			if err := a.field(file, installation.BackupToPrefix, field, ""); err != nil {
				return err
			}
		}
		if kind == "sftp" {
			if err = a.confirmHost(ctx, file); err != nil && !errors.As(err, new(hostUnknown)) {
				return err
			}
		}
		var b database.Backups
		if err == nil {
			b, err = database.ParseBackups(file.Value)
		}
		if err == nil {
			fmt.Fprintln(a.out, "Checking the backup place")
			err = try(ctx, b)
		}
		if err == nil || ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		about = "That did not work: " + err.Error() + ". Check the answers."
	}
}

// field asks for one setting; about stands below the question when there is something to say.
func (a asker) field(file *settings.File, prefix string, field database.PlaceField, about string) error {
	name := prefix + field.Name
	if field.Name == "PATH_STYLE" {
		return a.pathStyle(file, prefix)
	}
	title := field.Help
	if about == "" {
		about = field.Hint
	}
	good := func(v string) error {
		if field.Needed && strings.TrimSpace(v) == "" {
			return errors.New("this answer is needed")
		}
		return nil
	}
	switch {
	case field.Multiline:
		path, err := a.text(title, strings.TrimPrefix(about+" Enter the path of the file, such as /root/key.", " "), file.Get(name+"_FILE"), func(v string) error {
			if err := good(v); err != nil {
				return err
			}
			_, err := settings.ReadBounded(strings.TrimSpace(v))
			return err
		})
		if err != nil {
			return err
		}
		return file.Set(name+"_FILE", strings.TrimSpace(path))
	case field.Secret:
		now, err := file.Value(name)
		if err != nil {
			now = ""
		}
		for {
			if now != "" && about == "" {
				about = "Leave it empty to keep the present one."
			}
			answer, err := a.secret(title, about, "")
			if err != nil {
				return err
			}
			if answer != "" {
				return file.Set(name, answer)
			}
			if now != "" {
				return nil
			}
		}
	}
	if !field.Needed && about == "" {
		about = "Optional."
	}
	answer, err := a.text(title, about, file.Get(name), good)
	if err != nil {
		return err
	}
	return file.Set(name, strings.TrimSpace(answer))
}

// hostUnknown is an SFTP server that did not answer, or whose key the person did not recognize.
type hostUnknown struct{ error }

// confirmHost shows the key the SFTP server answers with: the backups go to whoever has it, so a person looks at it once.
func (a asker) confirmHost(ctx context.Context, file *settings.File) error {
	host, port := file.Get(installation.BackupToPrefix+"HOST"), 22
	if text := file.Get(installation.BackupToPrefix + "PORT"); text != "" {
		var err error
		if port, err = strconv.Atoi(text); err != nil {
			return hostUnknown{errors.New("the port is not a number")}
		}
	}
	key, fingerprint, err := a.hostKey(ctx, host, port)
	if err != nil {
		return hostUnknown{err}
	}
	if key == file.Get(installation.BackupToPrefix+"HOST_KEY") {
		return nil
	}
	kind, _, _ := strings.Cut(key, " ")
	answer, err := a.choose("Is this the right key for "+host+"?", kind+" "+fingerprint+". To compare, run this on "+host+": for k in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf $k; done", "",
		yesOrNo("Yes", "No"))
	if err != nil {
		return err
	}
	if answer != "yes" {
		return hostUnknown{errors.New("the key of " + host + " is another one, so somebody else may be answering")}
	}
	return file.Set(installation.BackupToPrefix+"HOST_KEY", key)
}

// tryPlace writes to the place, reads it back and deletes it. A machine without keys has no backups yet, so any key does.
func tryPlace(ctx context.Context, b database.Backups) error {
	keys, err := loadMachineKeys()
	if errors.Is(err, os.ErrNotExist) {
		var recovery database.RecoveryKey
		if recovery, err = database.NewRecoveryKey(); err == nil {
			keys, err = recovery.MachineKeys()
		}
	}
	if err != nil {
		return err
	}
	return database.TestPlace(ctx, b, keys)
}
