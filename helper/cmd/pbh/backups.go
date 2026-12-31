package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/helper/internal/steps"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

const backupPrefix = "PAPERBOAT_BACKUP_"

// Replaced by tests: they change the machine.
var (
	setBackups      = database.SetBackups
	loadMachineKeys = database.LoadMachineKeys
	saveMachineKeys = database.SaveMachineKeys
	saveRecovery    = containers.SaveRecovery
)

// backupsIn is what the settings file says about backups, with every name checked: a typo would otherwise only show in a restore.
func backupsIn(file *settings.File) (database.Backups, error) {
	for _, s := range file.All() {
		name := strings.TrimSuffix(s.Name, "_FILE")
		if !strings.HasPrefix(name, backupPrefix) {
			continue
		}
		if !databaseIn(file) {
			return database.Backups{}, commandError(fmt.Sprintf("%s: line %d: %s: pbh backs up only a database it runs on this machine; back up your external database yourself, and take this line out", settingsPath, s.Line, s.Name))
		}
		if !database.KnownBackupSetting(name) {
			return database.Backups{}, commandError(fmt.Sprintf("%s: line %d: there is no setting %s", settingsPath, s.Line, s.Name))
		}
	}
	b, err := database.ParseBackups(file.Value)
	if err != nil {
		return b, commandError(settingsPath + ": " + err.Error())
	}
	return b, nil
}

// errNoRecoveryKey: nobody would see a key that is made while an update runs.
var errNoRecoveryKey = commandError("there is no recovery key yet, so the backups are not set up: run pbh apply on this machine, which shows it")

// machineKeys are the keys this machine locks and encrypts with: the ones it has, the given ones of the database's machine, or new
// ones, whose recovery key is shown now and never again.
func machineKeys(ctx context.Context, given *database.MachineKeys, unattended bool, out io.Writer) (database.MachineKeys, error) {
	if given != nil {
		return *given, saveMachineKeys(*given)
	}
	keys, err := loadMachineKeys()
	if !errors.Is(err, os.ErrNotExist) {
		return keys, err
	}
	if unattended {
		return keys, errNoRecoveryKey
	}
	recovery, err := database.NewRecoveryKey()
	if err != nil {
		return keys, err
	}
	if keys, err = recovery.MachineKeys(); err != nil {
		return keys, err
	}
	steps.Last(out)
	// Shown before it is used: a key that was only used would be lost with this command.
	fmt.Fprintf(out, "Recovery key      %s\n                  %s\n", recovery.Text(), dim(out, "Shown only once. Store it somewhere else."))
	if isTerminal(os.Stdin) { // a connection that dropped here must not leave a key in use that nobody saw
		fmt.Fprint(out, "Press Enter when you have stored it")
		if err := enter(ctx); err != nil {
			return keys, withMessage("the recovery key was not confirmed, so the backups are not set up yet. Paperboat runs. Run pbh apply to get a new key", err)
		}
	}
	return keys, saveMachineKeys(keys)
}

// protect is the last step of an apply on the server's machine, when everything works: the keys and settings go into the database,
// locked, so that a copy of it is complete, and the backups become what the file says.
func protect(ctx context.Context, dir string, file *settings.File, image string, b database.Backups, unattended bool, out io.Writer) error {
	here := databaseIn(file)
	if here && b.Schedule == "" {
		return setBackups(ctx, out, b, database.MachineKeys{}, version)
	}
	var given *database.MachineKeys
	if !here {
		value, err := file.Value(databaseSetting)
		if err != nil {
			return err
		}
		code, coded, err := readDatabaseCode(value)
		if err != nil {
			return err
		}
		if coded {
			given = &code.Keys
		}
	}
	keys, err := machineKeys(ctx, given, unattended, out)
	if err != nil {
		return err
	}
	bundle, err := recoveryBundle(dir, file)
	if err != nil {
		return withMessage("the keys and settings could not be read for the backup: "+err.Error(), err)
	}
	locked, err := keys.Lock(bundle)
	if err != nil {
		return err
	}
	if err := saveRecovery(ctx, databaseAccess(dir, image), locked); err != nil {
		return withMessage("the keys and settings could not be stored in the database, so a restore would not have them; run pbh apply again", err)
	}
	if !here {
		return nil
	}
	if err := setBackups(ctx, out, b, keys, version); err != nil {
		return withMessage("Paperboat runs, but its backups are not set up: "+err.Error(), err)
	}
	return nil
}

