package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/selector"
)

// The error tracker: the one pbh runs on the server's machine, the owner's own by its DSN, or none.

func trackerIn(file *settings.File) bool {
	here, err := partsHere(file)
	return err == nil && slices.Contains(here, installation.Tracker)
}

// trackerHost is the public name of the tracker pbh runs.
func trackerHost(file *settings.File) string {
	if host := strings.TrimSpace(file.Get(installation.TrackerHost)); host != "" {
		return host
	}
	return "errors." + strings.TrimSpace(file.Get("PAPERBOAT_DOMAIN"))
}

func ownTracker(file *settings.File) bool {
	return file.Get(sentryDSN)+file.Get(sentryDSN+"_FILE") != ""
}

func dropOwnTracker(file *settings.File) error {
	return dropSettings(file, func(name string) bool { return strings.TrimSuffix(name, "_FILE") == sentryDSN })
}

// tracker asks where errors are collected.
func (a asker) tracker(_ context.Context, file *settings.File) error {
	here, err := partsHere(file)
	if err != nil {
		return err
	}
	selected := "none"
	if trackerIn(file) {
		selected = "here"
	} else if ownTracker(file) {
		selected = "elsewhere"
	}
	where, err := a.choose("Where should errors be collected?", "", selected, []selector.Item{
		{ID: "here", Title: "On this machine", Description: trackerNeeds()}, {ID: "elsewhere", Title: "In my own error tracker"}, {ID: "none", Title: "Nowhere"}})
	if err != nil {
		return err
	}
	dsn := ""
	if where == "elsewhere" {
		if dsn, err = a.text("What is your error tracker's DSN?", "From Sentry or anything that speaks its protocol. It looks like https://key@errors.example.com/1. Errors of the console and the admin panel show shortened code there.", file.Get(sentryDSN), validDSN); err != nil {
			return err
		}
	}
	here = slices.DeleteFunc(here, func(p installation.Part) bool { return p == installation.Tracker })
	if where == "here" {
		here = append(here, installation.Tracker)
		slices.SortFunc(here, inOrder)
	}
	if err := errors.Join(dropOwnTracker(file), file.Set(installation.PartsHere, partNames(here))); err != nil || dsn == "" {
		return err
	}
	return file.Set(sentryDSN, strings.TrimSpace(dsn))
}

func validDSN(text string) error {
	u, err := url.Parse(strings.TrimSpace(text))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User == nil || u.User.Username() == "" || strings.Trim(u.Path, "/") == "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("write an address such as https://key@errors.example.com/1")
	}
	return nil
}

// trackerNeeds says what the tracker takes, only on a machine that has little.
func trackerNeeds() string {
	if total := containers.Memory(); total > 0 && total < 2<<30 {
		return fmt.Sprintf("Needs up to 512 MB of memory; this machine has %.1f GB", float64(total)/(1<<30))
	}
	return ""
}

func shownTracker(file *settings.File) string {
	if trackerIn(file) {
		if needs := trackerNeeds(); needs != "" {
			return "this machine. " + needs
		}
		return "this machine"
	}
	if dsn, err := file.Value(sentryDSN); err == nil && dsn != "" {
		if u, err := url.Parse(strings.TrimSpace(dsn)); err == nil && u.Host != "" {
			return u.Host // never the key
		}
		return "your own"
	}
	if m, err := containers.LoadTrackerMachine(defaultState); err == nil && m != nil {
		return "the machine at " + m.Address
	}
	return "none"
}

func (a asker) trackerAddress(_ context.Context, file *settings.File) error {
	answer, err := a.text("Which address should the error tracker have?", "Paperboat makes the DNS record. It must be under "+file.Get("PAPERBOAT_DOMAIN")+".", trackerHost(file), func(v string) error {
		return validTrackerHost(strings.TrimSpace(v), file.Get("PAPERBOAT_DOMAIN"))
	})
	if err != nil {
		return err
	}
	if answer = strings.TrimSpace(answer); answer == "errors."+file.Get("PAPERBOAT_DOMAIN") {
		answer = ""
	}
	return file.Set(installation.TrackerHost, answer)
}

// validTrackerHost: one label under the domain that no other part has, so that its record and certificate are made like theirs.
func validTrackerHost(host, domain string) error {
	label, under := strings.CutSuffix(host, "."+domain)
	if !under || strings.Contains(label, ".") || !containers.ValidDomain(host) {
		return errors.New("write a name such as errors." + domain)
	}
	if slices.Contains([]string{"api", "app", "admin", "s3", "get", "tunnel", "runtime", "local", "challenges"}, label) {
		return errors.New(host + " is used by another part")
	}
	return nil
}

// installTracker and trackerElsewhere are replaced by tests (they need a PostgreSQL).
var (
	installTracker   = database.Tracker
	trackerElsewhere = database.TrackerElsewhere
)

