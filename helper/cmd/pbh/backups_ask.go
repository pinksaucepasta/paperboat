package main

import (
	"context"
	"errors"
	"fmt"
	"os"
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

// backups asks where the copies of the database go. When, and for how long, is set in the admin panel. The place is tried before it
// is kept.
func (a asker) backups(ctx context.Context, file *settings.File) error {
	next, err := settings.Parse(file.Text()) // Esc in between changes nothing
	if err != nil {
		return err
	}
	if err := a.place(ctx, next, true, a.testPlace); err != nil {
		return err
	}
	*file = *next
	return nil
}

// place asks where the backups are until try accepts it; orNone also offers to have none.
func (a asker) place(ctx context.Context, file *settings.File, orNone bool, try func(context.Context, database.Backups) error) error {
	kind := file.Get(installation.BackupToPrefix + "TYPE")
	for {
		var rows []selector.Item
		for _, t := range database.PlaceTypes {
			rows = append(rows, selector.Item{ID: t, Title: placeLabels[t], Description: placeAbout[t]})
		}
		about := ""
		if orNone {
			about = "The database: accounts, computers and settings, not files. Every day, kept for 14 days; change that in the admin panel."
			rows = append(rows, selector.Item{ID: database.NoPlace, Title: "Nowhere", Description: "If this disk dies, everything is lost"})
		}
		next, err := a.choose("Where should backups be stored?", about, kind, rows)
		if err != nil {
			return err
		}
		if next == database.NoPlace {
			fmt.Fprintln(a.out, "No backups: if this disk dies, everything is lost.")
			return errors.Join(dropBackups(file), file.Set(installation.BackupToPrefix+"TYPE", next))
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
			if err := a.field(file, installation.BackupToPrefix, field); err != nil {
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
		a.refuse("That did not work: " + sentence(err.Error()) + " Check the answers.")
	}
}

// field asks for one setting.
func (a asker) field(file *settings.File, prefix string, field database.PlaceField) error {
	name := prefix + field.Name
	if field.Name == "PATH_STYLE" {
		return a.pathStyle(file, prefix)
	}
	title, about := field.Help, field.Hint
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
