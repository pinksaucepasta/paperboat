package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// PAPERBOAT_DATABASE_DSN names a database pbh does not run on this machine. It is a connection string, or the code that a machine
// with only the database prints: everything the server's machine needs, in one line to paste.

const databaseCodePrefix = "pbd1."

// databaseCode is what such a machine tells the server's machine.
type databaseCode struct {
	Connection string `json:"connection"`
	CA         []byte `json:"ca"`
	Tracker    string `json:"tracker"` // the connection string of the error tracker's database
	// Keys lock the installation's keys and settings, so that one recovery key opens them and the backups made over there.
	Keys database.MachineKeys `json:"keys"`
}

func (c databaseCode) text() (string, error) {
	data, err := json.Marshal(c)
	return databaseCodePrefix + base64.RawURLEncoding.EncodeToString(data), err
}

// readDatabaseCode answers ok false for a connection string.
func readDatabaseCode(value string) (c databaseCode, ok bool, err error) {
	body, ok := strings.CutPrefix(value, databaseCodePrefix)
	if !ok {
		return c, false, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(body)
	if err == nil {
		err = json.Unmarshal(data, &c)
	}
	if err != nil || c.Connection == "" || len(c.CA) == 0 || c.Keys.BackupPassphrase == "" {
		return c, true, errors.New("the connection string is not complete; copy all of it from the database's machine")
	}
	return c, true, nil
}

// certificateParameters are the files a connection string may name, and what they are called where pbh puts them.
var certificateParameters = [][2]string{{"sslrootcert", "database-ca"}, {"sslcert", "database-cert"}, {"sslkey", "database-key"}}

// placeCertificates gives every certificate file that value needs to place and returns the connection string with the paths it answers.
func placeCertificates(value string, place func(name string, data []byte) (path string, err error)) (string, error) {
	code, coded, err := readDatabaseCode(value)
	if err != nil {
		return "", err
	}
	if coded {
		value = code.Connection
	}
	u, err := url.Parse(value)
	if err != nil {
		return "", errors.New("the database's address is not a connection string") // the error would repeat the password
	}
	query := u.Query()
	changed := false
	for _, p := range certificateParameters {
		var data []byte
		if from := query.Get(p[0]); coded && p[0] == "sslrootcert" {
			data = code.CA
		} else if from == "" || from == "system" {
			continue
		} else if data, err = settings.ReadBounded(from); err != nil {
			return "", fmt.Errorf("%s of the database: %w", p[0], err)
		}
		path, err := place(p[1], data)
		if err != nil {
			return "", err
		}
		query.Set(p[0], path)
		changed = true
	}
	if !changed {
		return value, nil
	}
	u.RawQuery = query.Encode()
	return u.String(), nil
}

// checkExisting is replaced by tests (it installs psql and connects).
var checkExisting = database.CheckExisting

// reachDatabase is the connection string the server gets for value, its certificate files handed to place. With check the database
// has to answer first, and be one the server can use.
func reachDatabase(ctx context.Context, value string, check bool, place func(name string, data []byte) (string, error)) (string, error) {
	scratch, err := os.MkdirTemp("", "paperboat-database-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(scratch)
	connection, err := placeCertificates(value, func(name string, data []byte) (string, error) {
		path := filepath.Join(scratch, name)
		return path, os.WriteFile(path, data, 0o600)
	})
	if err != nil {
		return "", commandError("the database cannot be used: " + err.Error())
	}
	if check {
		if err := checkExisting(ctx, connection); err != nil {
			return "", commandError("the database cannot be used: " + err.Error())
		}
	}
	return placeCertificates(connection, place)
}

// databaseElsewhere gives the server the database the file names: its connection string into extra, the certificate files into the
// result, by the name of the secret file they become.
func databaseElsewhere(ctx context.Context, dir string, file *settings.File, check bool, extra map[string]string) (map[string]string, error) {
	value, err := file.Value(databaseSetting)
	if err != nil || value == "" {
		return nil, err // the server says that it is missing
	}
	files := map[string]string{}
	extra[databaseSetting], err = reachDatabase(ctx, value, check, func(name string, data []byte) (string, error) {
		files[name] = string(data)
		return filepath.Join(containers.ServerSecretsDir(dir), name), nil
	})
	return files, err
}

// databaseAlone reports whether this machine runs the database for a server on another one.
func databaseAlone(file *settings.File) bool {
	here, err := partsHere(file)
	return err == nil && slices.Contains(here, installation.Database) && !slices.Contains(here, installation.Server)
}

// databaseClients are the machines a database alone lets in.
func databaseClients(file *settings.File) (listen netip.Addr, from []netip.Addr, err error) {
	if listen, err = netip.ParseAddr(file.Get(installation.Address)); err != nil {
		return listen, nil, commandError(settingsPath + ": " + installation.Address + " must be the address of this machine at which the server reaches the database")
	}
	for _, text := range strings.Split(file.Get(installation.DatabaseClients), ",") {
		address, err := netip.ParseAddr(strings.TrimSpace(text))
		if err != nil {
			return listen, nil, commandError(settingsPath + ": " + installation.DatabaseClients + " must be the address of the server's machine")
		}
		from = append(from, address)
	}
	return listen, from, nil
}

// installDatabaseFor is replaced by tests (it installs system packages).
var installDatabaseFor = database.InstallFor

// applyDatabaseAlone sets up the database of a server on another machine, and its backups.
func applyDatabaseAlone(ctx context.Context, file *settings.File, unattended bool, out io.Writer) error {
	backups, err := backupsIn(file)
	if err != nil {
		return err
	}
	listen, from, err := databaseClients(file)
	if err != nil {
		return err
	}
	connection, ca, err := installDatabaseFor(ctx, out, listen, "", from)
	if err != nil {
		return withMessage("the database could not be set up: "+err.Error(), err)
	}
	tracker, err := installTracker(ctx, connection)
	if err != nil {
		return withMessage("the error tracker's database could not be made: "+err.Error(), err)
	}
	keys, err := machineKeys(ctx, nil, unattended, out)
	if err != nil {
		return err
	}
	if err := setBackups(ctx, out, backups, keys, version); err != nil {
		return withMessage("the database runs, but its backups are not set up: "+err.Error(), err)
	}
	if unattended {
		return nil
	}
	code, err := databaseCode{Connection: connection, CA: ca, Tracker: tracker, Keys: keys}.text()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "\n%s %s\n%s\n%s\n\n%s\n\n", heading(out, "Your database is ready."),
		dim(out, "When you set up the server, choose \"Let me choose\", uncheck"),
		dim(out, "Database and paste this connection string. It also contains the certificate and the backup keys,"),
		dim(out, "so keep it private."), code)
	return nil
}