// addTracker prepares the error tracker pbh runs, here or on the machine away, and gives the server what it needs of it. connection is the server's own database.
// Without the tracker it does nothing.
func addTracker(ctx context.Context, dir string, c containers.ServerConfig, file *settings.File, away *awayTracker, write bool, connection string, extra map[string]string) (*containers.TrackerKeys, error) {
	if c.Tracker != "" && ownTracker(file) {
		return nil, commandError(fmt.Sprintf("%s: %s names the error tracker on this machine and %s another one: take one of them out", settingsPath, installation.PartsHere, sentryDSN))
	}
	if away == nil && write {
		if err := errors.Join(containers.WriteTrackerSetup(dir, nil), containers.SaveTrackerMachine(dir, nil)); err != nil {
			return nil, err
		}
	}
	if c.Tracker == "" && away == nil {
		return nil, nil
	}
	host := trackerHost(file)
	if err := validTrackerHost(host, c.Domain); err != nil {
		return nil, commandError(settingsPath + ": " + installation.TrackerHost + ": " + err.Error())
	}
	keys, err := containers.LoadTrackerKeys(dir, write)
	if err != nil {
		return nil, withMessage("the error tracker's keys could not be made", err)
	}
	if write {
		var own string
		if away != nil && away.connection != "" {
			own = away.connection
		} else if own, err = trackerDatabase(ctx, dir, file, connection, keys); err != nil {
			return nil, err
		}
		if away != nil {
			err = leaveTrackerSetup(dir, host, c.Email, own, away, keys)
		} else {
			err = containers.PrepareTracker(dir, host, own, keys)
		}
		if err != nil {
			return nil, withMessage("the error tracker could not be set up: "+err.Error(), err)
		}
	}
	extra[sentryDSN] = keys.DSN(host, "server")
	var others []string
	for _, project := range []string{"pb", "app", "relay", "edge"} { // the server passes their reports on
		others = append(others, project+"="+keys.DSN(host, project))
	}
	extra["PAPERBOAT_SENTRY_PROJECT_DSNS"] = strings.Join(others, ",")
	extra[installation.TrackerHost] = host
	if away == nil {
		extra["PAPERBOAT_SENTRY_INTERNAL_ADDRESS"] = containers.TrackerAddress
	}
	extra["PAPERBOAT_SENTRY_API_BASE_URL"], extra["PAPERBOAT_SENTRY_ORGANIZATION"] = "https://"+host, "paperboat"
	extra["PAPERBOAT_SENTRY_PROJECTS"], extra["PAPERBOAT_SENTRY_API_TOKEN"] = strings.Join(containers.TrackerProjects, ","), keys.Token
	return &keys, nil
}

// trackerDatabase is the connection string of the tracker's own database, on the server Paperboat's is on.
func trackerDatabase(ctx context.Context, dir string, file *settings.File, connection string, keys containers.TrackerKeys) (string, error) {
	if databaseIn(file) {
		own, err := installTracker(ctx, connection)
		if err != nil {
			return "", withMessage("the error tracker's database could not be made: "+err.Error(), err)
		}
		return own, nil
	}
	// The files the connection names come into place only when the server is installed.
	place := func(name string, data []byte) (string, error) {
		path := filepath.Join(dir, "tracker", "from-"+name)
		return path, containers.WritePrivateFile(path, data)
	}
	if own, err := file.Value(installation.TrackerDatabase); err != nil {
		return "", commandError(settingsPath + ": " + err.Error())
	} else if own != "" {
		own, err = placeCertificates(own, place)
		if err != nil {
			return "", commandError(installation.TrackerDatabase + ": " + err.Error())
		}
		return own, nil
	}
	value, err := file.Value(databaseSetting)
	if err != nil {
		return "", commandError(settingsPath + ": " + err.Error())
	}
	if code, coded, err := readDatabaseCode(value); err != nil {
		return "", commandError(err.Error())
	} else if coded {
		code.Connection = code.Tracker
		text, err := code.text()
		if err != nil {
			return "", err
		}
		return placeCertificates(text, place)
	}
	reached, err := placeCertificates(value, place)
	if err != nil {
		return "", commandError("the database cannot be used: " + err.Error())
	}
	own, err := trackerElsewhere(ctx, reached, keys.Database)
	if err != nil {
		return "", commandError("the error tracker needs a database of its own on your database server: " + err.Error() + ". Or take tracker out of " + installation.PartsHere)
	}
	return own, nil
}

// pageTrackers are where the console and the admin panel send their errors, by setting: a project of its own in the tracker pbh runs,
// else the owner's one.
func pageTrackers(file *settings.File, host string, keys *containers.TrackerKeys) (map[string]string, error) {
	if keys != nil {
		return map[string]string{installation.ConsoleSentryDSN: keys.DSN(host, "console"), installation.AdminSentryDSN: keys.DSN(host, "admin")}, nil
	}
	dsn, err := file.Value(sentryDSN)
	if dsn = strings.TrimSpace(dsn); err != nil || dsn == "" {
		return nil, err
	}
	return map[string]string{installation.ConsoleSentryDSN: dsn, installation.AdminSentryDSN: dsn}, nil
}

func init() {
	containers.TrackerSQL = func(ctx context.Context, connection, sql string) error {
		_, err := database.Query(ctx, connection, sql)
		return err
	}
}