// databaseAccess is how the server on this machine reaches its database.
func databaseAccess(dir, image string) containers.DatabaseAccess {
	secret := func(name string) string { return filepath.Join(containers.ServerSecretsDir(dir), name) }
	access := containers.DatabaseAccess{Image: image, DSNFile: secret(containers.SecretFile(databaseSetting))}
	for _, p := range certificateParameters {
		if _, err := os.Stat(secret(p[1])); err == nil {
			access.Files = append(access.Files, secret(p[1]))
		}
	}
	return access
}

// restoredFiles is the directory beside the settings file with the files a restore brought back.
const restoredFiles = "restored"

// recoveryBundle is what a restore needs beside the database. Files the settings name anywhere on this machine come with it and get a
// place beside the settings file.
func recoveryBundle(dir string, file *settings.File) (database.Bundle, error) {
	files, err := containers.KeptFiles(dir)
	if err != nil {
		return database.Bundle{}, err
	}
	kept, err := settings.Parse(file.Text())
	if err != nil {
		return database.Bundle{}, err
	}
	place := func(name string, data []byte) (string, error) {
		path := filepath.Join(filepath.Dir(settingsPath), restoredFiles, name)
		files[path] = data
		return path, nil
	}
	for _, s := range file.All() {
		name, isFile := strings.CutSuffix(s.Name, "_FILE")
		if !isFile || name == databaseSetting {
			continue
		}
		data, err := settings.ReadBounded(s.Value)
		if err != nil {
			return database.Bundle{}, err
		}
		path, _ := place(containers.SecretFile(name), data)
		if err := kept.Set(s.Name, path); err != nil {
			return database.Bundle{}, err
		}
	}
	value, err := file.Value(databaseSetting)
	if err != nil {
		return database.Bundle{}, err
	}
	if _, coded, _ := readDatabaseCode(value); value != "" && !coded { // a code has its certificate in it
		if value, err = placeCertificates(value, place); err != nil {
			return database.Bundle{}, err
		}
	}
	if err := kept.Set(databaseSetting, value); err != nil {
		return database.Bundle{}, err
	}
	files[settingsPath] = []byte(kept.Text())
	return database.Bundle{Release: version, Files: files}, nil
}

// dropBackups takes the backup settings out.
func dropBackups(file *settings.File) error {
	return dropSettings(file, func(name string) bool { return strings.HasPrefix(name, backupPrefix) })
}

func dropSettings(file *settings.File, drop func(string) bool) error {
	var errs []error
	for _, s := range file.All() {
		if drop(s.Name) {
			errs = append(errs, file.Set(s.Name, ""))
		}
	}
	return errors.Join(errs...)
}

// shownBackups is their line in the summary.
func shownBackups(file *settings.File) string {
	b, err := database.ParseBackups(file.Value)
	if err != nil {
		return err.Error()
	}
	if len(b.Places) == 0 {
		return "none"
	}
	var places []string
	for _, p := range b.Places {
		places = append(places, p.Describe())
	}
	return strings.Join(places, " and the ")
}

// describePlace is the place whose settings start with prefix, in words.
func describePlace(file *settings.File, prefix string) string {
	b, err := database.ParseBackups(file.Value)
	i := 0
	if prefix == installation.BackupAlsoPrefix {
		i = 1
	}
	if err != nil || i >= len(b.Places) {
		return ""
	}
	return b.Places[i].Describe()
}

// placeLabels are the kinds of place, as the question names them.
var placeLabels = map[string]string{"s3": "S3 storage", "azure": "Azure Blob Storage", "gcs": "Google Cloud Storage",
	"sftp": "Another machine", "disk": "A disk or NAS"}

var placeAbout = map[string]string{"s3": "AWS, Hetzner, Backblaze, MinIO and others", "sftp": "Over SFTP", "disk": "Mounted on this machine"}

// fieldsOf are the settings of one kind of place, in the order they are asked; the server's host key is not typed but confirmed.
func fieldsOf(kind string) []database.PlaceField {
	fields := slices.DeleteFunc(slices.Clone(database.PlaceFields), func(f database.PlaceField) bool {
		return f.Name == "TYPE" || f.Name == "HOST_KEY" || f.Type != "" && f.Type != kind
	})
	slices.SortStableFunc(fields, func(a, b database.PlaceField) int { return needed(b) - needed(a) })
	return fields
}

func needed(f database.PlaceField) int {
	if f.Needed {
		return 1
	}
	return 0
}
